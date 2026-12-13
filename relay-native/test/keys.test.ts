// Lane B: keys, rotation, retired-key logging and the new-key limit, ported
// from the Go relay's keys_test, rotation_test and retired_test, against the
// Worker and D1 in workerd.
import { runDurableObjectAlarm, runInDurableObject } from "cloudflare:test";
import { env } from "cloudflare:workers";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Env } from "../src/env";
import worker from "../src/index";
import { RegistryUnavailable, keyStates, secretHash, validKeyShape, validate } from "../src/keys";
import type { Limiter } from "../src/limiter";

const E = env as unknown as Env;
let ipSeq = 0;
// Each test speaks from its own address, so the per-client limit is its own.
const freshIP = () => `198.51.100.${++ipSeq % 250}`;

function newKey(): string {
	return "rw_test-" + crypto.randomUUID().replaceAll("-", "");
}

async function call(path: string, init: RequestInit & { key?: string; ip?: string } = {}): Promise<Response> {
	const headers = new Headers(init.headers);
	if (init.key) headers.set("Authorization", `Bearer ${init.key}`);
	headers.set("CF-Connecting-IP", init.ip ?? freshIP());
	return worker.fetch(new Request("https://relay.test" + path, { ...init, headers }), E);
}

async function rotate(key: string, body: unknown = { keep_shares: true }, ip?: string): Promise<Response> {
	return call("/api/v1/keys/rotate", { method: "POST", key, ip, body: JSON.stringify(body) });
}

async function rotated(key: string, body?: unknown): Promise<string> {
	const r = await rotate(key, body);
	expect(r.status, await r.clone().text()).toBe(200);
	return ((await r.json()) as { api_key: string }).api_key;
}

// expire ends a recorded key's overlap now, as time passing would.
async function expire(key: string): Promise<void> {
	await E.RELAY_DB.prepare("UPDATE relay_keys SET expires_at=? WHERE key_hash=?")
		.bind((Date.now() - 1000) * 1e6, await secretHash(key))
		.run();
}

afterEach(() => vi.restoreAllMocks());

describe("validate", () => {
	it("accepts a well-formed key under its own hash, with no record", async () => {
		const key = newKey();
		const v = await validate(E, key);
		expect(v).toMatchObject({ key, tenant: "token-" + (await secretHash(key)), device: false, ends: null, keyId: "", recorded: false });
		expect((await keyStates(E, [v!.hash])).has(v!.hash)).toBe(false);
	});

	it("refuses a malformed key, counting bytes as Go's len does", async () => {
		expect(await validate(E, null)).toBeNull();
		expect(await validate(E, "rw_short")).toBeNull();
		expect(await validate(E, "xx_" + "a".repeat(20))).toBeNull();
		expect(validKeyShape("rw_" + "é".repeat(254))).toBe(true); // 3 + 508 bytes
		expect(validKeyShape("rw_" + "é".repeat(255))).toBe(false); // 513 bytes
		expect(validKeyShape("rw_é")).toBe(false); // 5 bytes
	});
});

describe("register", () => {
	it("mints a key the caller's user_id never chooses, and records nothing", async () => {
		const r = await call("/api/v1/register", { method: "POST", body: JSON.stringify({ user_id: "someone-else" }) });
		expect(r.status).toBe(200);
		const out = (await r.json()) as { api_key: string; user_id: string };
		expect(out.api_key).toMatch(/^rw_[A-Za-z0-9_-]{32}$/);
		expect(out.user_id).toBe("token-" + (await secretHash(out.api_key)));
		expect((await keyStates(E, [await secretHash(out.api_key)])).size).toBe(0);
		expect((await call("/api/v1/register", { method: "POST", body: "{}" })).status).toBe(400);
		expect((await call("/api/v1/register", { method: "GET" })).status).toBe(405);
	});
});

