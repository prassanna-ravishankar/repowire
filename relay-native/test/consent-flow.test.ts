// Lane C, decision 1: the consent page and its POST, end to end, as the Go
// relay's oauthAuthorize and oauthConsent behave: a sealed request bound to
// this browser, the owner's key with a connected daemon, one code per
// approval, and the refusals in Go's words.
import { env, exports } from "cloudflare:workers";
import { describe, expect, it, vi } from "vitest";
import type { Env } from "../src/env";
import worker from "../src/index";
import { RegistryUnavailable, secretHash, validate } from "../src/keys";
import { mcpRoutes } from "../src/mcp/routes";
import { CONSENT_DEVICE_KEY } from "../src/oauth/consent";
import { oauthRoutes } from "../src/oauth/routes";
import { authorizationServer, consentUsed, grantUser, seal, unseal } from "../src/oauth/server";
import imported from "./fixtures/oauth-client-import.golden.json";

const ISSUER = "http://127.0.0.1:8788";
const REDIRECT = "http://127.0.0.1:9/cb";
const vars = (more: Partial<Env> = {}): Env => ({ ...(env as Env), OAUTH_ISSUER: ISSUER, OAUTH_KEY: "test-oauth-key", MCP_TEST_AUTH: undefined, ...more });

let address = 0;
function call(method: string, path: string, init: { body?: string; type?: string; headers?: Record<string, string>; env?: Env } = {}): Promise<Response> {
	const url = new URL(ISSUER + path);
	const headers: Record<string, string> = { "CF-Connecting-IP": `192.0.2.${++address % 250}`, ...init.headers };
	if (init.type) headers["Content-Type"] = init.type;
	const match = [...mcpRoutes, ...oauthRoutes].find((r) => (r.method === "*" || r.method === method) && r.pattern.test(url))!;
	return match.handle(new Request(url, { method, headers, body: init.body }), init.env ?? vars(), url);
}

let client: string | undefined;
async function clientId(): Promise<string> {
	client ??= ((await (await call("POST", "/oauth/register", { body: JSON.stringify({ redirect_uris: [REDIRECT], client_name: "Flow <client>" }), type: "application/json" })).json()) as { client_id: string }).client_id;
	return client;
}

async function pkce() {
	const verifier = "v".repeat(43) + crypto.randomUUID();
	const digest = new Uint8Array(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(verifier)));
	return { verifier, challenge: btoa(String.fromCharCode(...digest)).replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "") };
}

// open shows the consent page; it returns the sealed request and the
// browser's nonce cookie.
async function open(scope = "agents:read agents:write", redirect = REDIRECT, client?: string) {
	const { verifier, challenge } = await pkce();
	const q = new URLSearchParams({ response_type: "code", client_id: client ?? (await clientId()), redirect_uri: redirect, scope, state: "st", code_challenge: challenge, code_challenge_method: "S256", resource: ISSUER + "/mcp" });
	const r = await call("GET", `/oauth/authorize?${q}`);
	const html = await r.text();
	const nonce = /rw_oauth_csrf=([^;]+)/.exec(r.headers.get("Set-Cookie") ?? "")?.[1] ?? "";
	const sealed = /name="request" value="([^"]+)"/.exec(html)?.[1] ?? "";
	return { status: r.status, html, nonce, sealed, verifier, headers: r.headers };
}

function decide(sealed: string, nonce: string, fields: Record<string, string>, more: { env?: Env; cookie?: string } = {}) {
	const cookie = [nonce && `rw_oauth_csrf=${nonce}`, more.cookie].filter(Boolean).join("; ");
	return call("POST", "/oauth/authorize", { type: "application/x-www-form-urlencoded", body: new URLSearchParams({ request: sealed, ...fields }).toString(), headers: cookie ? { Cookie: cookie } : {}, env: more.env });
}

