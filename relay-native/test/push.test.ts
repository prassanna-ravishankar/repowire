// Lane D's push, in workerd against a local D1: the APNs provider token, how
// each APNs answer is read, bindings and challenges, and the verify route
// (test/setup.ts applies the migrations).
// Apple is never called: fetch is stubbed per test.
import { env } from "cloudflare:workers";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import worker from "../src/index";
import { validate } from "../src/keys";
import { apnsFrom, post } from "../src/push/apns";
import type { PushEnv } from "../src/push/env";
import { handlePush, observeRegistration } from "../src/push/index";
import { dropKeyBindings, openChallenge, verifyChallenge } from "../src/push/store";

const db = env.RELAY_DB;

let keys: CryptoKeyPair;
let pkcs8: string;

beforeEach(async () => {
	keys ??= (await crypto.subtle.generateKey({ name: "ECDSA", namedCurve: "P-256" }, true, ["sign", "verify"])) as CryptoKeyPair;
	pkcs8 ??= btoa(String.fromCharCode(...new Uint8Array((await crypto.subtle.exportKey("pkcs8", keys.privateKey)) as ArrayBuffer)));
});

afterEach(() => vi.restoreAllMocks());

const unique = () => crypto.randomUUID().replaceAll("-", "");
const token = () => unique() + unique(); // 64 lowercase hex

// A fresh team per test: the provider token is cached per isolate by team/key id.
function pushEnv(extra: Partial<PushEnv> = {}): PushEnv {
	return { RELAY_DB: db, APNS_KEY: pkcs8, APNS_TEAM_ID: "T" + unique().slice(0, 9), APNS_KEY_ID: "K" + unique().slice(0, 9), APNS_TOPIC: "io.repowire.test", APNS_ENDPOINT: "http://127.0.0.1:9", ...extra };
}

type Sent = { url: string; headers: Record<string, string>; body: Record<string, unknown> };

// stubApple answers each push with answer(token); it records what was sent.
function stubApple(answer: (token: string) => [number, string] = () => [200, ""]): Sent[] {
	const sent: Sent[] = [];
	vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
		const url = String(input);
		sent.push({ url, headers: Object.fromEntries(new Headers(init?.headers)), body: JSON.parse(String(init?.body)) });
		const [status, reason] = answer(url.slice(url.lastIndexOf("/") + 1));
		return new Response(reason ? JSON.stringify({ reason }) : null, { status });
	});
	return sent;
}

async function bind(t: string, tenant: string, keyHash = ""): Promise<void> {
	const nonce = await openChallenge(db, t, tenant);
	expect(await verifyChallenge(db, t, nonce!, tenant, keyHash)).toBe(true);
}

function b64urlBytes(s: string): Uint8Array {
	return Uint8Array.from(atob(s.replace(/-/g, "+").replace(/_/g, "/")), (c) => c.charCodeAt(0));
}

async function push(e: PushEnv, tenant: string, frame: Record<string, unknown>): Promise<Record<string, unknown>> {
	let out: Record<string, unknown> = {};
	await handlePush(e, { type: "push", id: "p1", ...frame }, { tenant, daemonId: "desk", send: (f) => (out = f) });
	return out;
}

