import { it, expect, vi } from "vitest";
import { runInDurableObject } from "cloudflare:test";
import type { Env } from "../src/env";
import { managedOf, bindings } from "./managed-helpers";
import { owner } from "./daemon";
import { handle } from "../src/accounts/handler";
import { holdsCapability } from "../src/reqlog";
import { secretHash } from "../src/keys";
import worker from "../src/index";
const origin = "https://relay.test";
const env = {
	...bindings,
	MANAGED_ENABLED: "accounts",
	MANAGED_ORIGIN: origin,
	GITHUB_CLIENT_ID: "test",
	GITHUB_CLIENT_SECRET: "test",
};
const db = env.RELAY_DB;
function call(path: string, cookie = "", body?: object, from = origin, target: Env = env, ip = "192.0.2.1") {
	return worker.fetch(
		new Request(origin + path, {
			method: body ? "POST" : "GET",
			headers: { "CF-Connecting-IP": ip, Cookie: cookie, Origin: from, "Content-Type": "application/json" },
			body: body ? JSON.stringify(body) : undefined,
		}),
		target,
	);
}
async function signin(id: number, login: string) {
	const start = await call("/managed/github/start", "", undefined, origin, env, "192.0.2." + id);
	expect(start.status).toBe(303);
	const auth = new URL(start.headers.get("Location")!);
	expect(auth.hostname).toBe("github.com");
	expect(auth.searchParams.get("scope")).toBe("");
	expect(auth.searchParams.get("code_challenge_method")).toBe("S256");
	const cookie = start.headers.get("Set-Cookie")!.split(";")[0];
	const url = new URL(origin + "/managed/github/callback?code=mock&state=" + auth.searchParams.get("state"));
	expect(holdsCapability(url)).toBe(true);
	const send = vi
		.fn()
		.mockResolvedValueOnce(Response.json({ access_token: "test-only", scope: "" }))
		.mockResolvedValueOnce(Response.json({ id, login, type: "User" }));
	const cb = (Cookie: string) => handle(new Request(url, { headers: { Cookie } }), env, url, send);
	expect((await cb("")).headers.get("Location")).toContain("error");
	expect(send).not.toHaveBeenCalled();
	const response = await cb(cookie);
	expect(response.headers.get("Location")).toBe("/managed");
	expect((await cb(cookie)).headers.get("Location")).toContain("error");
	expect(send).toHaveBeenCalledTimes(2);
	expect(send.mock.calls[0][1].body.get("code_verifier")).toBe(cookie.split("=")[1]);
	const header = response.headers.getSetCookie().find((s) => s.startsWith("__Host-rw-managed="))!;
	expect(header).toContain("HttpOnly");
	return header.split(";")[0];
}
it("keeps the portal off without accounts mode", async () => {
	expect((await worker.fetch(new Request(origin + "/managed/me"), bindings)).status).toBe(404);
	expect((await call("/managed/me")).status).toBe(401);
	expect(await (await call("/")).text()).toContain('href="/managed"');
	const page = await call("/managed");
	expect(page.status).toBe(200);
	expect(page.headers.get("X-Frame-Options")).toBe("DENY");
	expect((await worker.fetch(new Request("https://wrong.test/managed"), env)).status).toBe(404);
});
it("stores roles independently of compute and revokes privileged sessions", async () => {
	const initial = await signin(101, "operator");
	expect(await (await call("/managed/me", initial)).json()).toMatchObject({ role: "member", status: "pending" });
	expect((await call("/managed/admin", initial)).status).toBe(403);
	await db.prepare("UPDATE managed_accounts SET role='admin' WHERE github_id='101'").run();
	expect((await call("/managed/admin", initial)).status).toBe(401);
	const admin = await signin(101, "renamed");
	const member = await signin(102, "operator");
	expect((await call("/managed/admin", member)).status).toBe(403);
	const grant = { github_id: "102", revision: 0, status: "approved", monthly_cents: 500 };
	expect((await call("/managed/admin", admin, grant)).status).toBe(409);
	const o = await owner();
	await runInDurableObject(o.stub, (t) => {
		(t as unknown as { env: Env }).env = env;
	});
	await runInDurableObject(managedOf(o), (m) => {
		(m as unknown as { env: Env }).env = env;
	});
	const c = member + "; rw_token=" + o.key;
	const link = { github_id: "102" };
	expect((await call("/managed/link", member, link)).status).toBe(403);
	expect((await call("/managed/link", c, link, "https://other.invalid")).status).toBe(403);
	expect((await call("/managed/link", c, link)).status).toBe(200);
	expect((await call("/managed/link", c, link)).status).toBe(409);
	const update = (patch: object) => call("/managed/admin", admin, patch);
	expect((await update({ ...grant, revision: 1, monthly_cents: -1 })).status).toBe(400);
	expect((await update({ ...grant, revision: 1 })).status).toBe(200);
	expect((await update({ ...grant, revision: 1 })).status).toBe(409);
	expect(await (await call("/dashboard/managed-budget", c)).json()).toMatchObject({
		budget: { ceiling_usd_per_month: 5, agents: [{ agent: "scout" }] },
	});
	expect((await call("/dashboard/managed-budget", member + "; rw_token=" + (await owner()).key)).status).toBe(403);
	expect((await call("/dashboard/managed-budget", "rw_token=" + o.key)).status).toBe(401);
	expect((await update({ ...grant, revision: 2, status: "suspended" })).status).toBe(200);
	expect((await call("/dashboard/managed-budget", c)).status).toBe(403);
	expect((await o.stub.managedBudget()).status).toBe(503);
	expect((await update({ ...grant, revision: 3, status: "revoked" })).status).toBe(200);
	expect(await (await call("/managed/me", member)).json()).toMatchObject({ status: "revoked", monthly_cents: 0 });
	expect((await update({ github_id: "101", role: "member", revision: 0 })).status).toBe(400);
	await expect(db.prepare("UPDATE managed_accounts SET role='member' WHERE github_id='101'").run()).rejects.toThrow();
	expect((await update({ github_id: "102", role: "admin", revision: 4 })).status).toBe(200);
	expect((await call("/managed/me", member)).status).toBe(401);
	const second = await signin(102, "newlogin");
	expect((await call("/managed/admin", second)).status).toBe(200);
	expect((await update({ github_id: "102", role: "member", revision: 5 })).status).toBe(200);
	expect((await call("/managed/admin", second)).status).toBe(401);
	const data = await (await call("/managed/admin", admin)).json<{ events: { action: string }[] }>();
	expect(data.events.map((e) => e.action)).toContain("suspended");
	expect(JSON.stringify(data)).not.toContain(o.tenant);
	expect((await call("/managed/logout", admin, {})).status).toBe(204);
	expect((await call("/managed/admin", admin)).status).toBe(401);
});
it("rejects expired sessions", async () => {
	const cookie = await signin(105, "expiry");
	await db
		.prepare("UPDATE managed_sessions SET expires=0 WHERE digest=?")
		.bind(await secretHash(cookie.split("=")[1]))
		.run();
	expect((await call("/managed/me", cookie)).status).toBe(401);
});
it("cannot link a paired device or claim a relay twice", async () => {
	const o = await owner();
	const paired = (await owner()).key;
	await db
		.prepare("INSERT INTO relay_keys(key_hash,tenant_id,key_id,origin,label,created_at) VALUES(?,?,?,?,?,?)")
		.bind(await secretHash(paired), o.tenant, "key_test", "device", "test", Date.now() * 1e6)
		.run();
	const first = await signin(111, "one"),
		second = await signin(112, "two");
	expect((await call("/managed/link", first + "; rw_token=" + paired, { github_id: "111" })).status).toBe(403);
	expect((await call("/managed/link", first + "; rw_token=" + o.key, { github_id: "111" })).status).toBe(200);
	expect((await call("/managed/link", second + "; rw_token=" + o.key, { github_id: "112" })).status).toBe(409);
	expect((await call("/dashboard/managed-budget", first + "; rw_token=" + o.key)).status).toBe(403);
});
it("keeps the existing pilot available through public enrollment and relay-first cutover", async () => {
	const o = await owner();
	const pilot = { ...env, MANAGED_ENABLED: "owner", MANAGED_ENROLLMENT: "public", MANAGED_OWNER: o.tenant };
	const key = "rw_token=" + o.key;
	const enroll = (path: string, cookie = "", body?: object) => call(path, cookie, body, origin, pilot);
	const relay = (target: Env) =>
		runInDurableObject(o.stub, (t) => {
			(t as unknown as { env: Env }).env = target;
		});
	const service = (target: Env) =>
		runInDurableObject(managedOf(o), (m) => {
			(m as unknown as { env: Env }).env = target;
		});
	await relay(pilot);
	await service(pilot);
	expect((await enroll("/managed")).status).toBe(200);
	expect((await enroll("/managed/github/start")).headers.get("Location")).toContain("github.com/login");
	expect((await call("/managed", "", undefined, origin, { ...pilot, MANAGED_OWNER: undefined })).status).toBe(404);
	const other = await owner();
	const applicant = (await signin(203, "applicant")) + "; rw_token=" + other.key;
	expect((await enroll("/managed/link", applicant, { github_id: "203" })).status).toBe(200);
	expect(await (await enroll("/managed/me", applicant)).json()).toMatchObject({
		linked: true,
		status: "pending",
		role: "member",
		link_blocked: false,
	});
	expect((await enroll("/dashboard/managed-budget", applicant)).status).toBe(404);
	expect((await enroll("/managed/admin", applicant)).status).toBe(403);
	expect((await call("/managed", key, undefined, origin, { ...pilot, MANAGED_ENROLLMENT: undefined })).status).toBe(
		404,
	);
	expect((await enroll("/managed", key)).status).toBe(200);
	const budget = "/dashboard/managed-budget";
	expect((await enroll(budget, key)).status).toBe(200);
	const member = (await signin(201, "pilot")) + "; " + key;
	const link = { github_id: "201" };
	expect(await (await enroll("/managed/me", member)).json()).toMatchObject({ enrolling: true });
	expect((await enroll("/managed/link", member, link)).status).toBe(403);
	await db.prepare("UPDATE managed_accounts SET role='admin',revision=revision+1 WHERE github_id='201'").run();
	expect((await enroll("/managed/me", member)).status).toBe(401);
	const verified = await signin(201, "pilot");
	expect((await enroll("/managed/link", verified + "; rw_token=" + other.key, link)).status).toBe(403);
	const admin = verified + "; " + key;
	expect((await enroll("/managed/link", admin, link)).status).toBe(200);
	const grant = { ...link, revision: 2, status: "approved", monthly_cents: 500 };
	await signin(202, "another");
	const post = (body: object) => enroll("/managed/admin", admin, body);
	expect((await post({ ...grant, github_id: "202", revision: 0 })).status).toBe(403);
	expect((await post({ ...grant, status: "revoked" })).status).toBe(403);
	expect((await post(grant)).status).toBe(200);
	expect(await (await enroll(budget, key)).json()).toMatchObject({
		budget: { ceiling_usd_per_month: null, agents: [{ agent: "scout" }] },
	});
	await relay(env);
	const verify = async () =>
		expect(await (await call(budget, admin)).json()).toMatchObject({
			budget: { ceiling_usd_per_month: 5, agents: [{ agent: "scout" }] },
		});
	await verify();
	await service(env);
	await verify();
	expect((await call(budget, applicant)).status).toBe(403);
	expect((await call("/managed/admin", admin, { ...grant, github_id: "203", revision: 1 })).status).toBe(200);
	expect(
		(
			await call("/managed/admin", admin, {
				...grant,
				github_id: "202",
				revision: 0,
				status: "revoked",
				monthly_cents: 0,
			})
		).status,
	).toBe(409);
});