// online connects a daemon for key's account for the length of fn.
async function online<T>(key: string, fn: () => Promise<T>): Promise<T> {
	const dial = await exports.default.fetch("https://relay.test/ws/relay?daemon_id=consent-desk", { headers: { Upgrade: "websocket", Authorization: `Bearer ${key}` } });
	const ws = dial.webSocket!;
	ws.accept();
	try {
		return await fn();
	} finally {
		ws.close();
	}
}

const newKey = () => "rw_test_" + crypto.randomUUID().replaceAll("-", "");
const unescape = (s: string) => s.replaceAll("&#43;", "+").replaceAll("&#34;", '"').replaceAll("&amp;", "&");

describe("the consent page", () => {
	it("shows Go's page for a good request, sealed to this browser", async () => {
		const page = await open();
		expect(page.status).toBe(200);
		expect(page.headers.get("Content-Type")).toBe("text/html; charset=utf-8");
		expect(page.headers.get("Cache-Control")).toBe("no-store");
		expect(page.headers.get("Set-Cookie")).toMatch(/^rw_oauth_csrf=[A-Za-z0-9_-]{43}; Path=\/oauth; Max-Age=600; HttpOnly; SameSite=Lax$/);
		expect(page.html).toContain("<strong>Flow &lt;client&gt;</strong>");
		expect(page.html).toContain("send messages and work requests");
		expect(page.html).toContain('name="relay_secret"');
		expect(await unseal(vars(), unescape(page.sealed))).toMatchObject({ request: { clientId: await clientId(), redirectUri: REDIRECT, scope: ["agents:read", "agents:write"] } });
	});

	it("refuses an unregistered callback and an unknown client in Go's words", async () => {
		const bad = await open(undefined, "http://127.0.0.1:9/other");
		expect(bad.status).toBe(400);
		expect(JSON.parse(bad.html).error_description).toBe("Redirect URI is not registered for this client");
		const { challenge } = await pkce();
		const q = new URLSearchParams({ response_type: "code", client_id: "nobody", redirect_uri: REDIRECT, code_challenge: challenge, code_challenge_method: "S256", resource: ISSUER + "/mcp" });
		const r = await call("GET", `/oauth/authorize?${q}`);
		expect(r.status).toBe(400);
		expect(((await r.json()) as { error_description: string }).error_description).toContain("Client registration expired or is unknown");
	});

	it("is 503 without OAUTH_KEY, never an unsigned request", async () => {
		const { challenge } = await pkce();
		const q = new URLSearchParams({ response_type: "code", client_id: await clientId(), redirect_uri: REDIRECT, code_challenge: challenge, code_challenge_method: "S256", resource: ISSUER + "/mcp" });
		const r = await call("GET", `/oauth/authorize?${q}`, { env: vars({ OAUTH_KEY: undefined }) });
		expect(r.status).toBe(503);
	});
});