describe("provider token", () => {
	it("is an ES256 JWT that verifies with the key's public half", async () => {
		const e = pushEnv();
		const apns = apnsFrom(e);
		if (!apns || typeof apns === "string") throw new Error(String(apns));
		const [h, c, sig] = (await apns.bearer()).split(".");
		expect(JSON.parse(new TextDecoder().decode(b64urlBytes(h)))).toEqual({ alg: "ES256", kid: e.APNS_KEY_ID });
		const claims = JSON.parse(new TextDecoder().decode(b64urlBytes(c)));
		expect(claims.iss).toBe(e.APNS_TEAM_ID);
		expect(Math.abs(claims.iat - Date.now() / 1000)).toBeLessThan(5);
		const raw = b64urlBytes(sig);
		expect(raw.length).toBe(64); // r||s, not DER
		expect(await crypto.subtle.verify({ name: "ECDSA", hash: "SHA-256" }, keys.publicKey, raw, new TextEncoder().encode(`${h}.${c}`))).toBe(true);
	});

	it("is minted once for concurrent callers on a cold isolate, and reused after", async () => {
		const e = pushEnv();
		const apns = apnsFrom(e) as Exclude<ReturnType<typeof apnsFrom>, string | null>;
		const tokens = await Promise.all([1, 2, 3, 4, 5].map(() => apns.bearer()));
		expect(new Set(tokens).size).toBe(1);
		expect(await apns.bearer()).toBe(tokens[0]);
		const { n } = (await db.prepare(`SELECT COUNT(*) AS n FROM push_provider_tokens WHERE id = ?`).bind(`${e.APNS_TEAM_ID}/${e.APNS_KEY_ID}`).first<{ n: number }>())!;
		expect(n).toBe(1);
	});

	it("is the one another isolate stored, while it is fresh", async () => {
		const e = pushEnv();
		await db.prepare(`INSERT INTO push_provider_tokens(id, jwt, minted_at) VALUES (?, 'stored.by.another', ?)`).bind(`${e.APNS_TEAM_ID}/${e.APNS_KEY_ID}`, Date.now() - 10 * 60_000).run();
		expect(await (apnsFrom(e) as { bearer(): Promise<string> }).bearer()).toBe("stored.by.another");
	});

	it("is minted anew, and stored, once the stored one is 50 minutes old", async () => {
		const e = pushEnv();
		const id = `${e.APNS_TEAM_ID}/${e.APNS_KEY_ID}`;
		await db.prepare(`INSERT INTO push_provider_tokens(id, jwt, minted_at) VALUES (?, 'stale', ?)`).bind(id, Date.now() - 51 * 60_000).run();
		const fresh = await (apnsFrom(e) as { bearer(): Promise<string> }).bearer();
		expect(fresh).not.toBe("stale");
		expect((await db.prepare(`SELECT jwt FROM push_provider_tokens WHERE id = ?`).bind(id).first<{ jwt: string }>())!.jwt).toBe(fresh);
	});
});

describe("config", () => {
	it("is off with nothing set, and refuses a partial set or a non-loopback endpoint", () => {
		expect(apnsFrom({ RELAY_DB: db })).toBeNull();
		expect(apnsFrom({ RELAY_DB: db, APNS_TOPIC: "x" })).toMatch(/misconfigured.*together/);
		expect(apnsFrom(pushEnv({ APNS_ENDPOINT: "https://stub.example.com" }))).toMatch(/local test stub/);
	});

	it("knows only production and sandbox", () => {
		const apns = apnsFrom(pushEnv({ APNS_ENDPOINT: undefined })) as { host(e: string): string | undefined };
		expect(apns.host("production")).toBe("https://api.push.apple.com");
		expect(apns.host("sandbox")).toBe("https://api.sandbox.push.apple.com");
		expect(apns.host("toString")).toBeUndefined();
		expect(apns.host("constructor")).toBeUndefined();
	});
});

describe("an APNs answer", () => {
	const apns = () => apnsFrom(pushEnv()) as Exclude<ReturnType<typeof apnsFrom>, string | null>;

	it.each([
		[400, "BadDeviceToken"],
		[410, "Unregistered"],
		[400, "DeviceTokenNotForTopic"],
	])("%i %s is a dead token", async (status, reason) => {
		stubApple(() => [status, reason]);
		expect(await post(apns(), "http://127.0.0.1:9", token(), "alert", {})).toEqual({ dead: true });
	});

	it.each([
		[400, "BadTopic"],
		[403, "InvalidProviderToken"],
		[429, "TooManyRequests"],
		[500, "InternalServerError"],
		[503, "ServiceUnavailable"],
	])("%i %s is an error, spelled as Go spells it", async (status, reason) => {
		stubApple(() => [status, reason]);
		expect(await post(apns(), "http://127.0.0.1:9", token(), "alert", {})).toEqual({ dead: false, error: `APNs ${status} ${reason}` });
	});

	it("that never comes is an error", async () => {
		vi.spyOn(globalThis, "fetch").mockRejectedValue(new Error("connection refused"));
		expect(await post(apns(), "http://127.0.0.1:9", token(), "alert", {})).toEqual({ dead: false, error: "APNs: connection refused" });
	});

	it("is asked with Go's headers: priority 5 for background, a collapse id only up to 64 bytes", async () => {
		const sent = stubApple();
		const a = apns();
		await post(a, "http://127.0.0.1:9", token(), "background", {});
		await post(a, "http://127.0.0.1:9", token(), "alert", {}, "é".repeat(32)); // 64 bytes
		await post(a, "http://127.0.0.1:9", token(), "alert", {}, "é".repeat(33)); // 66 bytes, 33 UTF-16 units
		expect(sent[0].headers["apns-priority"]).toBe("5");
		expect(sent[0].headers["apns-push-type"]).toBe("background");
		expect(sent[1].headers["apns-collapse-id"]).toBe("é".repeat(32));
		expect(sent[2].headers["apns-collapse-id"]).toBeUndefined();
		expect(sent[1].headers.authorization).toMatch(/^bearer [\w-]+\.[\w-]+\.[\w-]+$/);
	});
});

