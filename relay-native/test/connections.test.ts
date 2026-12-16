// Lane C, decision 1: Connected apps (Go's oauthConnections and
// oauthDisconnect), and a key rotation revoking an account's grants (Go's
// revokeGrants), at once in /mcp through the D1 watermark.
import { env } from "cloudflare:workers";
import { describe, expect, it, vi } from "vitest";
import type { Env } from "../src/env";
import worker from "../src/index";
import { validate } from "../src/keys";
import { mcpServerModule } from "../src/mcp-server";
import { appName, connectionsPage } from "../src/oauth/connections";
import { revokeTenantGrants } from "../src/oauth/revoke";
import { authorizationServer, bearerAuth, grantUser, liveGrants } from "../src/oauth/server";

const ISSUER = "http://127.0.0.1:8788";
const REDIRECT = "http://127.0.0.1:9/cb";
const vars = (more: Partial<Env> = {}): Env => ({ ...(env as Env), OAUTH_ISSUER: ISSUER, OAUTH_KEY: "test-oauth-key", MCP_TEST_AUTH: undefined, ...more });
const newKey = () => "rw_test-" + crypto.randomUUID().replaceAll("-", "");

let ip = 0;
function call(method: string, path: string, init: { body?: string; cookie?: string; key?: string; origin?: string; type?: string; env?: Env } = {}): Promise<Response> {
	const headers = new Headers({ "CF-Connecting-IP": `203.0.113.${++ip % 250}` });
	if (init.cookie) headers.set("Cookie", init.cookie);
	if (init.key) headers.set("Authorization", `Bearer ${init.key}`);
	if (init.origin) headers.set("Origin", init.origin);
	if (init.type) headers.set("Content-Type", init.type);
	return worker.fetch(new Request(ISSUER + path, { method, headers, body: init.body }), init.env ?? vars());
}

let shared: string | undefined;
const register = async (name: string) =>
	((await (await call("POST", "/oauth/register", { body: JSON.stringify({ redirect_uris: [REDIRECT], client_name: name }), type: "application/json" })).json()) as { client_id: string }).client_id;
// grant approves a grant for key's account as the consent POST does, and
// exchanges it, so it is live; it returns the access token.
async function grant(key: string, own?: string): Promise<{ access: string; grantId: string }> {
	const client = own ?? (shared ??= await register("App <one>"));
	const tenant = (await validate(env as Env, key))!.tenant;
	const verifier = "v".repeat(43) + crypto.randomUUID();
	const digest = new Uint8Array(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(verifier)));
	const challenge = btoa(String.fromCharCode(...digest)).replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "");
	const oauth = authorizationServer(ISSUER).getOAuthApi(vars());
	const q = new URLSearchParams({ response_type: "code", client_id: client, redirect_uri: REDIRECT, scope: "agents:read", state: "s", code_challenge: challenge, code_challenge_method: "S256", resource: ISSUER + "/mcp" });
	const request = await oauth.parseAuthRequest(new Request(`${ISSUER}/oauth/authorize?${q}`));
	const at = Date.now();
	const { redirectTo } = await oauth.completeAuthorization({ request, userId: await grantUser(vars(), tenant), scope: request.scope, props: { tenant, keyId: "k", at }, metadata: { at }, revokeExistingGrants: false });
	const code = new URL(redirectTo).searchParams.get("code")!;
	const t = await call("POST", "/oauth/token", { type: "application/x-www-form-urlencoded", body: new URLSearchParams({ grant_type: "authorization_code", code, redirect_uri: REDIRECT, client_id: client, code_verifier: verifier, resource: ISSUER + "/mcp" }).toString() });
	const access = ((await t.json()) as { access_token: string }).access_token;
	return { access, grantId: access.split(":")[1] };
}

const authorized = async (access: string) => !((await bearerAuth(vars(), new Request(ISSUER + "/mcp", { headers: { Authorization: `Bearer ${access}` } }))) instanceof Response);

