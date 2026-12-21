import { runInDurableObject } from "cloudflare:test";
import { expect, it } from "vitest";
import worker from "../src/index";
import type { Env } from "../src/env";
import { secretHash } from "../src/keys";
import { owner } from "./daemon";
import { bindings, managedOf } from "./managed-helpers";

it("only the pilot dashboard owner can view or change spend settings", async () => {
	const o = await owner();
	const pilot = { ...bindings, MANAGED_ENABLED: "owner", MANAGED_OWNER: o.tenant };
	await runInDurableObject(o.stub, (t) => { (t as unknown as { env: Env }).env = pilot; });
	await runInDurableObject(managedOf(o), (m) => { (m as unknown as { env: Env }).env = pilot; });
	const origin = "https://relay.test";
	const call = (key: string, body?: string, headers = {}) => worker.fetch(new Request(origin + "/dashboard/managed-budget", {
		method: body === undefined ? "GET" : "PATCH", body,
		headers: { Cookie: "rw_token=" + key, Origin: origin, "Content-Type": "application/json", ...headers },
	}), pilot);
	const patch = JSON.stringify({ownerUsdPerDay: 0, ownerUsdPerMonth: 3, runUsdMax: 0.008, agents: {scout: 0.29}});
	expect((await call("", undefined, {"X-API-Key": o.key})).status).toBe(404);
	expect((await call((await owner()).key, patch)).status).toBe(404);
	const device = (await owner()).key;
	await bindings.RELAY_DB.prepare("INSERT INTO relay_keys(key_hash,tenant_id,key_id,origin,label,created_at) VALUES(?,?,?,?,?,?)")
		.bind(await secretHash(device), o.tenant, "key_phone", "device", "phone", Date.now() * 1e6).run();
	expect((await call(device)).status).toBe(404);
	expect((await call(device, patch)).status).toBe(404);
	expect((await call(o.key, patch, {Origin: "https://other.test"})).status).toBe(403);
	expect((await call(o.key, patch, {"Content-Type": "text/plain"})).status).toBe(415);
	expect((await call(o.key, "{")).status).toBe(400);
	expect((await call(o.key, " ".repeat(16385))).status).toBe(413);
	expect((await call(o.key, '{"ownerUsdPerDay":-1}')).status).toBe(400);
	const before = await call(o.key);
	expect(before.headers.get("cache-control")).toContain("no-store");
	expect(await before.json()).toMatchObject({budget:{caps:{ownerUsdPerDay:2}}});
	expect((await call(o.key, patch)).status).toBe(200);
	expect(await (await call(o.key)).json()).toMatchObject({
		budget: {
			caps: { ownerUsdPerDay: 0, ownerUsdPerMonth: 3, runUsdMax: 0.008 },
			agents: [{ agent: "scout", usd_per_day: 0.29, own_cap: true }],
		},
	});
});
