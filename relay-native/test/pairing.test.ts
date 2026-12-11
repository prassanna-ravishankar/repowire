// Lane B: device pairing, ported from the Go relay's pairing_test, plus the
// native-only paths (a failing Bell, the per-tenant code limit), against the
// Worker and D1 in workerd.
import { runInDurableObject } from "cloudflare:test";
import { env } from "cloudflare:workers";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Env } from "../src/env";
import worker from "../src/index";
import { secretHash, validate } from "../src/keys";
import type { Limiter } from "../src/limiter";

const E = env as unknown as Env;
let ipSeq = 0;
// Claims are limited per client, so each call speaks from its own address
// unless a test names one.
const freshIP = () => `192.0.2.${++ipSeq % 250}`;

function newKey(): string {
	return "rw_test-" + crypto.randomUUID().replaceAll("-", "");
}

type Init = { method?: string; key?: string; ip?: string; body?: unknown; env?: Env };

async function call(path: string, init: Init = {}): Promise<{ status: number; body: Record<string, unknown> }> {
	const headers = new Headers({ "CF-Connecting-IP": init.ip ?? freshIP() });
	if (init.key) headers.set("Authorization", `Bearer ${init.key}`);
	const r = await worker.fetch(
		new Request("https://relay.test" + path, { method: init.method ?? (init.body === undefined ? "GET" : "POST"), headers, body: init.body === undefined ? undefined : JSON.stringify(init.body) }),
		init.env ?? E,
	);
	return { status: r.status, body: (await r.json()) as Record<string, unknown> };
}

// pair runs a pairing up to approval, from one owner key.
async function approved(owner: string, name = "phone"): Promise<{ pairID: string; secret: string }> {
	const p = await call("/api/v1/pair", { key: owner, body: {} });
	expect(p.status).toBe(200);
	const c = await call("/api/v1/pair/claim", { body: { code: p.body.code, device_name: name } });
	expect(c.status).toBe(200);
	const a = await call(`/api/v1/pair/${p.body.pair_id}/approve`, { key: owner, body: { approve: true } });
	expect(a.status, JSON.stringify(a.body)).toBe(200);
	return { pairID: p.body.pair_id as string, secret: c.body.claim_secret as string };
}

// devices gives an owner n live device keys directly, as earlier pairings would.
async function devices(owner: string, n: number): Promise<void> {
	const tenant = (await validate(E, owner))!.tenant;
	const now = Date.now() * 1e6;
	await E.RELAY_DB.batch(
		await Promise.all(
			Array.from({ length: n }, async (_, i) =>
				E.RELAY_DB.prepare("INSERT INTO relay_keys(key_hash,tenant_id,key_id,origin,label,created_at) VALUES(?,?,?,?,?,?)").bind(
					await secretHash(newKey()),
					tenant,
					`key_seed${i}-${crypto.randomUUID()}`,
					"device",
					`seed ${i}`,
					now,
				),
			),
		),
	);
}

// withBell is the Worker's env with a Bell namespace whose objects do what
// the test says.
function withBell(bell: Partial<Record<"ring" | "count" | "wait", () => Promise<unknown>>>): Env {
	const fail = () => Promise.reject(new Error("bell down"));
	const stub = { ring: bell.ring ?? fail, count: bell.count ?? fail, wait: bell.wait ?? fail };
	return { ...E, BELL: { getByName: () => stub } as unknown as Env["BELL"] };
}

afterEach(() => vi.restoreAllMocks());

