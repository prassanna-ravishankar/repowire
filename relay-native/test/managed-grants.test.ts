// Accounts mode (src/managed/grant.ts): the hosted machine is on for a
// tenant while the admin's D1 row says approved, under the admin's monthly
// ceiling. The table is the auth lane's migration; each test makes it the
// same way (CREATE TABLE IF NOT EXISTS) so the rows it inserts have a home.
import { runInDurableObject } from "cloudflare:test";
import { describe, expect, it } from "vitest";
import type { Env } from "../src/env";
import { accountGrant } from "../src/managed/grant";
import { LIMITS, admission } from "../src/managed/limits";
import type { BudgetView, Managed } from "../src/managed/object";
import type { Runtime } from "../src/managed/runtime";
import { RELAY_KEY_HASH, RELAY_KEY_RECORDED } from "../src/tunnel/conn";
import { type Daemon, call, dial, owner, type Owner } from "./daemon";
import { alpha, askId, bindings, epochOf, managedOf, request, settledPushes, until } from "./managed-helpers";

const TABLE = "CREATE TABLE IF NOT EXISTS managed_accounts (github_id TEXT PRIMARY KEY, login TEXT, tenant TEXT UNIQUE, status TEXT, monthly_cents INTEGER)";
const db = bindings.RELAY_DB;
const scout = { ...alpha, circle: "managed" };
const any = { ceilingUsdPerMonth: null };

// accounts puts o's Tenant and Managed objects in accounts mode, on the
// given database (the shared test D1 unless a test hands in a broken one).
async function accounts(o: Owner, RELAY_DB: D1Database = db): Promise<void> {
	const env = { ...bindings, MANAGED_ENABLED: "accounts", RELAY_DB };
	await runInDurableObject(o.stub, (t) => { (t as unknown as { env: Env }).env = env; });
	await runInDurableObject(managedOf(o), (m) => { (m as unknown as { env: Env }).env = env; });
}

// row is the admin's row for o: approved under `cents` a month unless said
// otherwise. One row per GitHub id; a second call changes the row.
async function row(o: Owner, status = "approved", cents: number | null = 2000): Promise<void> {
	await db.exec(TABLE);
	await db
		.prepare("INSERT INTO managed_accounts (github_id, login, tenant, status, monthly_cents) VALUES (?, ?, ?, ?, ?) ON CONFLICT(github_id) DO UPDATE SET status = excluded.status, monthly_cents = excluded.monthly_cents")
		.bind("gh-" + o.tenant.slice(6, 22), "someone", o.tenant, status, cents)
		.run();
}

const machines = async (o: Owner) => ((await (await call(o, "/api/v1/machines")).json()) as { machines: { kind: string }[] }).machines.map((m) => m.kind);
const ask = async (d: Daemon, text: string) => request(d, "/remote/ask", { id: askId(), from: scout, to_peer: "scout", text, expected_epoch: await epochOf(d) });
const dialAsManaged = (o: Owner) => o.stub.fetch("https://tenant/op/dial?daemon_id=managed&install=x", { headers: { Upgrade: "websocket", [RELAY_KEY_HASH]: "k", [RELAY_KEY_RECORDED]: "1" } });
const view = async (o: Owner): Promise<BudgetView> => {
	const r = await o.stub.managedBudget();
	expect(r.status, r.detail).toBe(200);
	return r.budget!;
};

// runtime installs r as the machine's runtime; in accounts mode the object
// opens only to a call carrying a grant, so this is the test's own.
const runtime = (o: Owner, r: Runtime) => runInDurableObject(managedOf(o), async (m: Managed) => { (await m.impl(any)).runtime = r; });
// bounded holds `hold` dollars a run and reports `cost`, at once.
const bounded = (hold: number, cost: number): Runtime => ({
	bound: () => ({ holdUsd: hold }),
	async run() { return { status: "done", reason: null, text: "ok", usage: { tokensIn: 10, tokensOut: 5, costUsd: cost, basis: "reported" } }; },
});
// gated is bounded, but each run waits for finish.
function gated(hold: number, cost: number) {
	let finish!: () => void;
	const gate = new Promise<void>((resolve) => (finish = resolve));
	const r: Runtime = { bound: () => ({ holdUsd: hold }), async run() { await gate; return { status: "done", reason: null, text: "late", usage: { tokensIn: 10, tokensOut: 5, costUsd: cost, basis: "reported" } }; } };
	return { runtime: r, finish };
}

