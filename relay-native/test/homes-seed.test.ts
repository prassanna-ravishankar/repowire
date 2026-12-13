// Lane E: the Go home carried into a Tenant at cutover (src/homes-seed.ts),
// against a real Tenant object's storage and a local D1 (test/setup.ts
// applies the migrations).
import { runInDurableObject } from "cloudflare:test";
import { env } from "cloudflare:workers";
import { describe, expect, it, vi } from "vitest";
import { type HomeRow, seedHome } from "../src/homes-seed";
import { HomeStore } from "../src/tunnel/machines";

const db = env.RELAY_DB;

// A HomeStore stand-in: what the Tenant keeps, here in memory. has is
// whether a home was ever stored, as the real one's table is.
function store(initial?: HomeRow) {
	let home = initial;
	return { has: () => home !== undefined, get: () => home ?? { machine: "", install: "", seenAt: 0 }, put: vi.fn((h: HomeRow) => (home = h)) };
}

// name wakes a fresh tenant first: the Tenant constructor seeds itself (lane
// A's hook), and would consume a row inserted before the first wake. With no
// row then, nothing is stored, so each test drives seedHome itself.
async function name(): Promise<string> {
	const tenant = "token-seed-" + crypto.randomUUID();
	await runInDurableObject(env.TENANT.getByName(tenant), () => {});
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

	it("is never read once the tenant has a home: one elected natively wins", async () => {
		const tenant = await name();
		await db.prepare(`INSERT INTO relay_homes_seed VALUES (?, 'go-home', '', 1)`).bind(tenant).run();
		const homes = store({ machine: "native-home", install: "i", seenAt: 2 });
		const reads = vi.fn(() => db);
		await seed(tenant, homes, { prepare: (q: string) => (reads(), db.prepare(q)) } as unknown as D1Database);
		expect([homes.put.mock.calls.length, reads.mock.calls.length]).toEqual([0, 0]);
	});

	it("reads only its own row, on each wake until it has a home, so a row imported late is still taken", async () => {
		const [tenant, other] = [await name(), await name()];
		await db.prepare(`INSERT INTO relay_homes_seed VALUES (?, 'theirs', '', 1)`).bind(other).run();
		const homes = store();
		await seed(tenant, homes); // no row of its own: another tenant's is never taken
		expect(homes.put).not.toHaveBeenCalled();
		expect(await db.prepare(`SELECT machine FROM relay_homes_seed WHERE user_id = ?`).bind(other).first()).toEqual({ machine: "theirs" });
		await db.prepare(`INSERT INTO relay_homes_seed VALUES (?, 'late', '', 1)`).bind(tenant).run();
		await seed(tenant, homes);
		expect(homes.get().machine).toBe("late");
		await seed(tenant, homes); // it has a home now: no more reads
		expect(homes.put).toHaveBeenCalledTimes(1);
	});

	it("keeps the home when the row's delete fails; the row is left, never read again", async () => {
		const tenant = await name();
		await db.prepare(`INSERT INTO relay_homes_seed VALUES (?, 'desk', 'i', 7)`).bind(tenant).run();
		// D1 reads, then refuses the delete.
		const noDelete = { prepare: (sql: string) => (sql.startsWith("DELETE") ? { bind: () => ({ run: () => Promise.reject(new Error("D1 down")) }) } : db.prepare(sql)) } as unknown as D1Database;
		const homes = store();
		await expect(seed(tenant, homes, noDelete)).resolves.toBeUndefined();
		expect(homes.get()).toEqual({ machine: "desk", install: "i", seenAt: 7 });
		await seed(tenant, homes);
		expect(homes.put).toHaveBeenCalledTimes(1);
	});

	it("never applies a seed row left behind over a home the tenant already has", async () => {
		const tenant = await name();
		await runInDurableObject(env.TENANT.getByName(tenant), async (_, state) => {
			const homes = new HomeStore(state.storage.sql);
			homes.put({ machine: "moved-here", install: "i", seenAt: 9 });
			// A seed whose delete failed earlier, or a home elected before the import.
			await db.prepare(`INSERT INTO relay_homes_seed VALUES (?, 'stale', '', 1)`).bind(tenant).run();
			await seedHome(state, db, new HomeStore(state.storage.sql)); // the next wake's store
			expect(new HomeStore(state.storage.sql).get()).toEqual({ machine: "moved-here", install: "i", seenAt: 9 });
		});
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
