// The one-alarm multiplexer (src/alarms.ts), against a real Durable Object's
// storage and alarm in workerd. The Tenant is the host; its own key ends
// share the table, under kind "endKey".
import { runDurableObjectAlarm, runInDurableObject } from "cloudflare:test";
import { env } from "cloudflare:workers";
import { describe, expect, it } from "vitest";
import { Alarms, RETRY_MS } from "../src/alarms";

function host() {
	return env.TENANT.getByName("token-alarms-" + crypto.randomUUID());
}

describe("Alarms", () => {
	it("keeps one alarm at the earliest deadline across kinds", async () => {
		await runInDurableObject(host(), async (_, state) => {
			const a = new Alarms(state);
			const t = Date.now() + 60_000;
			await a.arm("limiter", "ip-1", t + 5_000);
			await a.arm("endKey", "k1", t);
			expect(await state.storage.getAlarm()).toBe(t);
			await a.cancel("endKey", "k1");
			expect(await state.storage.getAlarm()).toBe(t + 5_000);
			await a.cancel("limiter", "ip-1");
			expect(await state.storage.getAlarm()).toBeNull();
		});
	});

	it("only ever moves a deadline earlier", async () => {
		await runInDurableObject(host(), async (_, state) => {
			const a = new Alarms(state);
			const t = Date.now() + 60_000;
			await a.arm("x", "k", t);
			await a.arm("x", "k", t + 1_000);
			await a.arm("x", "k", t - 1_000);
			expect(a.pending()).toEqual([{ kind: "x", key: "k", at: t - 1_000 }]);
		});
	});

	it("runs only what is due, each with its own kind's handler, and re-arms for the rest", async () => {
		await runInDurableObject(host(), async (_, state) => {
			const a = new Alarms(state);
			const later = Date.now() + 60_000;
			await a.arm("one", "a", Date.now() - 1);
			await a.arm("two", "b", Date.now() - 1);
			await a.arm("two", "c", later);
			const ran: string[] = [];
			await a.run({ one: (k) => void ran.push("one:" + k), two: (k) => void ran.push("two:" + k) });
			expect(ran.sort()).toEqual(["one:a", "two:b"]);
			expect(a.pending()).toEqual([{ kind: "two", key: "c", at: later }]);
			expect(await state.storage.getAlarm()).toBe(later);
		});
	});

	it("retries a handler that throws instead of dropping it", async () => {
		await runInDurableObject(host(), async (_, state) => {
			const a = new Alarms(state);
			await a.arm("flaky", "k", Date.now() - 1);
			const before = Date.now();
			await a.run({
				flaky: () => {
					throw new Error("D1 down");
				},
			});
			const [row] = a.pending();
			expect(row.at).toBeGreaterThanOrEqual(before + RETRY_MS);
			expect(await state.storage.getAlarm()).toBe(row.at);
		});
	});

	it("keeps a row its own handler rearms for later, and moves it either way", async () => {
		await runInDurableObject(host(), async (_, state) => {
			const a = new Alarms(state);
			const later = Date.now() + 60_000;
			await a.rearm("again", "k", Date.now() - 1);
			await a.run({ again: () => a.rearm("again", "k", later) });
			expect(a.pending()).toEqual([{ kind: "again", key: "k", at: later }]);
			expect(await state.storage.getAlarm()).toBe(later);
			await a.rearm("again", "k", later + 5_000); // later, unlike arm
			expect(a.pending()).toEqual([{ kind: "again", key: "k", at: later + 5_000 }]);
		});
	});

	it("does not keep a row its handler only arms for later: arm never postpones", async () => {
		await runInDurableObject(host(), async (_, state) => {
			const a = new Alarms(state);
			await a.arm("once", "k", Date.now() - 1);
			await a.run({ once: () => a.arm("once", "k", Date.now() + 60_000) });
			expect(a.pending()).toEqual([]);
			expect(await state.storage.getAlarm()).toBeNull();
		});
	});

	it("drops a kind with no handler, loudly, so it cannot refire forever", async () => {
		await runInDurableObject(host(), async (_, state) => {
			const a = new Alarms(state);
			await a.arm("unknown", "k", Date.now() - 1);
			await a.run({});
			expect(a.pending()).toEqual([]);
			expect(await state.storage.getAlarm()).toBeNull();
		});
	});

	it("forgets everything through deleteAll, alarm included, and works again after", async () => {
		await runInDurableObject(host(), async (_, state) => {
			const a = new Alarms(state);
			await a.arm("idle", "ip-1", Date.now() + 60_000);
			await a.deleteAll();
			expect(await state.storage.getAlarm()).toBeNull();
			expect(state.storage.sql.exec("SELECT count(*) AS n FROM sqlite_master WHERE name = 'alarms'").one().n).toBe(0);
			const t = Date.now() + 5_000;
			await a.arm("idle", "ip-2", t);
			expect(a.pending()).toEqual([{ kind: "idle", key: "ip-2", at: t }]);
			expect(await state.storage.getAlarm()).toBe(t);
		});
	});

	it("stops cleanly when a handler forgets the whole object", async () => {
		await runInDurableObject(host(), async (_, state) => {
			const a = new Alarms(state);
			await a.arm("idle", "a", Date.now() - 2);
			await a.arm("idle", "b", Date.now() - 1);
			let calls = 0;
			await a.run({
				idle: async () => {
					calls++;
					await a.deleteAll();
				},
			});
			expect(calls).toBe(1);
			expect(await state.storage.getAlarm()).toBeNull();
			expect(state.storage.sql.exec("SELECT count(*) AS n FROM sqlite_master WHERE name = 'alarms'").one().n).toBe(0);
		});
	});

	it("drives the Tenant's own alarm: an end armed through the multiplexer fires", async () => {
		const stub = host();
		await stub.endKey("k1", Date.now() - 1);
		expect(await runDurableObjectAlarm(stub)).toBe(true);
		await runInDurableObject(stub, (_, state) => {
			expect(new Alarms(state).pending()).toEqual([]);
		});
	});
});