describe("rotation", () => {
	it("keeps the tenant, and the rotated key works until its overlap ends", async () => {
		const old = newKey();
		const tenant = (await validate(E, old))!.tenant;
		const next = await rotated(old);
		expect((await validate(E, next))!.tenant).toBe(tenant);
		const during = await validate(E, old);
		expect(during!.tenant).toBe(tenant);
		expect(during!.ends! - Date.now()).toBeGreaterThan(23 * 3600_000); // the default 24h overlap
		await expire(old);
		expect(await validate(E, old)).toBeNull();
		expect(await validate(E, next)).not.toBeNull();
		// A chain stays in the first key's tenant.
		expect((await validate(E, await rotated(next)))!.tenant).toBe(tenant);
	});

	it("lets a rotated key neither rotate again nor revoke, and of two at once exactly one wins", async () => {
		const old = newKey();
		await rotated(old);
		expect((await rotate(old)).status).toBe(409);
		expect((await call("/api/v1/keys/revoke-previous", { method: "POST", key: old })).status).toBe(409);
		const racer = newKey();
		const ip = freshIP();
		const statuses = (await Promise.all([rotate(racer, {}, ip), rotate(racer, {}, ip)])).map((r) => r.status).sort();
		expect(statuses).toEqual([200, 409]);
	});

	it("revoke-previous ends the tenant's overlaps now, and only those", async () => {
		const first = newKey();
		const second = await rotated(first);
		const third = await rotated(second);
		const r = await call("/api/v1/keys/revoke-previous", { method: "POST", key: third });
		expect(await r.json()).toEqual({ revoked: 2 });
		expect(await validate(E, first)).toBeNull();
		expect(await validate(E, second)).toBeNull();
		expect(await validate(E, third)).not.toBeNull();
		expect([...(await keyStates(E, [await secretHash(first)])).values()]).toMatchObject([{ revoked: true }]);
	});

	it("names its overlap within 1 s to 24 h, and refuses a body Go would not decode", async () => {
		for (const body of [{ overlap_seconds: 0 }, { overlap_seconds: 86_401 }, { overlap_seconds: 1.5 }, { overlap_seconds: "60" }, [1], "x"]) {
			expect((await rotate(newKey(), body)).status, JSON.stringify(body)).toBe(400);
		}
		const old = newKey();
		const r = await rotate(old, { overlap_seconds: 60, keep_shares: true });
		const out = (await r.json()) as { previous_expires_at: string };
		expect(Math.abs(Date.parse(out.previous_expires_at) - Date.now() - 60_000)).toBeLessThan(2000);
		// No body at all is the defaults.
		expect((await call("/api/v1/keys/rotate", { method: "POST", key: newKey() })).status).toBe(200);
	});

	it("revokes the tenant's shares unless asked to keep them", async () => {
		const owner = newKey();
		const tenant = (await validate(E, owner))!.tenant;
		const share = (id: string) =>
			E.RELAY_DB.prepare("INSERT INTO relay_shares(share_id,user_id,peer_name,permissions,created_at) VALUES(?,?,?,?,?)").bind(id, tenant, "alice", "ro", Date.now() * 1e6).run();
		await share("sh_kept");
		const kept = (await (await rotate(owner, { keep_shares: true })).json()) as { api_key: string; shares_revoked: number };
		expect(kept.shares_revoked).toBe(0);
		await share("sh_gone");
		const r = (await (await rotate(kept.api_key, {})).json()) as { shares_revoked: number; grants_revoked: number };
		expect(r).toMatchObject({ shares_revoked: 2, grants_revoked: 0 });
	});

	it("refuses a body past 16 MiB as Go's decodeJSON does, without reading it whole", async () => {
		// register decodes as rotate does but records no key, so it spends
		// none of the relay-wide new-key ceiling later tests rely on.
		const pad = (n: number) => '{"user_id":"u","pad":"' + "x".repeat(n) + '"}';
		const post = (body: string) => call("/api/v1/register", { method: "POST", body });
		// Just under the cap decodes; just over is refused.
		expect((await post(pad((16 << 20) - 64))).status).toBe(200);
		expect((await post(pad(16 << 20))).status).toBe(400);
		// Streamed with no Content-Length, the cap still holds.
		const chunks = new ReadableStream({
			start(c) {
				for (let i = 0; i < 17; i++) c.enqueue(new TextEncoder().encode("x".repeat(1 << 20)));
				c.close();
			},
		});
		const r = await worker.fetch(
			new Request("https://relay.test/api/v1/register", { method: "POST", headers: { "CF-Connecting-IP": freshIP() }, body: chunks, duplex: "half" } as RequestInit),
			E,
		);
		expect(r.status).toBe(400);
	});

	it("answers in Go's shape: map keys sorted, RFC 3339 seconds, a trailing newline", async () => {
		const r = await rotate(newKey());
		const text = await r.text();
		expect(text.endsWith("}\n")).toBe(true);
		const keys = Object.keys(JSON.parse(text));
		expect(keys).toEqual([...keys].sort());
		expect(JSON.parse(text).previous_expires_at).toMatch(/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$/);
	});
});