describe("a push frame", () => {
	it("goes only to tokens bound to the daemon's tenant", async () => {
		const e = pushEnv();
		const [mine, theirs, nobodys] = [token(), token(), token()];
		await bind(mine, "t-" + unique());
		const tenant = "t-" + unique();
		await bind(theirs, "t-" + unique());
		await bind(mine, tenant); // a verified registration by another tenant moves the token
		const sent = stubApple();
		const out = await push(e, tenant, { push_id: "c1", title: "t", body: "b", thread_id: "th", category: "cat", data: { k: "v" }, devices: [mine, theirs, nobodys].map((t) => ({ token: t, environment: "sandbox" })) });
		expect(out).toEqual({ type: "push_result", id: "p1", unbound_tokens: [theirs, nobodys] });
		expect(sent.map((s) => s.url)).toEqual([`http://127.0.0.1:9/3/device/${mine}`]);
		expect(sent[0].body).toEqual({ aps: { alert: { title: "t", body: "b" }, sound: "default", "thread-id": "th", category: "cat" }, repowire: { k: "v" } });
		expect(sent[0].headers["apns-collapse-id"]).toBe("c1");
	});

	it.each([
		[400, "BadDeviceToken"],
		[410, "Unregistered"],
		[400, "DeviceTokenNotForTopic"],
	])("unbinds a token APNs calls dead (%i %s)", async (status, reason) => {
		const [e, tenant, t] = [pushEnv(), "t-" + unique(), token()];
		await bind(t, tenant);
		stubApple(() => [status, reason]);
		expect(await push(e, tenant, { devices: [{ token: t, environment: "sandbox" }] })).toEqual({ type: "push_result", id: "p1", invalid_tokens: [t] });
		expect(await db.prepare(`SELECT 1 FROM push_bindings WHERE token = ?`).bind(t).first()).toBeNull();
	});

	it.each([
		[400, "BadTopic"],
		[403, "InvalidProviderToken"],
		[429, "TooManyRequests"],
		[500, "InternalServerError"],
	])("keeps the binding on any other refusal (%i %s)", async (status, reason) => {
		const [e, tenant, t] = [pushEnv(), "t-" + unique(), token()];
		await bind(t, tenant);
		stubApple(() => [status, reason]);
		expect(await push(e, tenant, { devices: [{ token: t, environment: "sandbox" }] })).toEqual({ type: "push_result", id: "p1", error: `APNs ${status} ${reason}` });
		expect(await db.prepare(`SELECT user_id FROM push_bindings WHERE token = ?`).bind(t).first()).toEqual({ user_id: tenant });
	});

	it("is refused, under its id, when push is off, misconfigured, malformed or over the rate", async () => {
		const tenant = "t-" + unique();
		expect(await push({ RELAY_DB: db }, tenant, { devices: [] })).toEqual({ type: "push_result", id: "p1", error: "push is not configured on this relay" });
		expect((await push(pushEnv({ APNS_ENDPOINT: "https://x.example" }), tenant, {})).error).toMatch(/misconfigured/);
		expect((await push(pushEnv(), tenant, { devices: "nope" })).error).toBe("invalid push frame");
		const e = pushEnv();
		const errors = [];
		for (let i = 0; i < 31; i++) errors.push((await push(e, tenant, { devices: [] })).error);
		expect(errors.slice(0, 29).every((x) => x !== "push rate limit exceeded")).toBe(true); // one was spent on "invalid push frame"
		expect(errors[30]).toBe("push rate limit exceeded");
	});
});

