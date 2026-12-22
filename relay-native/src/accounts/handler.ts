import type { Env } from "../env";
import { cookieKey, secretHash, validate } from "../keys";
import { readCapped } from "../body";
import { clearSession, github, readCookie, session } from "./github";

type Account = {
	github_id: string;
	login: string;
	role: "member" | "admin";
	status: string;
	tenant: string | null;
	monthly_cents: number;
	revision: number;
};
const fail = (status: number) => Response.json({ status }, { status });
const fields = "github_id,login,role,status,monthly_cents,revision,tenant IS NOT NULL AS linked";
const active = "SELECT github_id FROM managed_sessions WHERE digest=? AND expires>?";
const admin = "EXISTS (SELECT 1 FROM managed_accounts WHERE github_id=(" + active + ") AND role='admin')";
const scope = (a: Account) => ({
	github_id: a.github_id,
	login: a.login,
	role: a.role,
	status: a.status,
	monthly_cents: a.monthly_cents,
	revision: a.revision,
	linked: !!a.tenant,
});

// During transition reserve the pilot for the verified first admin in both directions.
function linkAllowed(env: Env, account: Account, tenant: string) {
	return env.MANAGED_ENABLED !== "owner" || (account.role === "admin") === (tenant === env.MANAGED_OWNER);
}

async function dispatch(req: Request, env: Env, url: URL, send: typeof fetch) {
	const db = env.RELAY_DB;
	const path = url.pathname;
	const method = req.method;
	if (method === "GET" && (path === "/managed/github/start" || path === "/managed/github/callback"))
		return github(req, env, url, send);
	const raw = readCookie(req, session);
	if (!raw) return fail(401);
	const digest = await secretHash(raw);
	const a = await db
		.prepare("SELECT * FROM managed_accounts WHERE github_id=(" + active + ")")
		.bind(digest, Date.now())
		.first<Account>();
	if (!a) return fail(401);
	let body: Record<string, unknown> = {};
	if (method !== "GET") {
		if (
			req.headers.get("Origin") !== url.origin ||
			req.headers.get("Content-Type")?.split(";")[0].trim() !== "application/json"
		)
			return fail(403);
		const text = await readCapped(req, 16384);
		if (text === null) return fail(413);
		try {
			body = JSON.parse(text);
		} catch {
			return fail(400);
		}
		if (!body || typeof body !== "object" || Array.isArray(body)) return fail(400);
	}
	if (path === "/managed/logout" && method === "POST") {
		await db.prepare("DELETE FROM managed_sessions WHERE digest=?").bind(digest).run();
		return new Response(null, { status: 204, headers: { "Set-Cookie": clearSession() } });
	}
	if (path === "/managed/me" && method === "GET") {
		const relay = await validate(env, cookieKey(req));
		return Response.json({
			...scope(a),
			link_blocked: !!relay && !relay.device && !linkAllowed(env, a, relay.tenant),
			enrolling: env.MANAGED_ENABLED === "owner",
			owner_session: !!relay && !relay.device && (!a.tenant || relay.tenant === a.tenant),
		});
	}
	if (path === "/managed/link" && method === "POST") {
		const relay = await validate(env, cookieKey(req));
		if (!relay || relay.device || !linkAllowed(env, a, relay.tenant) || body.github_id !== a.github_id)
			return fail(403);
		const result = await db
			.prepare(
				"UPDATE OR IGNORE managed_accounts SET tenant=?,revision=revision+1,changed_at=?,actor=? WHERE github_id=? AND tenant IS NULL AND status='pending' AND github_id=(" +
					active +
					")",
			)
			.bind(relay.tenant, Date.now(), a.github_id, a.github_id, digest, Date.now())
			.run();
		return result.meta.changes ? Response.json({ linked: true }) : fail(409);
	}
	if (path === "/dashboard/managed-budget" && (method === "GET" || method === "PATCH")) {
		if (!a.tenant || a.status !== "approved") return fail(403);
		const key = await validate(env, cookieKey(req));
		if (!key || key.device || key.tenant !== a.tenant) return fail(403);
		const tenant = env.TENANT.getByName(a.tenant);
		const result = method === "GET" ? await tenant.managedBudget() : await tenant.managedBudgetSet(body);
		return Response.json(result, { status: result.status });
	}
	if (a.role !== "admin") return fail(403);
	if (path === "/managed/admin" && method === "GET") {
		const offset = Number(url.searchParams.get("offset") ?? 0);
		if (!Number.isSafeInteger(offset) || offset < 0) return fail(400);
		const [accounts, events] = await db.batch([
			db
				.prepare(
					"SELECT " +
						fields +
						" FROM managed_accounts WHERE " +
						admin +
						" ORDER BY changed_at DESC,github_id LIMIT 101 OFFSET ?",
				)
				.bind(digest, Date.now(), offset),
			db
				.prepare(
					"SELECT actor,github_id,action,monthly_cents,changed_at FROM managed_access_events WHERE " +
						admin +
						" ORDER BY id DESC LIMIT 50",
				)
				.bind(digest, Date.now()),
		]);
		return Response.json({
			accounts: accounts.results.slice(0, 100),
			events: events.results,
			offset,
			more: accounts.results.length > 100,
		});
	}
	if (path !== "/managed/admin" || method !== "POST") return fail(404);
	const { github_id, revision, status, role, monthly_cents } = body;
	if (
		typeof github_id !== "string" ||
		!/^[1-9][0-9]*$/.test(github_id) ||
		typeof revision !== "number" ||
		!Number.isSafeInteger(revision)
	)
		return fail(400);
	if (
		env.MANAGED_ENABLED === "owner" &&
		(github_id !== a.github_id || a.tenant !== env.MANAGED_OWNER || status !== "approved")
	)
		return fail(403);
	const args = [a.github_id, Date.now(), github_id, revision, digest, Date.now()];
	const where = "actor=?,changed_at=?,revision=revision+1 WHERE github_id=? AND revision=? AND " + admin;
	let write: D1PreparedStatement;
	if (role !== undefined) {
		if (
			github_id === a.github_id ||
			!["admin", "member"].includes(String(role)) ||
			typeof role !== "string" ||
			status !== undefined ||
			monthly_cents !== undefined
		)
			return fail(400);
		write = db.prepare("UPDATE managed_accounts SET role=?," + where + " AND role<>?").bind(role, ...args, role);
	} else {
		if (typeof status !== "string" || !["approved", "suspended", "revoked"].includes(status)) return fail(400);
		if (
			typeof monthly_cents !== "number" ||
			!Number.isSafeInteger(monthly_cents) ||
			monthly_cents < 0 ||
			monthly_cents > 1000000
		)
			return fail(400);
		write = db
			.prepare("UPDATE managed_accounts SET status=?,monthly_cents=?," + where + " AND tenant IS NOT NULL")
			.bind(status, status === "revoked" ? 0 : monthly_cents, ...args);
	}
	const result = await write.run();
	return result.meta.changes ? Response.json({ saved: true }) : fail(409);
}

export async function handle(req: Request, env: Env, url: URL, send: typeof fetch = fetch) {
	let response: Response;
	try {
		response = await dispatch(req, env, url, send);
	} catch {
		response = fail(503);
	}
	response.headers.set("Cache-Control", "private, no-store");
	response.headers.set("Referrer-Policy", "no-referrer");
	response.headers.set("X-Content-Type-Options", "nosniff");
	return response;
}