describe("accounts mode", () => {
	it("denies everything but an approved row with a whole number of cents, and any failure", async () => {
		const good = { prepare: () => ({ bind: () => ({ first: async () => ({ monthly_cents: 150 }) }) }) } as unknown as D1Database;
		expect(await accountGrant(good, "token-x")).toEqual({ ceilingUsdPerMonth: 1.5 });
		expect(await accountGrant(good, undefined)).toBeNull();
		expect(await accountGrant(undefined, "token-x")).toBeNull();
		for (const cents of [null, undefined, -1, 1.5, "200", Number.NaN]) {
			const d1 = { prepare: () => ({ bind: () => ({ first: async () => ({ monthly_cents: cents }) }) }) } as unknown as D1Database;
			expect(await accountGrant(d1, "token-x"), String(cents)).toBeNull();
		}
		const none = { prepare: () => ({ bind: () => ({ first: async () => null }) }) } as unknown as D1Database;
		expect(await accountGrant(none, "token-x")).toBeNull();
		const broken = { prepare: () => { throw new Error("no such table: managed_accounts"); } } as unknown as D1Database;
		expect(await accountGrant(broken, "token-x")).toBeNull();
	});

	it("weighs the ceiling over the owner's monthly cap, the lower one naming the refusal", () => {
		const fresh = { ownerDay: 0, ownerMonth: 0, agentDay: 0, ownerHeld: 0, agentHeld: 0, ownerInFlight: 0 };
		expect(admission(fresh, 0.005, LIMITS, null)).toBeNull();
		expect(admission(fresh, 0.005, LIMITS, 0.005)).toBeNull();
		expect(admission(fresh, 0.005, LIMITS, 0.004)).toBe("budget_exceeded: the account's monthly ceiling spent or holds $0.00 of $0.00; resets on the 1st (UTC)");
		expect(admission(fresh, 0.005, LIMITS, 0)).toMatch(/^budget_exceeded: the account's monthly ceiling spent or holds \$0\.00 of \$0\.00/);
		expect(admission({ ...fresh, ownerMonth: 19.999 }, 0.005, LIMITS, 100)).toMatch(/^budget_exceeded: owner this month spent or holds \$20\.00 of \$20\.00/);
		expect(admission({ ...fresh, ownerMonth: 0.5 }, 0.005, { ...LIMITS, ownerUsdPerMonth: 1 }, 0.5)).toMatch(/^budget_exceeded: the account's monthly ceiling spent or holds \$0\.50 of \$0\.50/);
	});

	it("gives an approved account the machine, its scout, the reserved name and the ceiling in its budget", async () => {
		const o = await owner();
		await accounts(o);
		await row(o, "approved", 150);
		expect(await machines(o)).toEqual(["managed"]);
		expect((await dialAsManaged(o)).status).toBe(409);
		await runtime(o, bounded(0.002, 0.001));
		const d = await dial(o, "laptop", "install");
		const pushes = settledPushes(d);
		expect((await request(d, "/remote/peers", { from: scout })).body.peers).toMatchObject([{ peer_id: "scout", backend: "managed" }]);
		expect((await request(d, "/remote/peers", { from: alpha })).body.peers).toEqual([]);
		const sent = await ask(d, "hello");
		expect(sent.status).toBe(200);
		await until(() => pushes.length === 1);
		expect(pushes[0].body).toMatchObject({ id: sent.body.id, reply: "ok" });
		const budget = await view(o);
		expect(budget.ceiling_usd_per_month).toBe(1.5);
		expect(budget.caps.ownerUsdPerMonth).toBe(LIMITS.ownerUsdPerMonth);
		expect(budget.agents.map((a) => a.agent)).toEqual(["scout"]);
		expect(budget.owner.spent_month_usd).toBeCloseTo(0.001, 6);
		// The fixture RPCs stay fixture-only.
		expect((await o.stub.managedSet(true)).status).toBe(503);
		expect((await o.stub.managedCreateAgent({ id: "extra" })).status).toBe(503);
		expect((await managedOf(o).createAgent({ id: "extra" })).status).toBe(403);
	});

	it("keeps a tenant without an approved row out on both sides, whatever the row says", async () => {
		const o = await owner();
		await accounts(o);
		const d = await dial(o, "laptop", "install");
		for (const [status, cents] of [["pending", 2000], ["suspended", 2000], ["revoked", 2000], ["approved", null], ["approved", -5]] as const) {
			await row(o, status, cents);
			expect(await machines(o), `${status} ${cents}`).toEqual(["daemon"]);
			expect((await request(d, "/remote/peers", { from: scout })).status, `${status} ${cents}`).toBe(404);
			expect((await o.stub.managedBudget()).status, `${status} ${cents}`).toBe(503);
			expect((await o.stub.managedBudgetSet({ runUsdMax: 1 })).status, `${status} ${cents}`).toBe(503);
			await runInDurableObject(managedOf(o), async (m: Managed) => { await expect(m.agents()).rejects.toThrow("managed unavailable"); });
		}
		// Another tenant's approval is not this one's.
		const other = await owner();
		await accounts(other);
		await row(other, "approved", 500);
		expect(await machines(other)).toEqual(["managed"]);
		expect(await machines(o)).toEqual(["daemon"]);
		expect((await request(d, "/remote/peers", { from: scout })).status).toBe(404);
		// With no grant the name is any daemon's.
		const m = await dial(o, "managed", "mine");
		expect(m.ws.readyState).toBe(WebSocket.OPEN);
		expect((await machines(o)).sort()).toEqual(["daemon", "daemon"]);
	});

	it("denies when the table is missing or the database fails, and the relay goes on", async () => {
		const o = await owner();
		await accounts(o, { prepare: () => { throw new Error("D1_ERROR: no such table: managed_accounts"); } } as unknown as D1Database);
		const d = await dial(o, "laptop", "install");
		expect(await machines(o)).toEqual(["daemon"]);
		expect((await request(d, "/remote/peers", { from: scout })).status).toBe(404);
		expect((await o.stub.managedBudget()).status).toBe(503);
	});

	it("lets a run in flight finish on suspension, admits nothing new, and sees the next change at once", async () => {
		const o = await owner();
		await accounts(o);
		await row(o, "approved", 2000);
		const gate = gated(0.005, 0.004);
		await runtime(o, gate.runtime);
		const d = await dial(o, "laptop", "install");
		const pushes = settledPushes(d);
		const open = await ask(d, "slow");
		expect(open.body).toMatchObject({ state: "open" });
		await row(o, "suspended", 2000);
		expect(await machines(o)).toEqual(["daemon"]);
		expect((await ask(d, "new")).status).toBe(404);
		expect((await o.stub.managedBudget()).status).toBe(503);
		await runInDurableObject(managedOf(o), async (m: Managed) => {
			expect(await m.usage("2000-01-01", any)).toMatchObject({ runs: 0 });
		});
		gate.finish();
		await runInDurableObject(managedOf(o), async (m: Managed) => {
			for (let i = 0; i < 300 && (await m.usage("2000-01-01", any)).runs === 0; i++) await scheduler.wait(10);
			expect(await m.usage("2000-01-01", any)).toMatchObject({ runs: 1, cost_usd: 0.004 });
		});
		expect(pushes).toHaveLength(0);
		// Approved again: the next request is served, with the run's charge standing.
		await row(o, "approved", 2000);
		expect((await machines(o)).sort()).toEqual(["daemon", "managed"]);
		const replay = await request(d, "/remote/asks/" + open.body.id, { from: scout, wait: 1 });
		expect(replay.body).toMatchObject({ state: "settled", reply: "late" });
		expect((await view(o)).owner.spent_month_usd).toBeCloseTo(0.004, 6);
	});

	it("enforces the admin's ceiling over the owner's cap: zero blocks, and a new amount is in force at once", async () => {
		const o = await owner();
		await accounts(o);
		await row(o, "approved", 1);
		await runtime(o, bounded(0.006, 0.006));
		const d = await dial(o, "laptop", "install");
		expect((await ask(d, "first")).body).toMatchObject({ state: "open" });
		await runInDurableObject(managedOf(o), async (m: Managed) => {
			for (let i = 0; i < 300 && (await m.usage("2000-01-01", any)).runs === 0; i++) await scheduler.wait(10);
		});
		expect((await ask(d, "second")).body).toMatchObject({ state: "settled", close_reason: "budget_exceeded: the account's monthly ceiling spent or holds $0.01 of $0.01; resets on the 1st (UTC)" });
		expect((await view(o)).ceiling_usd_per_month).toBe(0.01);
		// Raised: admitted again, against the same month's charges.
		await row(o, "approved", 10000);
		expect((await view(o)).ceiling_usd_per_month).toBe(100);
		expect((await ask(d, "third")).body).toMatchObject({ state: "open" });
		// The owner's own cap, when lower, is the one that binds and is named.
		expect((await o.stub.managedBudgetSet({ ownerUsdPerMonth: 0 })).status).toBe(200);
		expect((await ask(d, "fourth")).body.close_reason).toMatch(/^budget_exceeded: owner this month spent or holds \$0\.01 of \$0\.00/);
		expect((await o.stub.managedBudgetSet({ ownerUsdPerMonth: null })).status).toBe(200);
		// Zero from the admin admits nothing, whatever the owner set.
		await row(o, "approved", 0);
		const budget = await view(o);
		expect(budget.ceiling_usd_per_month).toBe(0);
		expect(budget.caps.ownerUsdPerMonth).toBe(LIMITS.ownerUsdPerMonth);
		expect((await ask(d, "fifth")).body.close_reason).toMatch(/^budget_exceeded: the account's monthly ceiling spent or holds \$0\.01 of \$0\.00/);
	});
});