describe("a possession challenge", () => {
	it("binds once: a spent nonce, a wrong one, another tenant's or an expired one never binds", async () => {
		const [t, tenant] = [token(), "t-" + unique()];
		const nonce = (await openChallenge(db, t, tenant))!;
		expect(nonce).toMatch(/^pv_[\w-]{32}$/);
		expect(await verifyChallenge(db, t, "pv_wrong", tenant, "")).toBe(false);
		expect(await verifyChallenge(db, t, nonce, "t-other", "")).toBe(false);
		expect(await verifyChallenge(db, t, nonce, tenant, "kh")).toBe(true);
		expect(await verifyChallenge(db, t, nonce, tenant, "kh")).toBe(false);
		expect(await db.prepare(`SELECT user_id, key_hash FROM push_bindings WHERE token = ?`).bind(t).first()).toEqual({ user_id: tenant, key_hash: "kh" });
		const late = (await openChallenge(db, token(), tenant, Date.now() - 11 * 60_000))!;
		expect(await verifyChallenge(db, t, late, tenant, "")).toBe(false);
	});

	it("binds once even when two echoes race", async () => {
		const [t, tenant] = [token(), "t-" + unique()];
		const nonce = (await openChallenge(db, t, tenant))!;
		const both = await Promise.all([verifyChallenge(db, t, nonce, tenant, ""), verifyChallenge(db, t, nonce, tenant, "")]);
		expect(both.filter(Boolean)).toHaveLength(1);
	});

	it("keeps a tenant's 20 newest bindings", async () => {
		const tenant = "t-" + unique();
		const tokens = Array.from({ length: 21 }, token);
		for (const [i, t] of tokens.entries()) {
			const nonce = (await openChallenge(db, t, tenant))!;
			await verifyChallenge(db, t, nonce, tenant, "", Date.now() + i * 1000);
		}
		const { results } = await db.prepare(`SELECT token FROM push_bindings WHERE user_id = ?`).bind(tenant).all<{ token: string }>();
		expect(results.map((r) => r.token).sort()).toEqual(tokens.slice(1).sort());
	});

	it("is refused past 20 open for one tenant, except one that replaces its own", async () => {
		const tenant = "t-" + unique();
		const tokens = Array.from({ length: 20 }, token);
		for (const t of tokens) expect(await openChallenge(db, t, tenant)).not.toBeNull();
		expect(await openChallenge(db, token(), tenant)).toBeNull();
		expect(await openChallenge(db, tokens[0], tenant)).not.toBeNull();
	});
});

describe("dropKeyBindings", () => {
	it("drops what the selected keys bound, in the caller's batch, and counts it", async () => {
		const tenant = "t-" + unique();
		const [a, b, c] = [token(), token(), token()];
		await bind(a, tenant, "kh-revoked");
		await bind(b, tenant, "kh-revoked");
		await bind(c, tenant, "kh-kept");
		const [dropped] = await db.batch([dropKeyBindings(db, "SELECT ?", "kh-revoked")]);
		expect(dropped.meta.changes).toBe(2);
		const { results } = await db.prepare(`SELECT token FROM push_bindings WHERE user_id = ?`).bind(tenant).all();
		expect(results).toEqual([{ token: c }]);
	});
});

describe("a registration seen through the tunnel", () => {
	it("opens a challenge, sent as a background push carrying the nonce", async () => {
		const [e, tenant, t] = [pushEnv(), "t-" + unique(), token()];
		const sent = stubApple();
		await observeRegistration(e, { method: "POST", path: "/push/devices", body: new TextEncoder().encode(JSON.stringify({ token: t.toUpperCase(), environment: "sandbox" })) }, 200, tenant);
		expect(sent).toHaveLength(1);
		expect(sent[0].headers["apns-push-type"]).toBe("background");
		const { nonce } = (await db.prepare(`SELECT nonce FROM push_challenges WHERE token = ? AND user_id = ?`).bind(t, tenant).first<{ nonce: string }>())!;
		expect(sent[0].body).toEqual({ aps: { "content-available": 1 }, repowire: { verify: nonce } });
	});

	it("does nothing for a refused registration or another path, and a delete unbinds", async () => {
		const [e, tenant, t] = [pushEnv(), "t-" + unique(), token()];
		const sent = stubApple();
		const body = new TextEncoder().encode(JSON.stringify({ token: t }));
		await observeRegistration(e, { method: "POST", path: "/push/devices", body }, 400, tenant);
		await observeRegistration(e, { method: "POST", path: "/peers", body }, 200, tenant);
		expect(sent).toHaveLength(0);
		await bind(t, tenant);
		await observeRegistration(e, { method: "DELETE", path: `/push/devices/${t}`, body: new Uint8Array() }, 200, "t-other");
		expect(await db.prepare(`SELECT 1 FROM push_bindings WHERE token = ?`).bind(t).first()).not.toBeNull(); // not theirs to drop
		await observeRegistration(e, { method: "DELETE", path: `/push/devices/${t}`, body: new Uint8Array() }, 200, tenant);
		expect(await db.prepare(`SELECT 1 FROM push_bindings WHERE token = ?`).bind(t).first()).toBeNull();
	});
});