describe("the page", () => {
	it("is Go's template, byte for byte", () => {
		const head = '<!doctype html><html><head><meta name="viewport" content="width=device-width"><title>Connected apps · Repowire</title></head><body><h1>Connected apps</h1>';
		expect(connectionsPage(false, [], "c")).toBe(head + '<p><a href="/">Sign in to the relay</a>, then return here to manage connections.</p></body></html>');
		expect(connectionsPage(true, [], "c")).toBe(head + "<p>No connected apps.</p></body></html>");
		expect(connectionsPage(true, [{ id: "g1", name: "A <b>", scope: "agents:read", expires: "2027-01-01T00:00:00Z" }], "n'1")).toBe(
			head + '<form method="post" action="/oauth/connections"><p>A &lt;b&gt; — agents:read — expires 2027-01-01T00:00:00Z</p><input type="hidden" name="grant" value="g1"><input type="hidden" name="csrf" value="n&#39;1"><button>Disconnect</button></form></body></html>',
		);
	});

	it("lists the signed-in account's live grants, with a nonce for the form", async () => {
		const key = newKey();
		const { grantId } = await grant(key);
		const r = await call("GET", "/oauth/connections", { cookie: `rw_token=${key}` });
		expect(r.status).toBe(200);
		expect(r.headers.get("Cache-Control")).toBe("no-store");
		const html = await r.text();
		expect(html).toContain(`<p>App &lt;one&gt; — agents:read — expires 20`);
		expect(html).toContain(`name="grant" value="${grantId}"`);
		const nonce = /rw_oauth_csrf=([^;]+)/.exec(r.headers.get("Set-Cookie") ?? "")![1];
		expect(html).toContain(`name="csrf" value="${nonce}"`);
		expect(await (await call("GET", "/oauth/connections")).text()).toContain("Sign in to the relay");
	});

	it("names a grant whose client registration is gone, and it still disconnects", async () => {
		const key = newKey();
		const gone = await register("Gone app");
		const g = await grant(key, gone);
		await (env as Env).OAUTH_KV.delete(`client:${gone}`); // expired, or removed after an import
		const r = await call("GET", "/oauth/connections", { cookie: `rw_token=${key}` });
		const html = await r.text();
		expect(html).toContain(`<p>Unknown app (client ${gone.slice(0, 8)}) — agents:read — expires 20`);
		const nonce = /rw_oauth_csrf=([^;]+)/.exec(r.headers.get("Set-Cookie") ?? "")![1];
		const out = await call("POST", "/oauth/connections", { cookie: `rw_token=${key}; rw_oauth_csrf=${nonce}`, type: "application/x-www-form-urlencoded", body: new URLSearchParams({ grant: g.grantId, csrf: nonce }).toString() });
		expect(out.status).toBe(303);
		expect(await authorized(g.access)).toBe(false);
	});

	it("labels a registration without a name as the consent page does", () => {
		expect(appName({ clientName: "" }, "abcdefghijkl")).toBe("MCP client");
		expect(appName({ clientName: "Claude Code (x)" }, "abcdefghijkl")).toBe("Claude Code (x)");
		expect(appName(null, "abcdefghijkl")).toBe("Unknown app (client abcdefgh)");
	});
});

describe("disconnect", () => {
	async function page(key: string) {
		const r = await call("GET", "/oauth/connections", { cookie: `rw_token=${key}` });
		return /rw_oauth_csrf=([^;]+)/.exec(r.headers.get("Set-Cookie") ?? "")![1];
	}
	const post = (key: string, nonce: string, fields: Record<string, string>, origin?: string) =>
		call("POST", "/oauth/connections", { cookie: `rw_token=${key}; rw_oauth_csrf=${nonce}`, type: "application/x-www-form-urlencoded", body: new URLSearchParams(fields).toString(), origin });

	it("revokes the grant at once, from the account's own page", async () => {
		const key = newKey();
		const g = await grant(key);
		const nonce = await page(key);
		const r = await post(key, nonce, { grant: g.grantId, csrf: nonce });
		expect(r.status).toBe(303);
		expect(r.headers.get("Location")).toBe("/oauth/connections");
		expect(await authorized(g.access)).toBe(false);
		expect(await (await call("GET", "/oauth/connections", { cookie: `rw_token=${key}` })).text()).toContain("No connected apps.");
	});

	it("refuses another site, a wrong csrf, and no cookie, and leaves another account's grant alone", async () => {
		const key = newKey();
		const g = await grant(key);
		const nonce = await page(key);
		const invalid = { error: "access_denied", error_description: "Invalid browser session" };
		for (const [name, r] of [
			["origin", await post(key, nonce, { grant: g.grantId, csrf: nonce }, "https://evil.example")],
			["csrf", await post(key, nonce, { grant: g.grantId, csrf: "x".repeat(43) })],
			["cookie", await call("POST", "/oauth/connections", { cookie: `rw_oauth_csrf=${nonce}`, type: "application/x-www-form-urlencoded", body: new URLSearchParams({ grant: g.grantId, csrf: nonce }).toString() })],
		] as const) {
			expect(r.status, name).toBe(403);
			expect(await r.json(), name).toEqual(invalid);
		}
		const other = newKey();
		const otherNonce = await page(other);
		expect((await post(other, otherNonce, { grant: g.grantId, csrf: otherNonce })).status).toBe(303);
		expect(await authorized(g.access)).toBe(true);
	});
});

