import type { Env } from "../env";
import { randomID, secretHash } from "../keys";
import { allow } from "../limiter";

const flow = "__Host-rw-flow";
export const session = "__Host-rw-managed";
const ttl = 8 * 3600;
const cookie = (key: string, value: string, seconds: number) =>
	[key + "=" + value, "Max-Age=" + seconds, "Path=/", "Secure", "HttpOnly", "SameSite=Lax"].join("; ");

export function readCookie(req: Request, name: string) {
	const prefix = name + "=";
	return (
		(req.headers.get("Cookie") ?? "")
			.split(";")
			.map((c) => c.trim())
			.find((c) => c.startsWith(prefix))
			?.slice(prefix.length) ?? ""
	);
}

export const clearSession = () => cookie(session, "", 0);

async function challenge(verifier: string) {
	const bytes = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(verifier));
	return btoa(String.fromCharCode(...new Uint8Array(bytes)))
		.replaceAll("+", "-")
		.replaceAll("/", "_")
		.replace(/=+$/, "");
}

function redirect(location: string, cookies: string[]) {
	const headers = new Headers({ Location: location });
	for (const c of cookies) headers.append("Set-Cookie", c);
	return new Response(null, { status: 303, headers });
}

export async function github(req: Request, env: Env, url: URL, send: typeof fetch = fetch) {
	const { GITHUB_CLIENT_ID: client_id, GITHUB_CLIENT_SECRET: client_secret, RELAY_DB: db } = env;
	if (!client_id || !client_secret) return new Response(null, { status: 503 });
	const redirect_uri = url.origin + "/managed/github/callback";
	const now = Date.now();
	if (url.pathname === "/managed/github/start") {
		if (
			!(await allow(env, req, {
				name: "managed-signin",
				client: { burst: 10, everyMs: 30000 },
				global: { burst: 100, everyMs: 1000 },
			}))
		)
			return new Response(null, { status: 429 });
		const state = randomID("", 32);
		const verifier = randomID("", 32);
		const code_challenge = await challenge(verifier);
		await db.batch([
			db.prepare("DELETE FROM managed_signins WHERE expires <= ?").bind(now),
			db.prepare("DELETE FROM managed_sessions WHERE expires <= ?").bind(now),
			db
				.prepare("INSERT INTO managed_signins VALUES(?,?,?)")
				.bind(await secretHash(state), code_challenge, now + 600000),
		]);
		const query = new URLSearchParams({
			client_id,
			redirect_uri,
			state,
			code_challenge,
			code_challenge_method: "S256",
			scope: "",
		});
		return redirect("https://github.com/login/oauth/authorize?" + query, [cookie(flow, verifier, 600)]);
	}
	const failed = () => redirect("/managed?error=signin", [cookie(flow, "", 0)]);
	const code = url.searchParams.get("code");
	const state = url.searchParams.get("state");
	const verifier = readCookie(req, flow);
	if (!state || !code || !verifier || code.length > 512 || state.length !== 43) return failed();
	const once = await db
		.prepare("DELETE FROM managed_signins WHERE state=? AND challenge=? AND expires>? RETURNING state")
		.bind(await secretHash(state), await challenge(verifier), now)
		.first();
	if (!once) return failed();

	// Never persist the GitHub token or forward a provider error to logs or the browser.
	const token = await send("https://github.com/login/oauth/access_token", {
		method: "POST",
		headers: { Accept: "application/json" },
		redirect: "error",
		signal: AbortSignal.timeout(10000),
		body: new URLSearchParams({ client_id, client_secret, redirect_uri, code, code_verifier: verifier }),
	});
	if (!token.ok) return failed();
	const grant = await token.json<{ access_token?: string; scope?: string }>();
	if (!grant.access_token || grant.scope) return failed();
	const response = await send("https://api.github.com/user", {
		headers: {
			Authorization: "Bearer " + grant.access_token,
			"User-Agent": "Repowire-Managed",
			Accept: "application/vnd.github+json",
		},
		redirect: "error",
		signal: AbortSignal.timeout(10000),
	});
	if (!response.ok) return failed();
	const user = await response.json<{ id: number; login: string; type: string }>();
	if (
		!Number.isSafeInteger(user.id) ||
		user.id <= 0 ||
		user.type !== "User" ||
		typeof user.login !== "string" ||
		!user.login
	)
		return failed();
	const id = String(user.id);
	const key = randomID("", 32);
	await db.batch([
		db
			.prepare(
				"INSERT INTO managed_accounts(github_id,login,actor,changed_at) VALUES(?,?,?,?) ON CONFLICT(github_id) DO UPDATE SET login=excluded.login",
			)
			.bind(id, user.login, id, now),
		db.prepare("DELETE FROM managed_sessions WHERE digest=?").bind(await secretHash(readCookie(req, session))),
		db.prepare("INSERT INTO managed_sessions VALUES(?,?,?)").bind(await secretHash(key), id, now + ttl * 1000),
	]);
	return redirect("/managed", [cookie(flow, "", 0), cookie(session, key, ttl)]);
}