describe("retired keys", () => {
	it("are refused 401 and logged at most once a minute per key, never with the key", async () => {
		const log = vi.spyOn(console, "log");
		const old = newKey();
		await rotated(old);
		await expire(old);
		for (let i = 0; i < 3; i++) expect((await call("/api/v1/devices", { key: old })).status).toBe(401);
		const lines = log.mock.calls.map((c) => String(c[0])).filter((l) => l.includes("refused"));
		expect(lines).toHaveLength(1);
		expect(lines[0]).toMatch(/^relay: refused an expired key: key key_\S+ of token-[0-9a-f]{64}, on "GET", from 198\.51\.100\.0\/24$/);
		expect(lines[0]).not.toContain(old);
	});

	it("name a revoked key as revoked", async () => {
		const log = vi.spyOn(console, "log");
		const first = newKey();
		const second = await rotated(first);
		await call("/api/v1/keys/revoke-previous", { method: "POST", key: second });
		await call("/api/v1/devices", { key: first });
		expect(log.mock.calls.some((c) => String(c[0]).startsWith("relay: refused a revoked key"))).toBe(true);
	});
});

describe("a held Limiter", () => {
	it("refuses, refunds and cleans up nothing, writing nothing, until the hold lifts", async () => {
		const stub = E.LIMITER.getByName(`client:held-${crypto.randomUUID()}`) as DurableObjectStub<Limiter>;
		const bucket = { everyMs: 60_000, burst: 3 };
		expect(await stub.take("keys", bucket)).toBe(true); // one bucket and its cleanup, before the hold
		const stored = () =>
			runInDurableObject(stub, (_l, state) => ({ kv: [...state.storage.kv.list()], alarms: state.storage.sql.exec("SELECT kind, key, at FROM alarms").toArray() }));
		const before = await stored();
		const hold = (on: boolean) =>
			runInDurableObject(stub, (l: Limiter) => {
				const i = l as unknown as { env: Env };
				i.env = { ...i.env, RELAY_HOLD: on ? "1" : "0" };
			});
		await hold(true);
		expect(await stub.take("keys", bucket)).toBe(false);
		await stub.refund("keys", bucket);
		await runInDurableObject(stub, (_l, state) => state.storage.setAlarm(Date.now())); // its cleanup comes due
		expect(await runDurableObjectAlarm(stub)).toBe(true);
		expect(await stored()).toEqual(before);
		await hold(false);
		expect(await stub.take("keys", bucket)).toBe(true);
	});
});

describe("new-key limit", () => {
	it("is 3 per client, then 429; another client is unaffected", async () => {
		const ip = freshIP();
		let chain = newKey();
		for (let i = 0; i < 3; i++) {
			const r = await rotate(chain, {}, ip);
			expect(r.status).toBe(200);
			chain = ((await r.json()) as { api_key: string }).api_key;
		}
		const refused = await rotate(chain, {}, ip);
		expect(refused.status).toBe(429);
		expect(await refused.json()).toEqual({ detail: "too many new keys from this client; try again in a minute" });
		expect((await rotate(newKey(), {}, freshIP())).status).toBe(200);
	});

	it("forgets a client once its bucket is full again, object and all", async () => {
		const ip = freshIP();
		expect((await rotate(newKey(), {}, ip)).status).toBe(200);
		const own = E.LIMITER.getByName(`client:${ip}`) as DurableObjectStub<Limiter>;
		const stored = () => runInDurableObject(own, (_o: Limiter, s: DurableObjectState) => [...s.storage.kv.list()].length);
		// Its cleanup is armed for when the bucket is full; nothing is due yet.
		expect(await runDurableObjectAlarm(own)).toBe(true);
		expect(await stored()).toBe(1);
		// A minute on: the bucket is full and its cleanup due.
		await runInDurableObject(own, (_o: Limiter, s: DurableObjectState) => {
			const b = s.storage.kv.get<{ tokens: number; at: number; fullAt: number }>("keys")!;
			s.storage.kv.put("keys", { ...b, fullAt: Date.now() - 1 });
			s.storage.sql.exec("UPDATE alarms SET at = ?", Date.now() - 1);
		});
		expect(await runDurableObjectAlarm(own)).toBe(true);
		expect(await stored()).toBe(0);
		expect(await runInDurableObject(own, (_o: Limiter, s: DurableObjectState) => s.storage.getAlarm())).toBeNull();
		// And a client that comes back is limited afresh.
		expect((await rotate(newKey(), {}, ip)).status).toBe(200);
	});
	it("has a relay-wide ceiling, and a client it refuses keeps its own token", async () => {
		// Spend the relay-wide bucket from many clients until it refuses.
		let refusedIP = "";
		for (let i = 0; i < 40 && !refusedIP; i++) {
			const ip = `203.0.113.${i}`;
			if ((await rotate(newKey(), {}, ip)).status === 429) refusedIP = ip;
		}
		expect(refusedIP).not.toBe("");
		const own = E.LIMITER.getByName(`client:${refusedIP}`) as DurableObjectStub<Limiter>;
		const tokens = await runInDurableObject(own, (_o: Limiter, state: DurableObjectState) => state.storage.kv.get<{ tokens: number }>("keys")?.tokens);
		expect(tokens).toBe(3);
	});
});