describe("a key rotation", () => {
	it("revokes every grant of the account in /mcp at once, and counts them", async () => {
		const key = newKey();
		const tenant = (await validate(env as Env, key))!.tenant;
		const a = await grant(key);
		const b = await grant(key);
		await new Promise((r) => setTimeout(r, 2));
		const r = await call("POST", "/api/v1/keys/rotate", { key, body: JSON.stringify({}), type: "application/json" });
		expect(r.status).toBe(200);
		expect(((await r.json()) as { grants_revoked: number }).grants_revoked).toBe(2);
		expect(await authorized(a.access)).toBe(false);
		expect(await authorized(b.access)).toBe(false);
		expect((await liveGrants(vars(), ISSUER, tenant)).grants).toEqual([]);
	});

	it("still rotates when the grants cannot all be cleared, refuses them, and says so", async () => {
		const key = newKey();
		const g = await grant(key);
		await new Promise((r) => setTimeout(r, 2));
		const load = vi.spyOn(mcpServerModule, "load").mockRejectedValueOnce(new Error("no module"));
		try {
			const r = await call("POST", "/api/v1/keys/rotate", { key, body: JSON.stringify({}), type: "application/json" });
			expect(r.status).toBe(200);
			const out = (await r.json()) as { api_key: string; shares_revoked: number; grants_revoked: number; revoke_error?: string };
			expect(out.api_key).toMatch(/^rw_/);
			expect(out.shares_revoked).toBe(0);
			expect(out.grants_revoked).toBe(0);
			expect(out.revoke_error).toBe("the key was rotated, but its shares and OAuth grants were not all revoked: rotate the new key to revoke them");
		} finally {
			load.mockRestore();
		}
		expect(await authorized(g.access)).toBe(false); // the watermark was written first
	});

	it("keeps them with keep_shares, as Go's does", async () => {
		const key = newKey();
		const g = await grant(key);
		const r = await call("POST", "/api/v1/keys/rotate", { key, body: JSON.stringify({ keep_shares: true }), type: "application/json" });
		expect(((await r.json()) as { grants_revoked: number }).grants_revoked).toBe(0);
		expect(await authorized(g.access)).toBe(true);
	});

	it("refuses through the watermark alone, before the store is cleared", async () => {
		const key = newKey();
		const tenant = (await validate(env as Env, key))!.tenant;
		const g = await grant(key);
		await new Promise((r) => setTimeout(r, 2));
		expect(await revokeTenantGrants(vars({ OAUTH_KEY: undefined }), tenant)).toBe(0); // no store to clear
		expect(await authorized(g.access)).toBe(false);
	});
});

describe("an OAUTH_KEY rotation", () => {
	it("refuses every grant filed under the old key, with no other step", async () => {
		const g = await grant(newKey());
		const rotated = vars({ OAUTH_KEY: "another-oauth-key" });
		expect(await authorized(g.access)).toBe(true);
		expect(await bearerAuth(rotated, new Request(ISSUER + "/mcp", { headers: { Authorization: `Bearer ${g.access}` } }))).toBeInstanceOf(Response);
	});
});
