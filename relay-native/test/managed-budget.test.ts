// The owner's spend caps (src/managed/budget.ts): defaults, validation, a
// zero that admits nothing new, isolation between tenants, edits that never
// end or re-bill a run in flight, usage that survives edits and restarts,
// and a burst weighed against the caps in force.
import { runInDurableObject } from "cloudflare:test";
import { describe, expect, it } from "vitest";
import type { Env } from "../src/env";
import { CAP_BOUNDS, DEFAULT_CAPS, validate } from "../src/managed/budget";
import type { BudgetView } from "../src/managed/object";
import type { Runtime } from "../src/managed/runtime";
import { dial, owner, type Owner } from "./daemon";
import { alpha, askId, bindings, epochOf, managedOf, on, priced, request, restart, setRuntime } from "./managed-helpers";

const view = async (o: Owner): Promise<BudgetView> => {
	const r = await o.stub.managedBudget();
	expect(r.status).toBe(200);
	return r.budget!;
};
const set = async (o: Owner, patch: unknown): Promise<BudgetView> => {
	const r = await o.stub.managedBudgetSet(patch);
	expect(r.status, r.detail).toBe(200);
	return r.budget!;
};
const ask = async (d: Parameters<typeof request>[0], text: string, to = "helper") => request(d, "/remote/ask", { id: askId(), from: alpha, to_peer: to, text, expected_epoch: await epochOf(d) });
const read = (d: Parameters<typeof request>[0], id: unknown) => request(d, "/remote/asks/" + id, { from: alpha, wait: 5 });

// holding is a runtime whose every run holds `hold` dollars and, once let
// through the gate, reports `cost`.
function holding(hold: number, cost: number) {
	let finish!: () => void;
	const gate = new Promise<void>((resolve) => (finish = resolve));
	const runtime: Runtime = {
		bound: () => ({ holdUsd: hold }),
		async run() {
			await gate;
			return { status: "done", reason: null, text: "ok", usage: { tokensIn: 10, tokensOut: 5, costUsd: cost, basis: "reported" } };
		},
	};
	return { runtime, finish };
}

describe("budget patch validation", () => {
	it("accepts cent amounts, whole runs and null for the default, and refuses the rest unclamped", () => {
		expect(validate({ ownerUsdPerDay: 0, agentUsdPerDay: 0.05, ownerUsdPerMonth: CAP_BOUNDS.maxUsd, runsInFlight: null })).toEqual({ caps: { ownerUsdPerDay: 0, agentUsdPerDay: 0.05, ownerUsdPerMonth: CAP_BOUNDS.maxUsd, runsInFlight: null } });
		expect(validate({ runsInFlight: 0 })).toEqual({ caps: { runsInFlight: 0 } });
		// Cents that floating point cannot scale exactly (0.29 * 100 is 28.999…).
		for (const cents of [0.29, 0.57, 1.15, 4.35, 8.2]) expect(validate({ ownerUsdPerDay: cents }), String(cents)).toEqual({ caps: { ownerUsdPerDay: cents } });
		// A run's cap goes below a cent, to the hundredth of one.
		expect(validate({ runUsdMax: 0.008 })).toEqual({ caps: { runUsdMax: 0.008 } });
		expect(validate({ runUsdMax: 0.0083 })).toEqual({ caps: { runUsdMax: 0.0083 } });
		expect(validate({ runUsdMax: 0 })).toEqual({ caps: { runUsdMax: 0 } });
		expect(validate({ agents: { helper: 0.5, scout: null } }, (id) => id === "helper" || id === "scout")).toEqual({ caps: { agents: { helper: 0.5, scout: null } } });
		const refused = [
			{},
			[],
			null,
			"2",
			{ ownerUsdPerDay: "2" },
			{ ownerUsdPerDay: -0.01 },
			{ ownerUsdPerDay: Number.NaN },
			{ ownerUsdPerDay: Number.POSITIVE_INFINITY },
			{ ownerUsdPerDay: 0.001 },
			{ ownerUsdPerDay: CAP_BOUNDS.maxUsd + 0.01 },
			{ runsInFlight: 1.5 },
			{ runsInFlight: CAP_BOUNDS.maxRunsInFlight + 1 },
			{ stepsPerRun: 1 },
			{ ownerUsdPerDay: 1, ownerUsdPerDa: 1 },
			{ runUsdMax: 0.00831 },
			{ runUsdMax: 1e-12 },
			{ runUsdMax: CAP_BOUNDS.maxRunUsd + 0.01 },
			{ runUsdMax: -0.01 },
			{ agents: {} },
			{ agents: [] },
			{ agents: { helper: 0.001 } },
			{ agents: { helper: "1" } },
			{ agents: { "Not An Id": 1 } },
		];
		for (const patch of refused) expect(validate(patch), JSON.stringify(patch)).toHaveProperty("detail");
		expect(validate({ agents: { stranger: 1 } }, (id) => id === "helper")).toEqual({ detail: "budget: unknown agent stranger" });
	});
});