describe("devices", () => {
	it("a device key may not rotate, and revoking one drops its push tokens in the same transaction", async () => {
		const owner = newKey();
		const tenant = (await validate(E, owner))!.tenant;
		const device = newKey();
		const hash = await secretHash(device);
		await E.RELAY_DB.batch([
			E.RELAY_DB.prepare("INSERT INTO relay_keys(key_hash,tenant_id,key_id,origin,label,created_at) VALUES(?,?,?,?,?,?)").bind(hash, tenant, "key_phone", "device", "phone", Date.now() * 1e6),
			E.RELAY_DB.prepare("INSERT INTO push_bindings(token,user_id,bound_at,key_hash) VALUES(?,?,?,?)").bind("apns-1", tenant, Date.now() * 1e6, hash),
		]);
		expect((await rotate(device)).status).toBe(403);
		const listed = (await (await call("/api/v1/devices", { key: owner })).json()) as { devices: { key_id: string; label: string }[] };
		expect(listed.devices.map((d) => [d.key_id, d.label])).toEqual([["key_phone", "phone"]]);
		const r = await call("/api/v1/devices/key_phone", { method: "DELETE", key: device });
		expect(await r.json()).toEqual({ push_tokens_dropped: 1, revoked: 1 });
		expect(await validate(E, device)).toBeNull();
		expect((await call("/api/v1/devices/key_phone", { method: "DELETE", key: owner })).status).toBe(404);
		expect((await call("/api/v1/devices/%E0%A4%A", { method: "DELETE", key: owner })).status).toBe(404);
	});
});

describe("keyStates", () => {
	it("reads past D1's 100 bound values: recorded keys either side of a chunk boundary, plain ones absent", async () => {
		const hashes = Array.from({ length: 150 }, (_, i) => `chunk-${i}`);
		const tenant = "token-chunks";
		for (const [i, revoked] of [[0, true], [120, false]] as const) {
			await E.RELAY_DB.prepare("INSERT INTO relay_keys(key_hash,tenant_id,key_id,origin,label,created_at,revoked_at) VALUES(?,?,?,?,?,?,?)")
				.bind(hashes[i], tenant, `key_chunk_${i}`, "rotation", "desk", Date.now() * 1e6, revoked ? Date.now() * 1e6 : null)
				.run();
		}
		const states = await keyStates(E, hashes);
		expect([...states.keys()].sort()).toEqual(["chunk-0", "chunk-120"]);
		expect([states.get("chunk-0")?.revoked, states.get("chunk-120")]).toEqual([true, { ends: null, revoked: false }]);
	});

	it("names a registry that cannot answer RegistryUnavailable", async () => {
		const failing = { prepare: () => ({ bind: () => ({ all: async () => Promise.reject(new Error("D1_ERROR: unavailable")) }) }) } as unknown as D1Database;
		await expect(keyStates({ ...E, RELAY_DB: failing }, ["k"])).rejects.toBeInstanceOf(RegistryUnavailable);
		expect((await keyStates(E, [])).size).toBe(0);
	});
});
