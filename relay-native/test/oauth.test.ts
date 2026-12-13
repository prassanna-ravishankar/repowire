// Lane C, decision 1: remote MCP's OAuth on workers-oauth-provider. The
// protected-resource metadata is Go's JSON; registration keeps Go's limits;
// a grant's tokens reach /mcp as the tenant, with Go's sender, until revoked.
import { env } from "cloudflare:workers";
import { describe, expect, it } from "vitest";
import type { Env } from "../src/env";
import { mcpRoutes } from "../src/mcp/routes";
import { authorizationServer, bearerAuth, grantUser } from "../src/oauth/server";
import { oauthRoutes } from "../src/oauth/routes";

const ISSUER = "http://127.0.0.1:8788";
const vars = (more: Partial<Env> = {}): Env => ({ ...(env as Env), OAUTH_ISSUER: ISSUER, MCP_TEST_AUTH: undefined, ...more });

let address = 0;
function call(method: string, path: string, init: { body?: string; type?: string; headers?: Record<string, string>; ip?: string; env?: Env } = {}): Promise<Response> {
	const url = new URL(ISSUER + path);
	const headers: Record<string, string> = { "CF-Connecting-IP": init.ip ?? `198.51.100.${++address % 250}`, ...init.headers };
	if (init.type) headers["Content-Type"] = init.type;
	const request = new Request(url, { method, headers, body: init.body });
	const routes = [...mcpRoutes, ...oauthRoutes];
	const match = routes.find((r) => (r.method === "*" || r.method === method) && r.pattern.test(url))!;
	return match.handle(request, init.env ?? vars(), url);
}

const register = (meta: unknown, ip?: string) => call("POST", "/oauth/register", { body: JSON.stringify(meta), type: "application/json", ip });
const form = (fields: Record<string, string>) => new URLSearchParams(fields).toString();

async function challenge(verifier: string): Promise<string> {
	const digest = new Uint8Array(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(verifier)));
	return btoa(String.fromCharCode(...digest)).replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "");
}

// grant registers a client, approves it for tenant as the consent page will
// (completeAuthorization), and exchanges the code at /oauth/token.
async function grant(tenant: string, scope = "agents:read agents:write") {
	const redirect = "http://127.0.0.1:9/cb";
	const client = (await (await register({ redirect_uris: [redirect], client_name: "test" })).json()) as { client_id: string };
	const verifier = "v".repeat(43) + crypto.randomUUID();
	const q = new URLSearchParams({ response_type: "code", client_id: client.client_id, redirect_uri: redirect, scope, state: "s", code_challenge: await challenge(verifier), code_challenge_method: "S256", resource: ISSUER + "/mcp" });
	const oauth = authorizationServer(ISSUER).getOAuthApi(vars());
	const request = await oauth.parseAuthRequest(new Request(`${ISSUER}/oauth/authorize?${q}`));
	const { redirectTo } = await oauth.completeAuthorization({ request, userId: await grantUser(tenant), scope: request.scope, props: { tenant, keyId: "key_owner", at: Date.now() }, metadata: {}, revokeExistingGrants: false });
	const code = new URL(redirectTo).searchParams.get("code")!;
	const r = await call("POST", "/oauth/token", { type: "application/x-www-form-urlencoded", body: form({ grant_type: "authorization_code", code, redirect_uri: redirect, client_id: client.client_id, code_verifier: verifier, resource: ISSUER + "/mcp" }) });
	expect(r.status, await r.clone().text()).toBe(200);
	return { client: client.client_id, ...((await r.json()) as { access_token: string; refresh_token: string; scope: string }) };
}

const list = JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/list" });
const mcp = (token: string) => call("POST", "/mcp", { body: list, type: "application/json", headers: { Accept: "application/json, text/event-stream", Authorization: `Bearer ${token}` } });

describe("discovery", () => {
	it("serves the protected resource as the Go relay does, on both paths", async () => {
		for (const path of ["/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"]) {
			const r = await call("GET", path);
			expect(r.status, path).toBe(200);
			expect(await r.text(), path).toBe(`{"authorization_servers":["${ISSUER}"],"resource":"${ISSUER}/mcp","scopes_supported":["agents:read","agents:write"]}\n`);
		}
	});

	it("serves the library's authorization-server metadata, S256 only", async () => {
		const r = await call("GET", "/.well-known/oauth-authorization-server");
		expect(r.status).toBe(200);
		expect(r.headers.get("Cache-Control")).toBe("no-store");
		expect(await r.json()).toMatchObject({
			issuer: ISSUER,
			authorization_endpoint: ISSUER + "/oauth/authorize",
			token_endpoint: ISSUER + "/oauth/token",
			registration_endpoint: ISSUER + "/oauth/register",
			scopes_supported: ["agents:read", "agents:write"],
			code_challenge_methods_supported: ["S256"],
		});
	});

	it("has no OAuth without an issuer", async () => {
		for (const [method, path] of [["GET", "/.well-known/oauth-protected-resource"], ["GET", "/.well-known/oauth-authorization-server"], ["POST", "/oauth/register"], ["POST", "/oauth/token"]]) {
			expect((await call(method, path, { env: vars({ OAUTH_ISSUER: undefined }) })).status, path).toBe(404);
		}
	});
});

