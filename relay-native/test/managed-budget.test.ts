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
		];
		for (const patch of refused) expect(validate(patch), JSON.stringify(patch)).toHaveProperty("detail");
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
		expect(v.agents).toEqual([{ agent: "helper", spent_day_usd: 0, estimated_day_usd: 0, spent_month_usd: 0, held_usd: 0, in_flight: 0 }]);

		const bad = await o.stub.managedBudgetSet({ ownerUsdPerDay: -1 });
		expect(bad).toEqual({ status: 400, detail: "budget: ownerUsdPerDay must be a number of at least 0, or null for the default" });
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
		await set(o, { runsInFlight: null });
		expect((await ask(d, "e")).body.state).toBe("open");
		// The refusals were metered as limits, not runs: nothing was spent.
		expect((await view(o)).owner.spent_day_usd).toBe(0);
	});

	it("never ends or re-bills a run in flight when a cap drops under it", async () => {
		const o = await owner();
		const d = await on(o);
		const gate = holding(0.4, 0.3);
		await setRuntime(o, gate.runtime);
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
		await set(o, { agentUsdPerDay: 0.5 });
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
