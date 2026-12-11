// Lane E: the Go home carried into a Tenant at cutover (src/homes-seed.ts),
// against a real Tenant object's storage and a local D1 (test/setup.ts
// applies the migrations).
import { runInDurableObject } from "cloudflare:test";
import { env } from "cloudflare:workers";
import { describe, expect, it, vi } from "vitest";
import { type HomeRow, seedHome } from "../src/homes-seed";

const db = env.RELAY_DB;

// A HomeStore stand-in: what the Tenant keeps, here in memory.
function store(initial: HomeRow = { machine: "", install: "", seenAt: 0 }) {
	let home = initial;
	return { get: () => home, put: vi.fn((h: HomeRow) => (home = h)) };
}

// name wakes a fresh tenant first: once the Tenant constructor seeds itself
// (lane A's hook), it would consume a row inserted before the first wake. It
// then clears the marker, so each test drives seedHome itself.
async function name(): Promise<string> {
	const tenant = "token-seed-" + crypto.randomUUID();
	await runInDurableObject(env.TENANT.getByName(tenant), (_, state) => state.storage.kv.delete("home_seeded"));
	return tenant;
}

async function seed(tenant: string, homes: ReturnType<typeof store>, d1: D1Database = db): Promise<void> {
	await runInDurableObject(env.TENANT.getByName(tenant), (_, state) => seedHome(state, d1, homes));
}

describe("a Go home seed", () => {
	it("becomes the tenant's home, with Go's seconds, and leaves D1", async () => {
		const tenant = await name();
		await db.prepare(`INSERT INTO relay_homes_seed VALUES (?, 'moved-desk', 'inst-2', 1765400000)`).bind(tenant).run();
		const homes = store();
		await seed(tenant, homes);
		expect(homes.get()).toEqual({ machine: "moved-desk", install: "inst-2", seenAt: 1765400000 });
		expect(await db.prepare(`SELECT 1 FROM relay_homes_seed WHERE user_id = ?`).bind(tenant).first()).toBeNull();
	});

	it("never replaces a home the tenant elected natively, and is still dropped", async () => {
		const tenant = await name();
		await db.prepare(`INSERT INTO relay_homes_seed VALUES (?, 'go-home', '', 1)`).bind(tenant).run();
		const homes = store({ machine: "native-home", install: "i", seenAt: 2 });
		await seed(tenant, homes);
		expect(homes.put).not.toHaveBeenCalled();
		expect(await db.prepare(`SELECT 1 FROM relay_homes_seed WHERE user_id = ?`).bind(tenant).first()).toBeNull();
	});

	it("reads D1 once per tenant, and touches only its own row", async () => {
		const [tenant, other] = [await name(), await name()];
		await db.prepare(`INSERT INTO relay_homes_seed VALUES (?, 'theirs', '', 1)`).bind(other).run();
		await seed(tenant, store());
		await db.prepare(`INSERT INTO relay_homes_seed VALUES (?, 'late', '', 1)`).bind(tenant).run();
		const homes = store();
		await seed(tenant, homes); // the marker is set: no second read
		expect(homes.put).not.toHaveBeenCalled();
		expect(await db.prepare(`SELECT machine FROM relay_homes_seed WHERE user_id = ?`).bind(other).first()).toEqual({ machine: "theirs" });
	});

	it("never throws when D1 fails, and tries again on the next wake", async () => {
		const tenant = await name();
		await db.prepare(`INSERT INTO relay_homes_seed VALUES (?, 'desk', '', 1)`).bind(tenant).run();
		const broken = { prepare: () => ({ bind: () => ({ first: () => Promise.reject(new Error("D1 down")) }) }) } as unknown as D1Database;
		const homes = store();
		await expect(seed(tenant, homes, broken)).resolves.toBeUndefined();
		expect(homes.put).not.toHaveBeenCalled();
		await seed(tenant, homes);
		expect(homes.get().machine).toBe("desk");
	});
});