describe("registration", () => {
	it("registers a public client with https or loopback callbacks", async () => {
		const r = await register({ redirect_uris: ["https://client.example/cb", "http://127.0.0.1/cb"], client_name: "Client" });
		expect(r.status).toBe(201);
		expect(((await r.json()) as { client_id: string }).client_id).toBeTruthy();
	});

	it("keeps the Go relay's refusals", async () => {
		const meta = { status: 400, error: "invalid_client_metadata" };
		const redirect = { status: 400, error: "invalid_redirect_uri" };
		for (const [name, body, want] of [
			["no callbacks", { redirect_uris: [] }, meta],
			["nine callbacks", { redirect_uris: Array.from({ length: 9 }, (_, i) => `https://c.example/${i}`) }, meta],
			["a long name", { redirect_uris: ["https://c.example/cb"], client_name: "n".repeat(121) }, meta],
			["a confidential client", { redirect_uris: ["https://c.example/cb"], token_endpoint_auth_method: "client_secret_basic" }, meta],
			["a long callback", { redirect_uris: ["https://c.example/" + "x".repeat(2048)] }, redirect],
			["callbacks past 4096 bytes", { redirect_uris: ["a", "b", "c"].map((p) => `https://c.example/${p}` + "x".repeat(1500)) }, redirect],
		] as const) {
			const r = await register(body);
			expect({ status: r.status, error: ((await r.json()) as { error: string }).error }, name).toEqual(want);
		}
		const plain = await register({ redirect_uris: ["http://client.example/cb"] });
		expect(plain.status, "plain http off loopback").toBe(400);
		const big = await call("POST", "/oauth/register", { body: JSON.stringify({ redirect_uris: ["https://c.example/cb"], pad: "x".repeat(16 << 10) }), type: "application/json" });
		expect(big.status, "over 16 KiB").toBe(400);
	});

	it("allows 5 registrations per client network, then 429 for a minute", async () => {
		const statuses = [];
		for (let i = 0; i < 6; i++) statuses.push((await register({ redirect_uris: ["https://c.example/cb"] }, "203.0.113.77")).status);
		expect(statuses).toEqual([201, 201, 201, 201, 201, 429]);
		const refused = await register({ redirect_uris: ["https://c.example/cb"] }, "203.0.113.77");
		expect(refused.headers.get("Retry-After")).toBe("60");
		expect(await refused.json()).toEqual({ error: "temporarily_unavailable", error_description: "Too many client registrations" });
	});
});

describe("a grant", () => {
	it("reaches /mcp as its tenant, with Go's sender, through refresh, until revoked", async () => {
		const tenant = "tenant-" + crypto.randomUUID();
		const g = await grant(tenant);
		expect(g.scope).toBe("agents:read agents:write");
		expect(g.access_token).not.toContain(tenant); // the library's token carries its userId in clear
		expect((await mcp(g.access_token)).status).toBe(200);

		const grants = await authorizationServer(ISSUER).getOAuthApi(vars()).listUserGrants(await grantUser(tenant));
		expect(grants.items).toHaveLength(1);
		const auth = (o: string) => bearerAuth(vars(), new Request(ISSUER + "/mcp", { headers: { Authorization: `Bearer ${o}` } }));
		expect(await auth(g.access_token)).toEqual({ tenant, scopes: ["read", "write"], sender: "relay-mcp-" + grants.items[0].id });

		const r = await call("POST", "/oauth/token", { type: "application/x-www-form-urlencoded", body: form({ grant_type: "refresh_token", refresh_token: g.refresh_token, client_id: g.client }) });
		expect(r.status).toBe(200);
		const fresh = (await r.json()) as { access_token: string; refresh_token: string };
		expect(fresh.refresh_token).not.toBe(g.refresh_token);
		expect(await auth(fresh.access_token)).toEqual({ tenant, scopes: ["read", "write"], sender: "relay-mcp-" + grants.items[0].id });

		// Go's /oauth/revoke, served at the library's token endpoint.
		const revoked = await call("POST", "/oauth/revoke", { type: "application/x-www-form-urlencoded", body: form({ token: fresh.refresh_token, client_id: g.client }) });
		expect(revoked.status).toBe(200);
		expect((await mcp(fresh.access_token)).status).toBe(401);
	});

	it("with only agents:read, reads but cannot send", async () => {
		const g = await grant("tenant-" + crypto.randomUUID(), "agents:read");
		const auth = await bearerAuth(vars(), new Request(ISSUER + "/mcp", { headers: { Authorization: `Bearer ${g.access_token}` } }));
		expect(auth).toMatchObject({ scopes: ["read"] });
	});

	it("is Go's 401 for a token from nowhere", async () => {
		const r = await mcp("rw_not-a-token");
		expect(r.status).toBe(401);
		expect(r.headers.get("WWW-Authenticate")).toBe(`Bearer resource_metadata="${ISSUER}/.well-known/oauth-protected-resource/mcp", scope="agents:read agents:write"`);
	});
});