describe("approving", () => {
	it("issues one code for the owner's key with a daemon online, signs the browser in, and the grant reaches /mcp", async () => {
		const key = newKey();
		const page = await open();
		const sealed = unescape(page.sealed);
		const r = await online(key, () => decide(sealed, page.nonce, { decision: "allow", relay_secret: key }));
		expect(r.status).toBe(303);
		const back = new URL(r.headers.get("Location")!);
		expect(back.origin + back.pathname).toBe(REDIRECT);
		expect(back.searchParams.get("state")).toBe("st");
		expect(back.searchParams.get("iss")).toBe(ISSUER);
		expect(r.headers.get("Set-Cookie")).toBe(`rw_token=${key}; Path=/; Max-Age=2592000; HttpOnly; SameSite=Lax`);

		const t = await call("POST", "/oauth/token", { type: "application/x-www-form-urlencoded", body: new URLSearchParams({ grant_type: "authorization_code", code: back.searchParams.get("code")!, redirect_uri: REDIRECT, client_id: await clientId(), code_verifier: page.verifier, resource: ISSUER + "/mcp" }).toString() });
		expect(t.status).toBe(200);
		const { access_token } = (await t.json()) as { access_token: string };
		const summary = await authorizationServer(ISSUER).getOAuthApi(vars()).unwrapToken<{ tenant: string; keyId: string }>(access_token);
		const owner = (await validate(env as Env, key))!;
		expect(summary?.grant.props).toMatchObject({ tenant: owner.tenant, keyId: owner.keyId });
		expect(summary?.userId).toBe(await grantUser(vars(), owner.tenant));
		const mcp = await call("POST", "/mcp", { type: "application/json", body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/list" }), headers: { Accept: "application/json, text/event-stream", Authorization: `Bearer ${access_token}` } });
		expect(mcp.status).toBe(200);

		// The same approval again: Go's "already used".
		const again = await online(key, () => decide(sealed, page.nonce, { decision: "allow", relay_secret: key }));
		expect(again.status).toBe(400);
		expect(((await again.json()) as { error_description: string }).error_description).toBe("Consent was already used");
	});

	it("takes the dashboard cookie in place of the secret", async () => {
		const key = newKey();
		const page = await open();
		const r = await online(key, () => decide(unescape(page.sealed), page.nonce, { decision: "allow" }, { cookie: `rw_token=${key}` }));
		expect(r.status).toBe(303);
		expect(new URL(r.headers.get("Location")!).searchParams.get("code")).toBeTruthy();
	});

	it("sends a denial back to the client as access_denied", async () => {
		const page = await open();
		const r = await decide(unescape(page.sealed), page.nonce, { decision: "deny" });
		expect(r.status).toBe(303);
		const back = new URL(r.headers.get("Location")!);
		expect(back.searchParams.get("error")).toBe("access_denied");
		expect(back.searchParams.get("state")).toBe("st");
		expect(back.searchParams.get("iss")).toBe(ISSUER);
		expect(back.searchParams.get("code")).toBeNull();
	});
});

describe("refusing", () => {
	const refusal = async (r: Response) => ({ status: r.status, alert: /<p role="alert">([^<]*)<\/p>/.exec(await r.text())?.[1] });

	it("refuses a key whose account has no daemon online", async () => {
		const page = await open();
		const r = await decide(unescape(page.sealed), page.nonce, { decision: "allow", relay_secret: newKey() });
		expect(await refusal(r)).toEqual({ status: 403, alert: "No connected daemon matches this secret. Check the secret and ensure your daemon is online, then try again." });
	});

	it("refuses a paired device's key, as the secret or the cookie, even with the daemon online", async () => {
		const owner = newKey();
		const device = newKey();
		const tenant = (await validate(env as Env, owner))!.tenant;
		await (env as Env).RELAY_DB.prepare("INSERT INTO relay_keys(key_hash,tenant_id,key_id,origin,label,created_at) VALUES(?,?,?,?,?,?)").bind(await secretHash(device), tenant, "key_consent_phone", "device", "phone", Date.now() * 1e6).run();
		const want = { status: 403, alert: CONSENT_DEVICE_KEY.replaceAll("'", "&#39;") };
		await online(owner, async () => {
			const a = await open();
			expect(await refusal(await decide(unescape(a.sealed), a.nonce, { decision: "allow", relay_secret: device }))).toEqual(want);
			const b = await open();
			expect(await refusal(await decide(unescape(b.sealed), b.nonce, { decision: "allow" }, { cookie: `rw_token=${device}` }))).toEqual(want);
		});
	});

	it("refuses a request from another browser, a tampered one, and an expired one", async () => {
		const key = newKey();
		const expired = "Authorization expired or browser session changed";
		const page = await open();
		const sealed = unescape(page.sealed);
		await online(key, async () => {
			for (const [name, r] of [
				["no nonce", await decide(sealed, "", { decision: "allow", relay_secret: key })],
				["another browser", await decide(sealed, "x".repeat(43), { decision: "allow", relay_secret: key })],
				["tampered", await decide(sealed.slice(0, -2) + (sealed.endsWith("AA") ? "BB" : "AA"), page.nonce, { decision: "allow", relay_secret: key })],
				["another OAUTH_KEY", await decide(sealed, page.nonce, { decision: "allow", relay_secret: key }, { env: vars({ OAUTH_KEY: "rotated" }) })],
			] as const) {
				expect(r.status, name).toBe(400);
				expect(((await r.json()) as { error_description: string }).error_description, name).toBe(expired);
			}
			const pending = (await unseal(vars(), sealed))!;
			const old = await seal(vars(), { ...pending, expires: Date.now() - 1 });
			const r = await decide(old, page.nonce, { decision: "allow", relay_secret: key });
			expect(((await r.json()) as { error_description: string }).error_description).toBe(expired);
		});
	});
});

describe("one code per approval", () => {
	it("keeps the used row at the 10-minute boundary, whatever the clock reads after the expiry check", async () => {
		const expires = Date.now() + 1000;
		const pending = { id: crypto.randomUUID(), request: {} as never, browser: "b", expires };
		const clock = vi.spyOn(Date, "now").mockReturnValue(expires + 1); // the prune's clock has crossed the mark
		try {
			expect(await consentUsed(vars(), pending, expires - 1)).toBe(true);
			expect(await consentUsed(vars(), pending, expires - 1)).toBe(false);
		} finally {
			clock.mockRestore();
		}
	});

	it("refuses a deny replayed after the allow, as Go's does", async () => {
		const key = newKey();
		const page = await open();
		const sealed = unescape(page.sealed);
		expect((await online(key, () => decide(sealed, page.nonce, { decision: "allow", relay_secret: key }))).status).toBe(303);
		const deny = await decide(sealed, page.nonce, { decision: "deny" });
		expect(deny.status).toBe(400);
		expect(((await deny.json()) as { error_description: string }).error_description).toBe("Consent was already used");
	});
});

describe("a key in its rotation overlap", () => {
	it("approves no app, though it still connects daemons (an intentional difference from Go)", async () => {
		const key = newKey();
		const page = await open();
		const r = await online(key, async () => {
			const rotated = await worker.fetch(new Request(ISSUER + "/api/v1/keys/rotate", { method: "POST", body: JSON.stringify({ keep_shares: true }), headers: { Authorization: `Bearer ${key}`, "Content-Type": "application/json", "CF-Connecting-IP": "192.0.2.251" } }), vars());
			expect(rotated.status).toBe(200);
			return decide(unescape(page.sealed), page.nonce, { decision: "allow", relay_secret: key });
		});
		expect(r.status).toBe(409);
		expect(r.headers.get("Content-Type")).toContain("text/html");
		expect(await r.text()).toContain("this key was rotated; use its successor");
	});

	it("still denies with it, as Go needs no key to deny", async () => {
		const key = newKey();
		const page = await open();
		const r = await online(key, async () => {
			const rotated = await worker.fetch(new Request(ISSUER + "/api/v1/keys/rotate", { method: "POST", body: JSON.stringify({ keep_shares: true }), headers: { Authorization: `Bearer ${key}`, "Content-Type": "application/json", "CF-Connecting-IP": "192.0.2.252" } }), vars());
			expect(rotated.status).toBe(200);
			return decide(unescape(page.sealed), page.nonce, { decision: "deny" }, { cookie: `rw_token=${key}` });
		});
		expect(r.status).toBe(303);
		expect(new URL(r.headers.get("Location")!).searchParams.get("error")).toBe("access_denied");
	});
});

describe("a key-registry outage", () => {
	it("on the consent page is the registry's error, not OAuth storage's", async () => {
		const db = (env as Env).RELAY_DB;
		const down = new Proxy(db, {
			get(target, prop) {
				if (prop === "prepare")
					return (sql: string) => {
						if (!sql.includes("relay_keys")) return target.prepare(sql);
						const fail = { bind: () => fail, first: () => Promise.reject(new Error("D1_ERROR: unavailable")), all: () => Promise.reject(new Error("D1_ERROR: unavailable")), run: () => Promise.reject(new Error("D1_ERROR: unavailable")), raw: () => Promise.reject(new Error("D1_ERROR: unavailable")) };
						return fail;
					};
				const v = Reflect.get(target, prop, target);
				return typeof v === "function" ? v.bind(target) : v;
			},
		});
		const { challenge } = await pkce();
		const q = new URLSearchParams({ response_type: "code", client_id: await clientId(), redirect_uri: REDIRECT, scope: "agents:read", state: "st", code_challenge: challenge, code_challenge_method: "S256", resource: ISSUER + "/mcp" });
		const log = vi.spyOn(console, "error").mockImplementation(() => {});
		try {
			await expect(call("GET", `/oauth/authorize?${q}`, { env: vars({ RELAY_DB: down }), headers: { Cookie: `rw_token=${newKey()}` } })).rejects.toBeInstanceOf(RegistryUnavailable);
		} finally {
			log.mockRestore();
		}
	});
});

// The stage-2 re-sign-in: a client that kept its Go client_id but no refresh
// token reaches consent only if its registration came over. The entry is the
// one migrate/oauth_clients.py writes (its test checks the same fixture), so a
// library upgrade that changes its client record fails here, not at cutover.
describe("a client registration imported from the Go relay", () => {
	it("reaches consent, a code and the tools, and Go's refresh token is invalid_grant, not invalid_client", async () => {
		const [entry] = imported.kv;
		await (env as Env).OAUTH_KV.put(entry.key, entry.value, { expiration: entry.expiration });
		const id = (JSON.parse(entry.value) as { clientId: string }).clientId;
		const key = newKey();
		const page = await open("agents:read agents:write", REDIRECT, id);
		expect(page.status).toBe(200);
		expect(page.html).toContain("<strong>Golden &lt;client&gt;</strong>");
		const r = await online(key, () => decide(unescape(page.sealed), page.nonce, { decision: "allow", relay_secret: key }));
		expect(r.status).toBe(303);
		const code = new URL(r.headers.get("Location")!).searchParams.get("code")!;
		const t = await call("POST", "/oauth/token", { type: "application/x-www-form-urlencoded", body: new URLSearchParams({ grant_type: "authorization_code", code, redirect_uri: REDIRECT, client_id: id, code_verifier: page.verifier, resource: ISSUER + "/mcp" }).toString() });
		expect(t.status).toBe(200);
		const { access_token } = (await t.json()) as { access_token: string };
		const mcp = await call("POST", "/mcp", { type: "application/json", body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/list" }), headers: { Accept: "application/json, text/event-stream", Authorization: `Bearer ${access_token}` } });
		expect(mcp.status).toBe(200);

		// A Go refresh token (go-oauth2's opaque form): the client is known,
		// so the SDK drops only its tokens and keeps its registration.
		const refresh = await call("POST", "/oauth/token", { type: "application/x-www-form-urlencoded", body: new URLSearchParams({ grant_type: "refresh_token", refresh_token: "ZJQ5NTGXMJKTNDZLZS01MZK2LWE5NTMTODLKZJC0ZDY1NZA2", client_id: id, resource: ISSUER + "/mcp" }).toString() });
		expect(refresh.status).toBe(400);
		expect(((await refresh.json()) as { error: string }).error).toBe("invalid_grant");
		expect(await authorizationServer(ISSUER).getOAuthApi(vars()).lookupClient(id)).toMatchObject({ clientId: id, clientName: "Golden <client>", redirectUris: [REDIRECT], tokenEndpointAuthMethod: "none" });
	});
});