describe("managed budget", () => {
	it("starts at the defaults, answers 503 while managed is off, and reads exactly what was set", async () => {
		const o = await owner();
		expect((await o.stub.managedBudget()).status).toBe(503);
		expect((await o.stub.managedBudgetSet({ ownerUsdPerDay: 1 })).status).toBe(503);
		await on(o);
		const v = await view(o);
		expect(v.caps).toEqual(DEFAULT_CAPS);
		expect(v.defaults).toEqual(DEFAULT_CAPS);
		expect(v.updated_at).toBeNull();
		expect(v.owner).toEqual({ spent_day_usd: 0, estimated_day_usd: 0, spent_month_usd: 0, held_usd: 0, in_flight: 0 });
		expect(v.agents).toEqual([{ agent: "helper", usd_per_day: DEFAULT_CAPS.agentUsdPerDay, own_cap: false, spent_day_usd: 0, estimated_day_usd: 0, spent_month_usd: 0, held_usd: 0, in_flight: 0 }]);

		const bad = await o.stub.managedBudgetSet({ ownerUsdPerDay: -1 });
		expect(bad).toEqual({ status: 400, detail: "budget: ownerUsdPerDay must be dollars to the cent, at most $10000.00, or null for the default" });
		expect((await view(o)).caps).toEqual(DEFAULT_CAPS);

		const edited = await set(o, { ownerUsdPerDay: 0.5, runsInFlight: 2 });
		expect(edited.caps).toEqual({ ...DEFAULT_CAPS, ownerUsdPerDay: 0.5, runsInFlight: 2 });
		expect(edited.updated_at).not.toBeNull();
		// A later patch keeps the caps it leaves out; null returns one to the default.
		expect((await set(o, { agentUsdPerDay: 0.25 })).caps).toEqual({ ...DEFAULT_CAPS, ownerUsdPerDay: 0.5, runsInFlight: 2, agentUsdPerDay: 0.25 });
		expect((await set(o, { ownerUsdPerDay: null })).caps).toEqual({ ...DEFAULT_CAPS, runsInFlight: 2, agentUsdPerDay: 0.25 });
	});

	it("keeps one owner's caps from another's", async () => {
		const a = await owner();
		const b = await owner();
		await on(a);
		await on(b);
		await set(a, { ownerUsdPerDay: 0, agentUsdPerDay: 0 });
		expect((await view(b)).caps).toEqual(DEFAULT_CAPS);
		const db = await dial(b, "alpha", "ia");
		expect((await ask(db, "hi")).body.state).toBe("open");
	});

	it("admits nothing new at zero, by each cap, and admits again once raised", async () => {
		const o = await owner();
		const d = await on(o);
		await set(o, { ownerUsdPerDay: 0 });
		expect((await ask(d, "a")).body).toMatchObject({ state: "settled", close_reason: "budget_exceeded: owner spent or holds $0.00 of $0.00; resets 00:00 UTC" });
		await set(o, { ownerUsdPerDay: null, ownerUsdPerMonth: 0 });
		expect((await ask(d, "b")).body.close_reason).toMatch(/^budget_exceeded: owner this month spent or holds \$0\.00 of \$0\.00/);
		await set(o, { ownerUsdPerMonth: null, agentUsdPerDay: 0 });
		expect((await ask(d, "c")).body.close_reason).toMatch(/^budget_exceeded: agent spent or holds \$0\.00 of \$0\.00/);
		await set(o, { agentUsdPerDay: null, runsInFlight: 0 });
		expect((await ask(d, "d")).body.close_reason).toBe("busy: 0 runs in flight, the most allowed");
		await set(o, { runsInFlight: null, runUsdMax: 0 });
		expect((await ask(d, "d2")).body.close_reason).toBe("run_cap: this run could cost $0.0000; the most allowed a run is $0.0000");
		await set(o, { runUsdMax: null });
		expect((await ask(d, "e")).body.state).toBe("open");
		// The refusals were metered as limits, not runs: nothing was spent.
		expect((await view(o)).owner.spent_day_usd).toBe(0);
	});

	it("never ends or re-bills a run in flight when a cap drops under it", async () => {
		const o = await owner();
		const d = await on(o);
		const gate = holding(0.4, 0.3);
		await setRuntime(o, gate.runtime);
		await set(o, { runUsdMax: 1 });
		const open = await ask(d, "slow");
		expect(open.body.state).toBe("open");
		let v = await view(o);
		expect(v.owner).toMatchObject({ held_usd: 0.4, in_flight: 1, spent_day_usd: 0 });
		expect(v.agents[0]).toMatchObject({ agent: "helper", held_usd: 0.4, in_flight: 1 });

		await set(o, { ownerUsdPerDay: 0.1, runsInFlight: 0 });
		// Still running, still held; a new request is refused against the new caps.
		v = await view(o);
		expect(v.owner).toMatchObject({ held_usd: 0.4, in_flight: 1 });
		expect((await ask(d, "next")).body.close_reason).toBe("busy: 1 runs in flight, the most allowed");

		gate.finish();
		expect((await read(d, open.body.id)).body).toMatchObject({ state: "settled", close_reason: "ack_with_msg" });
		v = await view(o);
		// Charged what it used, not its hold, and not refused after the fact.
		expect(v.owner).toEqual({ spent_day_usd: 0.3, estimated_day_usd: 0, spent_month_usd: 0.3, held_usd: 0, in_flight: 0 });
	});

	it("keeps the usage and the caps across edits and a cold start", async () => {
		const o = await owner();
		const d = await on(o);
		await setRuntime(o, priced(0.3));
		const first = await ask(d, "one");
		await read(d, first.body.id);
		expect((await view(o)).owner.spent_day_usd).toBeCloseTo(0.3, 10);

		await set(o, { ownerUsdPerDay: 0.5 });
		expect((await view(o)).owner.spent_day_usd).toBeCloseTo(0.3, 10);
		await restart(o);
		const v = await view(o);
		expect(v.caps).toEqual({ ...DEFAULT_CAPS, ownerUsdPerDay: 0.5 });
		expect(v.owner.spent_day_usd).toBeCloseTo(0.3, 10);
		// The cap counts what was spent before it was set: 0.3 + 0.3 > 0.5.
		await setRuntime(o, priced(0.3));
		const second = await ask(d, "two");
		await read(d, second.body.id);
		expect((await view(o)).owner.spent_day_usd).toBeCloseTo(0.6, 10);
		expect((await ask(d, "three")).body.close_reason).toMatch(/^budget_exceeded: owner spent or holds \$0\.60 of \$0\.50/);
	});

	it("weighs a burst against the caps in force, holds included", async () => {
		const o = await owner();
		const d = await on(o);
		const gate = holding(0.2, 0.1);
		await setRuntime(o, gate.runtime);
		// 0.5 admits two holds of 0.2 (0.4) and refuses the third (0.6).
		await set(o, { agentUsdPerDay: 0.5, runUsdMax: 1 });
		const answers = await Promise.all([1, 2, 3, 4].map((i) => ask(d, `burst ${i}`)));
		const states = answers.map((a) => a.body.state);
		expect(states.filter((s) => s === "open")).toHaveLength(2);
		const refusals = answers.filter((a) => a.body.state === "settled").map((a) => a.body.close_reason);
		expect(refusals).toEqual(["budget_exceeded: agent spent or holds $0.40 of $0.50; resets 00:00 UTC", "budget_exceeded: agent spent or holds $0.40 of $0.50; resets 00:00 UTC"]);
		expect((await view(o)).agents[0]).toMatchObject({ held_usd: 0.4, in_flight: 2 });
		gate.finish();
		for (const a of answers.filter((a) => a.body.state === "open")) expect((await read(d, a.body.id)).body.state).toBe("settled");
		expect((await view(o)).agents[0]).toMatchObject({ spent_day_usd: 0.2, held_usd: 0, in_flight: 0 });
	});

	it("refuses a run whose hold passes the per-run cap before the provider is called, below a cent included", async () => {
		const o = await owner();
		const d = await on(o);
		let calls = 0;
		const runtime: Runtime = {
			bound: () => ({ holdUsd: 0.0083 }),
			async run() {
				calls++;
				return { status: "done", reason: null, text: "ok", usage: { tokensIn: 1, tokensOut: 1, costUsd: 0.001, basis: "reported" } };
			},
		};
		await setRuntime(o, runtime);
		// The default $0.01 admits a hold of $0.0083.
		expect((await view(o)).caps.runUsdMax).toBe(0.01);
		const first = await ask(d, "a");
		expect(first.body.state).toBe("open");
		await read(d, first.body.id);
		expect(calls).toBe(1);
		await set(o, { runUsdMax: 0.008 });
		expect((await ask(d, "b")).body).toMatchObject({ state: "settled", close_reason: "run_cap: this run could cost $0.0083; the most allowed a run is $0.0080" });
		expect(calls).toBe(1);
		// A refusal is a limit event, not spend; the cap applies to the next run only.
		expect((await view(o)).owner.spent_day_usd).toBeCloseTo(0.001, 10);
		await set(o, { runUsdMax: 0.0083 });
		const third = await ask(d, "c");
		expect(third.body.state).toBe("open");
		await read(d, third.body.id);
		expect(calls).toBe(2);
	});

	it("uses only stored daily overrides even when an agent ID names an Object property", async () => {
		const o = await owner();
		const d = await on(o, [{ id: "constructor" }]);
		const v = await set(o, { agentUsdPerDay: 0 });
		expect(v.agents[0]).toMatchObject({ own_cap: false, usd_per_day: 0 });
		expect((await ask(d, "paused", "constructor")).body.close_reason).toMatch(/^budget_exceeded/);
	});

	it("gives two agents separate daily caps that act on each alone", async () => {
		const o = await owner();
		const d = await on(o, [{ id: "helper" }, { id: "scout" }]);
		await setRuntime(o, priced(0.3));
		const v = await set(o, { agents: { scout: 0.25 } });
		expect(v.caps.agents).toEqual({ scout: 0.25 });
		expect(v.agents.map((a) => [a.agent, a.usd_per_day, a.own_cap])).toEqual([["helper", DEFAULT_CAPS.agentUsdPerDay, false], ["scout", 0.25, true]]);
		expect((await o.stub.managedBudgetSet({ agents: { nobody: 1 } })).detail).toBe("budget: unknown agent nobody");

		// Each spends 0.3: under helper's $1, over scout's $0.25. Each spend is its agent's alone.
		const h = await ask(d, "h", "helper");
		await read(d, h.body.id);
		const after = await view(o);
		expect(after.agents.map((a) => [a.agent, a.spent_day_usd])).toEqual([["helper", 0.3], ["scout", 0]]);
		const sc = await ask(d, "s", "scout");
		expect(sc.body.state).toBe("open");
		await read(d, sc.body.id);
		expect((await view(o)).agents.map((a) => [a.agent, a.spent_day_usd])).toEqual([["helper", 0.3], ["scout", 0.3]]);
		// scout's own cap bites (0.3 >= 0.25); helper's does not.
		expect((await ask(d, "s2", "scout")).body.close_reason).toBe("budget_exceeded: agent spent or holds $0.30 of $0.25; resets 00:00 UTC");
		expect((await ask(d, "h2", "helper")).body.state).toBe("open");
		// Lowering the shared cap changes helper, not scout; null returns scout to the shared cap.
		await set(o, { agentUsdPerDay: 0.1 });
		expect((await ask(d, "h3", "helper")).body.close_reason).toMatch(/^budget_exceeded: agent spent or holds \$0\.60 of \$0\.10/);
		await set(o, { agents: { scout: null }, agentUsdPerDay: 5 });
		const reset = await view(o);
		expect(reset.caps.agents).toEqual({});
		expect(reset.agents.map((a) => [a.agent, a.usd_per_day, a.own_cap])).toEqual([["helper", 5, false], ["scout", 5, false]]);
		expect((await ask(d, "s3", "scout")).body.state).toBe("open");
	});

	it("serves the pilot owner in owner mode and no one else", async () => {
		const o = await owner();
		const pilot = { ...bindings, MANAGED_ENABLED: "owner", MANAGED_OWNER: o.tenant };
		await runInDurableObject(o.stub, (t) => { (t as unknown as { env: Env }).env = pilot; });
		await runInDurableObject(managedOf(o), (m) => { (m as unknown as { env: Env }).env = pilot; });
		const v = await set(o, { ownerUsdPerDay: 0.75 });
		expect(v.caps.ownerUsdPerDay).toBe(0.75);
		expect(v.agents.map((a) => a.agent)).toEqual(["scout"]);
		const other = await owner();
		await runInDurableObject(other.stub, (t) => { (t as unknown as { env: Env }).env = pilot; });
		expect((await other.stub.managedBudget()).status).toBe(503);
	});
});