describe("pairing", () => {
	it("needs the owner's approval, then mints a device key in the owner's tenant", async () => {
		const owner = newKey();
		const { pairID, secret } = await approved(owner, "  my phone  ");
		const got = await call("/api/v1/pair/collect", { body: { claim_secret: secret } });
		expect(got.status).toBe(200);
		expect(got.body.state).toBe("collected");
		const device = await validate(E, got.body.api_key as string);
		expect(device).toMatchObject({ tenant: (await validate(E, owner))!.tenant, device: true, keyId: got.body.key_id });
		const read = await call(`/api/v1/pair/${pairID}`, { key: owner });
		expect(read.body).toMatchObject({ state: "collected", device_name: "my phone" });
		// Spent: a second collect is 410 and mints nothing.
		expect((await call("/api/v1/pair/collect", { body: { claim_secret: secret } })).status).toBe(410);
	});

	it("caps a tenant at 20 live devices, at approval and again at collection", async () => {
		const owner = newKey();
		await devices(owner, 19);
		// The 20th is approved; before it is collected, another device appears.
		const { secret } = await approved(owner);
		await devices(owner, 1);
		const late = await call("/api/v1/pair/collect", { body: { claim_secret: secret } });
		expect(late.status).toBe(409);
		expect(late.body.detail).toMatch(/most paired devices/);
		// At 20, a new pairing cannot even be approved.
		const p = await call("/api/v1/pair", { key: owner, body: {} });
		await call("/api/v1/pair/claim", { body: { code: p.body.code } });
		expect((await call(`/api/v1/pair/${p.body.pair_id}/approve`, { key: owner, body: { approve: true } })).status).toBe(409);
	});

	it("keeps a collected key when its bell fails afterwards", async () => {
		const owner = newKey();
		const { secret } = await approved(owner);
		const err = vi.spyOn(console, "error");
		const got = await call("/api/v1/pair/collect", { body: { claim_secret: secret }, env: withBell({}) });
		expect(got.status).toBe(200);
		expect(await validate(E, got.body.api_key as string)).toMatchObject({ device: true });
		expect(err.mock.calls.some((c) => String(c[0]).includes("bell down"))).toBe(true);
	});

	it("answers a long-poll with the pairing as it is when its bell fails", async () => {
		const owner = newKey();
		const p = await call("/api/v1/pair", { key: owner, body: {} });
		const t0 = Date.now();
		const r = await call(`/api/v1/pair/${p.body.pair_id}?state=open&wait=30`, { key: owner, env: withBell({}) });
		expect(r.status).toBe(200);
		expect(r.body.state).toBe("open");
		expect(Date.now() - t0).toBeLessThan(5000);
	});

	it("waits on an ended pairing without any bell", async () => {
		const owner = newKey();
		const p = await call("/api/v1/pair", { key: owner, body: {} });
		await call("/api/v1/pair", { key: owner, body: {} }); // cancels the first
		const none = withBell({});
		(none.BELL as unknown as { getByName: () => never }).getByName = () => {
			throw new Error("an ended pairing took a bell");
		};
		const t0 = Date.now();
		const r = await call(`/api/v1/pair/${p.body.pair_id}?state=cancelled&wait=1`, { key: owner, env: none });
		expect(r.body.state).toBe("cancelled");
		expect(Date.now() - t0).toBeGreaterThanOrEqual(900);
	});

	it("refuses a device key's pairing, another tenant's, and a code used once", async () => {
		const owner = newKey();
		const { secret } = await approved(owner);
		const phone = (await call("/api/v1/pair/collect", { body: { claim_secret: secret } })).body.api_key as string;
		expect((await call("/api/v1/pair", { key: phone, body: {} })).status).toBe(403);
		const p = await call("/api/v1/pair", { key: owner, body: {} });
		expect((await call(`/api/v1/pair/${p.body.pair_id}`, { key: newKey() })).status).toBe(404);
		expect((await call(`/api/v1/pair/${p.body.pair_id}/approve`, { key: phone, body: { approve: true } })).status).toBe(403);
		await call("/api/v1/pair/claim", { body: { code: p.body.code } });
		expect((await call("/api/v1/pair/claim", { body: { code: p.body.code } })).status).toBe(404);
	});

	it("limits claims per client: 10, then 429", async () => {
		const ip = freshIP();
		const statuses: number[] = [];
		for (let i = 0; i < 11; i++) statuses.push((await call("/api/v1/pair/claim", { ip, body: { code: "00000-00000" } })).status);
		expect(statuses).toEqual([...Array(10).fill(404), 429]);
	});

	it("limits a tenant's new codes: 10, then 429, one more every 6 s; other tenants unaffected (a native divergence from Go)", async () => {
		const owner = newKey();
		const create = (key: string) =>
			worker.fetch(new Request("https://relay.test/api/v1/pair", { method: "POST", headers: { Authorization: `Bearer ${key}`, "CF-Connecting-IP": freshIP() }, body: "{}" }), E);
		for (let i = 0; i < 10; i++) expect((await create(owner)).status).toBe(200);
		const refused = await create(owner);
		expect(refused.status).toBe(429);
		expect(refused.headers.get("Content-Type")).toBe("application/json");
		expect(await refused.text()).toBe('{"detail":"too many pairing codes; wait a minute"}\n');
		// Another tenant has its own bucket.
		expect((await create(newKey())).status).toBe(200);
		// Six seconds on, one more code; then refused again.
		const tenant = (await validate(E, owner))!.tenant;
		const bucket = E.LIMITER.getByName(`tenant:${tenant}`) as DurableObjectStub<Limiter>;
		await runInDurableObject(bucket, (_o: Limiter, s: DurableObjectState) => {
			const b = s.storage.kv.get<{ tokens: number; at: number; fullAt: number }>("codes")!;
			s.storage.kv.put("codes", { ...b, at: b.at - 6_000 });
		});
		expect((await create(owner)).status).toBe(200);
		expect((await create(owner)).status).toBe(429);
	});
});