describe("POST /push/devices/verify", () => {
	const verify = (body: unknown, key?: string) =>
		worker.fetch(new Request("https://relay/push/devices/verify", { method: "POST", headers: key ? { "X-API-Key": key } : {}, body: JSON.stringify(body) }), env as never);

	it("answers byte for byte as Go does: 401, 400, 403, then 200 bound", async () => {
		const key = "rw_unit-" + unique();
		const t = token();
		const nonce = (await openChallenge(db, t, (await validate(env, key))!.tenant))!;
		const body = async (r: Response) => [r.status, r.headers.get("Content-Type"), await r.text()];
		expect(await body(await verify({ token: t, nonce }, undefined))).toEqual([401, "application/json", '{"detail":"Invalid API key"}\n']);
		expect(await body(await verify({ token: t }, key))).toEqual([400, "application/json", '{"detail":"token and nonce are required"}\n']);
		expect(await body(await verify({ token: t, nonce: "pv_wrong" }, key))).toEqual([403, "application/json", '{"detail":"no matching challenge for this device"}\n']);
		expect(await body(await verify({ token: t.toUpperCase(), nonce }, key))).toEqual([200, "application/json", '{"bound":true,"ok":true}\n']);
	});

	// A paired device's key (lane B's relay_keys row, origin "device") lives in
	// its owner's tenant: the challenge its registration opened is there, and
	// the binding records the device key's own hash, so revoking the device
	// drops exactly what it verified.
	async function deviceKey(ownerTenant: string, revokedAt: number | null = null): Promise<{ key: string; hash: string }> {
		const key = "rw_device-" + unique();
		const hash = (await validate(env, key))!.hash; // no row yet: a plain key's hash
		await db
			.prepare(`INSERT INTO relay_keys (key_hash, tenant_id, key_id, origin, created_at, revoked_at) VALUES (?, ?, ?, 'device', ?, ?)`)
			.bind(hash, ownerTenant, "key_" + unique(), Date.now() * 1e6, revokedAt)
			.run();
		return { key, hash };
	}

	it("binds a device key's token into its owner's tenant, under the device key's hash", async () => {
		const owner = (await validate(env, "rw_owner-" + unique()))!.tenant;
		const device = await deviceKey(owner);
		const t = token();
		const nonce = (await openChallenge(db, t, owner))!;
		const r = await verify({ token: t, nonce }, device.key);
		expect([r.status, await r.text()]).toEqual([200, '{"bound":true,"ok":true}\n']);
		expect(await db.prepare(`SELECT user_id, key_hash FROM push_bindings WHERE token = ?`).bind(t).first()).toEqual({ user_id: owner, key_hash: device.hash });
	});

	it("refuses a revoked device key with 401, its challenge untouched", async () => {
		const owner = (await validate(env, "rw_owner-" + unique()))!.tenant;
		const device = await deviceKey(owner, (Date.now() - 1000) * 1e6);
		const t = token();
		const nonce = (await openChallenge(db, t, owner))!;
		const r = await verify({ token: t, nonce }, device.key);
		expect([r.status, await r.text()]).toEqual([401, '{"detail":"Invalid API key"}\n']);
		expect(await db.prepare(`SELECT nonce FROM push_challenges WHERE token = ? AND user_id = ?`).bind(t, owner).first()).toEqual({ nonce });
	});
});
