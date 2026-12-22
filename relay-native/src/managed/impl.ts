// The managed machine's behaviour (rfcs/managed-in-the-mesh.md, the target
// side), behind the Managed Durable Object (object.ts), which loads this
// module on its first wake (build-managed.mjs) so the Worker's startup, paid
// by every daemon dial, never compiles it. It plays the part a daemon plays
// for its peers: it holds the agents, answers the /remote API for them with
// the daemon's receipt and fence semantics, admits each run against the
// tenant's budgets, and reports a settled ask back to the machine that sent
// it. Only the tenant's own Tenant object reaches it, by the same name, so
// tenant isolation is the object's identity.
//
// Nothing here runs on a timer: a run starts on the request that admitted
// it, a read waits on the run's end, and a settlement is pushed when it
// happens; a lost push is read back by the source.
//
// Built as its own module, this file gets its own copy of what it imports;
// it imports nothing whose identity matters (no key registry, no classes
// the Worker compares against).
import type { Env } from "../env";
import { goMarshal } from "../wire";
import { BUDGET_SCHEMA, Budget, type Caps, DEFAULT_CAPS, validate } from "./budget";
import { LEDGER_SCHEMA, Ledger, type Standing, type Totals } from "./ledger";
import { LIMITS, utcDay } from "./limits";
import { HUMAN_CIRCLE, type Kind, MANAGED, type Principal, framed, idTime, kindOf, principal, remoteResult, sharedCircle } from "./protocol";
import { type AiBinding, workersAI } from "./provider";
import { providerRuntime } from "./provider_runtime";
import { RATE_SCHEMA, Rate, type Taken } from "./rate";
import { type Inbound, RECORDS_SCHEMA, Records } from "./records";
import { Retention } from "./retention";
import { type RunResult, type Runtime, noProviderRuntime } from "./runtime";

// The daemon's windows (hub/remote.go): how old an id may be at create, how
// far ahead, and the longest one read may wait.
const CREATE_HORIZON_S = 6 * 24 * 3600;
const FUTURE_SKEW_S = 5 * 60;
const WAIT_CAP_MS = 20_000;
// A read's wait ends this much before the relay's deadline, so its answer
// is on its way back before the deadline passes.
const WAIT_MARGIN_MS = 500;
// service.MessageTextLimit: the daemon refuses longer text before it is stored.
const TEXT_LIMIT = 64_000;
const DEFAULT_CIRCLE = MANAGED;

export interface AgentSpec {
	id: string;
	display_name?: string;
	circle?: string;
	description?: string;
}

// BudgetView: the caps and what stands against them, for the dashboard.
export interface BudgetView {
	caps: Caps;
	defaults: Caps;
	// The admin's monthly ceiling over the owner's caps (grant.ts, accounts
	// mode), in dollars; the lower of it and caps.ownerUsdPerMonth is the
	// month's cap at admission. null: the mode has none.
	ceiling_usd_per_month: number | null;
	updated_at: number | null;
	day: string;
	resets: { day: string; month: string };
	owner: Standing;
	// Each agent with the daily cap in force for it and whether it is the
	// agent's own (caps.agents) or the shared agentUsdPerDay.
	agents: (Standing & { agent: string; usd_per_day: number; own_cap: boolean })[];
}

export interface Agent {
	id: string;
	display_name: string;
	circle: string;
	description: string;
	created_at: number;
	retired_at: number | null;
}

// Answer is what a /remote request gets back: a status and a JSON body, as
// the Tenant passes it to the source machine unchanged.
export type Answer = { status: number; body: Uint8Array };

// Settled is what the source machine is told at POST /remote/settled
// (hub/remote.go remoteSettledRequest).
export interface Settled {
	id: string;
	close_reason: string;
	reply?: string;
	store_epoch: string;
}

const AGENTS_SCHEMA = `
CREATE TABLE IF NOT EXISTS agents (
  id TEXT PRIMARY KEY, display_name TEXT NOT NULL, circle TEXT NOT NULL, description TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL, retired_at INTEGER);
`;

const ID_RULE = /^[a-z0-9][a-z0-9_-]{0,63}$/;

export class ManagedImpl {
	// The runtime every agent runs on, from the Worker's configuration
	// (runtimeFor). A field, so a test can install its own.
	runtime: Runtime;
	private records: Records;
	private ledger: Ledger;
	private budget: Budget;
	private rate: Rate;
	private retention: Retention;
	// Reads waiting on an ask's end, by id. Memory only: a read in flight
	// keeps the object awake, and a run's end wakes it.
	private waiters = new Map<string, Set<() => void>>();

	// Settlements owed to source machines from recovery, pushed on the first
	// request after a cold start (a request-driven trigger, no timer).
	private owed: (Settled & { from_machine: string })[] = [];

	constructor(
		private ctx: DurableObjectState,
		private env: Env,
	) {
		// The object exists only once its Tenant turned managed on, so its
		// tables are made on its first wake.
		ctx.storage.sql.exec(AGENTS_SCHEMA + RECORDS_SCHEMA + LEDGER_SCHEMA + RATE_SCHEMA + BUDGET_SCHEMA);
		this.records = new Records(ctx.storage.sql, ctx.storage);
		this.budget = new Budget(ctx.storage.sql);
		this.ledger = new Ledger(ctx.storage.sql, (agent) => this.budget.limits(agent));
		this.rate = new Rate(ctx.storage.sql);
		this.retention = new Retention(ctx.storage.sql, ctx.storage.kv);
		this.runtime = runtimeFor(env);
		this.recover();
	}

	// recover gives every run and record an earlier instance left open an
	// explicit end, once, on a cold start. A run's runtime promise died with
	// that instance, so it ends unanswered with reason interrupted and its
	// ask settles the same; nothing is charged, and a retry of the ask reads
	// that result instead of running again. A record still dispatching was
	// never admitted, so it settles not_delivered. The slots those runs held
	// are free again.
	private recover(): void {
		const now = Date.now();
		this.owed = this.ctx.storage.transactionSync(() => {
			const owed: (Settled & { from_machine: string })[] = [];
			for (const run of this.ledger.interrupt(now)) {
				const record = this.records.get(run.op);
				if (!record || record.kind !== "ask" || record.to_agent !== run.agent) continue;
				if (this.records.settle(record.id, "interrupted", null, now)) owed.push(this.settledOf(record.id, "interrupted", null));
			}
			for (const record of this.records.stuck()) this.records.settle(record.id, "not_delivered", null, now);
			return owed;
		});
	}

	private settledOf(id: string, reason: string, reply: string | null): Settled & { from_machine: string } {
		return { id, close_reason: reason, ...(reply !== null ? { reply } : {}), store_epoch: this.records.storeEpoch(), from_machine: this.records.get(id)?.from_machine ?? "" };
	}

	// housekeeping is what a request carries for the object: the settlements
	// recovery owes, and a retention sweep when one is due (hourly at most,
	// bounded, on this request's path; recovery ran before it on the cold
	// start, so nothing it would keep is still open by mistake).
	private housekeeping(): void {
		this.pushOwed();
		const now = Date.now();
		if (this.retention.due(now)) {
			const swept = this.retention.sweep(now);
			if (Object.keys(swept).length) console.log(`managed: retention swept ${JSON.stringify(swept)}`);
		}
	}

	// pushOwed sends the settlements recovery owes, once each, off the
	// caller's path. A lost push is read back by the source, as any is.
	private pushOwed(): void {
		const owed = this.owed;
		this.owed = [];
		for (const settled of owed) this.ctx.waitUntil(this.pushSettled(settled));
	}

	private async pushSettled(settled: Settled & { from_machine: string }): Promise<void> {
		const { from_machine, ...body } = settled;
		try {
			const status = await this.env.TENANT.getByName(this.owner).managedSettled(from_machine, body);
			if (status !== 200) console.warn(`managed: settlement push of ${body.id} to ${from_machine} answered ${status}; the source reads it back`);
		} catch (error) {
			console.warn(`managed: settlement push of ${body.id} to ${from_machine} failed; the source reads it back: ${error}`);
		}
	}

	// owner is the tenant: the name the Tenant addressed this object by. An
	// object reached any other way has none and fails loudly.
	private get owner(): string {
		if (!this.ctx.id.name) throw new Error("Managed addressed without a name");
		return this.ctx.id.name;
	}

	// createAgent adds an agent to the tenant's roster, or answers the one
	// with that id. Fixture-only this round: the Tenant's test RPC is its
	// only caller. A retired id is never reused (410).
	async createAgent(spec: AgentSpec): Promise<{ status: number; agent?: Agent; detail?: string }> {
		if (!ID_RULE.test(spec.id)) return { status: 400, detail: "id must be 1-64 of a-z, 0-9, _ or -" };
		const circle = spec.circle ?? DEFAULT_CIRCLE;
		if (!sharedCircle(circle)) return { status: 422, detail: `${circle} is not a shared circle` };
		const known = this.agent(spec.id);
		if (known?.retired_at) return { status: 410, detail: "a retired agent's id is not created again" };
		if (known) return { status: 200, agent: known };
		this.ctx.storage.sql.exec(
			"INSERT INTO agents (id, display_name, circle, description, created_at) VALUES (?, ?, ?, ?, ?)",
			spec.id,
			spec.display_name || spec.id,
			circle,
			spec.description ?? "",
			Date.now(),
		);
		return { status: 201, agent: this.agent(spec.id)! };
	}

	async agents(): Promise<Agent[]> {
		return this.agentRows();
	}

	private agentRows(): Agent[] {
		return this.ctx.storage.sql.exec("SELECT * FROM agents ORDER BY id").toArray() as unknown as Agent[];
	}

	// usage is what the tenant's agents spent since a UTC day, for tests and
	// a later usage view.
	async usage(sinceDay: string): Promise<Totals> {
		return this.ledger.totals(sinceDay);
	}

	// budgetView is the caps in force, the defaults they came from, and what
	// stands against them now: the owner's and each agent's charges and the
	// holds of their runs in flight. The dashboard's read. ceiling is the
	// admin's monthly ceiling (grant.ts), shown apart from the owner's caps;
	// null when the mode has none.
	budgetView(ceiling: number | null = null): BudgetView {
		const now = Date.now();
		const caps = this.budget.caps();
		return {
			caps,
			defaults: { ...DEFAULT_CAPS },
			ceiling_usd_per_month: ceiling,
			updated_at: this.budget.updatedAt(),
			day: utcDay(now),
			resets: { day: "00:00 UTC", month: "on the 1st (UTC)" },
			owner: this.ledger.standing(now),
			agents: this.agentRows().map(({ id }) => {
				const own = Object.hasOwn(caps.agents, id);
				return { agent: id, usd_per_day: own ? caps.agents[id] : caps.agentUsdPerDay, own_cap: own, ...this.ledger.standing(now, id) };
			}),
		};
	}

	// budgetSet applies the owner's patch (budget.ts validate) and answers
	// the view afterwards; 400 with the reason when the patch is not one. The
	// edit is one synchronous step against admissions: a request admitted
	// before it was weighed against the old caps and keeps running.
	budgetSet(patch: unknown, ceiling: number | null = null): { status: number; budget?: BudgetView; detail?: string } {
		const checked = validate(patch, (id) => this.agent(id) !== null);
		if ("detail" in checked) return { status: 400, detail: checked.detail };
		this.ctx.storage.transactionSync(() => this.budget.set(checked.caps, Date.now()));
		return { status: 200, budget: this.budgetView(ceiling) };
	}

	private agent(id: string): Agent | null {
		return (this.ctx.storage.sql.exec("SELECT * FROM agents WHERE id = ?", id).toArray()[0] as unknown as Agent | undefined) ?? null;
	}

	// reachable is whether from may reach the agent (hub/remote.go
	// remoteTarget): the human reaches any live agent, a peer its own circle.
	private reachable(from: Principal, agent: Agent | null): agent is Agent {
		return !!agent && !agent.retired_at && (from.circle === HUMAN_CIRCLE || agent.circle === from.circle);
	}

	// remote answers one /remote request from machine fromMachine, which the
	// Tenant names from the sending connection and never from the body.
	// deadline is the relay's absolute deadline (epoch ms): work that would
	// start after it is not started, and a wait never outlasts it. ceiling is
	// the admin's monthly ceiling the Tenant read with this request
	// (grant.ts), weighed at admission; null when the mode has none.
	async remote(fromMachine: string, method: string, path: string, body: Uint8Array, deadline: number, ceiling: number | null = null): Promise<Answer> {
		if (method !== "POST") return refuse(405, "Method not allowed");
		let input: Record<string, unknown>;
		try {
			input = body.length ? (JSON.parse(new TextDecoder().decode(body)) as Record<string, unknown>) : {};
			if (!input || typeof input !== "object") throw new Error("not an object");
		} catch {
			return refuse(400, "invalid JSON body");
		}
		const late = () => Date.now() >= deadline;
		if (late()) return refuse(504, "the request deadline passed before it was handled; nothing was done");
		this.housekeeping();
		const nowS = Math.floor(Date.now() / 1000);
		const epoch = this.records.storeEpoch();

		if (path === "/remote/peers") {
			const from = principal(input.from);
			if (!from) return refuse(403, "from must name the sending peer in a shared circle");
			const name = typeof input.name === "string" ? input.name : "";
			const peers = (await this.agents())
				.filter((a) => this.reachable(from, a) && (!name || a.display_name === name || a.id === name))
				.map((a) => ({
					peer_id: a.id,
					display_name: a.display_name,
					circle: a.circle,
					status: this.ledger.working(a.id) > 0 ? "busy" : "online",
					backend: MANAGED,
					...(a.description ? { description: a.description } : {}),
				}));
			return answer(200, { peers, store_epoch: epoch });
		}

		const create = /^\/remote\/(ask|notify)$/.exec(path);
		if (create) {
			const kind = create[1] as Kind;
			const text = typeof input.text === "string" ? input.text : "";
			if (new TextEncoder().encode(text).length > TEXT_LIMIT) return refuse(413, `message text is ${text.length} characters; the limit is ${TEXT_LIMIT} bytes`);
			const created = idTime(kind, input.id);
			if (created === null) return refuse(400, "malformed id");
			if (created < nowS - CREATE_HORIZON_S || created > nowS + FUTURE_SKEW_S) return refuse(400, "stale id");
			if (input.expected_epoch !== epoch) return answer(409, { error: "epoch_changed", store_epoch: epoch });
			const from = principal(input.from);
			if (!from) return refuse(403, "from must name the sending peer in a shared circle");
			const target = typeof input.to_peer === "string" ? this.agent(input.to_peer) : null;
			if (!this.reachable(from, target)) return refuse(404, `no reachable peer ${String(input.to_peer)} for ${from.display_name}`);
			if (late()) return refuse(504, "the request deadline passed before it was handled; nothing was done");
			// A new id spends admission in the same step that records it; a
			// retry of a known id reads its record and spends nothing.
			let taken: Taken = { ok: true };
			const result = this.records.create(
				{
					id: input.id as string,
					kind,
					from_machine: fromMachine,
					from_peer: from.peer_id,
					from_name: from.display_name,
					from_circle: from.circle,
					to_agent: target.id,
					text,
					created_at: created,
				},
				() => {
					taken = this.rate.creates(`${fromMachine}/${from.peer_id}`, Date.now());
					return taken.ok ? null : "rate_limited";
				},
			);
			if ("conflict" in result) return refuse(409, "request id already used for a different request");
			if ("refused" in result) return rateLimited(taken);
			const record = result.created ? this.dispatch(result.record, late, ceiling) : result.record;
			return answer(200, this.receipt(record, target.display_name, epoch));
		}

		const read = /^\/remote\/asks\/([^/]+)$/.exec(path);
		if (read) {
			const id = read[1];
			const created = idTime(kindOf(id), id);
			if (created === null) return refuse(400, "malformed id");
			const from = input.from as Partial<Principal> | undefined;
			const asker = typeof from?.peer_id === "string" ? from.peer_id : "";
			// A fence (an unknown id) spends the source's fence admission in the
			// same step that writes it; a known id spends nothing.
			let taken: Taken = { ok: true };
			const look = () =>
				this.records.read(id, fromMachine, asker, created, nowS - CREATE_HORIZON_S, () => {
					taken = this.rate.fences(`${fromMachine}/${asker}`, Date.now());
					return taken.ok ? null : "rate_limited";
				});
			let record = look();
			if (record === "not_found") return refuse(403, "not this origin's request");
			if (record === "expired") return answer(410, { error: "expired", store_epoch: epoch });
			if ("refused" in record) return rateLimited(taken);
			const waitMs = Math.min(Math.max(Number(input.wait) || 0, 0) * 1000, WAIT_CAP_MS, deadline - Date.now() - WAIT_MARGIN_MS);
			if (record.kind === "ask" && record.state !== "settled" && waitMs > 0) {
				await this.settledWithin(id, waitMs);
				// The record is known, so this look reads it and spends nothing.
				const again = look();
				if (typeof again !== "string" && !("refused" in again)) record = again;
			}
			const target = this.agent(record.to_agent);
			return answer(200, this.receipt(record, target?.display_name ?? record.to_agent, epoch));
		}

		return refuse(404, "Not found");
	}

	// receipt is the daemon's remoteReceipt, in its field order.
	private receipt(record: Inbound, responder: string, epoch: string): Record<string, unknown> {
		return {
			id: record.id,
			state: record.state,
			...(record.close_reason ? { close_reason: record.close_reason } : {}),
			...(record.reply !== null ? { reply: record.reply } : {}),
			responder,
			store_epoch: epoch,
		};
	}

	// dispatch hands a freshly recorded request to its agent once, in one
	// synchronous step with its admission: the budget check and the working
	// row it reserves never interleave with another request's. A refusal
	// settles the record with the reason, so the source reads it in its
	// receipt; an admitted run starts in the background, and the receipt says
	// open (ask) or delivered (notify).
	private dispatch(record: Inbound, late: () => boolean, ceiling: number | null): Inbound {
		const now = Date.now();
		const sender = `${record.from_name}@${record.from_machine}`;
		// The runtime's bound first: a request it would refuse never becomes a
		// run, and the hold it names is what admission weighs and persists.
		const bound = this.runtime.bound?.({ agent: record.to_agent, text: framed(sender, record.kind, record.id, record.text) }) ?? { holdUsd: 0 };
		const settled = this.ctx.storage.transactionSync(() => {
			if (late()) return this.records.settle(record.id, "not_delivered", null, now);
			if ("refusal" in bound) return this.records.settle(record.id, bound.refusal, null, now);
			const admitted = this.ledger.admit(record.to_agent, record.id, sender, bound.holdUsd, now, ceiling);
			if (admitted.refusal) return this.records.settle(record.id, admitted.refusal, null, now);
			this.records.advance(record.id, "dispatching", record.kind === "ask" ? "open" : "delivered");
			return false;
		});
		if (!settled) this.ctx.waitUntil(this.runOne(record, sender));
		return this.records.get(record.id) ?? record;
	}

	// runOne runs the agent's turn and settles the run, the record and the
	// charge in one step, then wakes the reads waiting on it and tells the
	// source machine. A runtime that throws settles the run unanswered with
	// the error, never silently.
	private async runOne(record: Inbound, sender: string): Promise<void> {
		const controller = new AbortController();
		let result: RunResult;
		try {
			result = await this.runtime.run({
				agent: record.to_agent,
				op: record.id,
				text: framed(sender, record.kind, record.id, record.text),
				maxSteps: LIMITS.stepsPerRun,
				signal: controller.signal,
			});
		} catch (error) {
			// The runtime threw past its own handling: whether the provider ran
			// is unknown, so the run's hold is charged, as an estimate.
			const hold = this.ledger.run(record.to_agent, record.id)?.hold_usd ?? 0;
			result = { status: "unanswered", reason: `error: ${error instanceof Error ? error.message : String(error)}`, text: null, usage: { tokensIn: 0, tokensOut: 0, costUsd: hold, basis: "estimated" } };
		}
		const now = Date.now();
		const [reason, reply] = remoteResult(result.status, result.reason, result.text);
		// The record settles with the run, a notify's too (its receipt said
		// delivered; its end makes the row terminal, so retention may take it).
		const won = this.ctx.storage.transactionSync(() => {
			const charged = this.ledger.settle(record.to_agent, record.id, result, now);
			if (charged) this.records.settle(record.id, reason, reply, now);
			return charged;
		});
		for (const wake of this.waiters.get(record.id) ?? []) wake();
		if (!won || record.kind !== "ask") return;
		// One push to the source, after the commit. A lost push is recovered
		// by the source reading the record back.
		await this.pushSettled(this.settledOf(record.id, reason, reply));
	}

	// settledWithin resolves when the ask settles or after ms, whichever is
	// first. The timer is cleared on settle, so no settled answer is held.
	private settledWithin(id: string, ms: number): Promise<void> {
		return new Promise<void>((resolve) => {
			const set = this.waiters.get(id) ?? new Set();
			this.waiters.set(id, set);
			const timer = setTimeout(done, ms);
			function done() {
				clearTimeout(timer);
				set.delete(done);
				resolve();
			}
			set.add(done);
		}).finally(() => {
			if (this.waiters.get(id)?.size === 0) this.waiters.delete(id);
		});
	}
}

// runtimeFor is the runtime the Worker's configuration names: Workers AI
// through the AI binding when MANAGED_PROVIDER is workers-ai and the binding
// is bound (model from MANAGED_MODEL, or the default), else a runtime that
// refuses every run and says why. Echo is never chosen here.
export function runtimeFor(env: Env): Runtime {
	if (env.MANAGED_PROVIDER === "workers-ai") {
		if (!env.AI) {
			console.error("managed: MANAGED_PROVIDER is workers-ai but the AI binding is not bound; runs are refused");
			return noProviderRuntime;
		}
		return providerRuntime(workersAI(env.AI as AiBinding, env.MANAGED_MODEL || undefined));
	}
	return noProviderRuntime;
}

function answer(status: number, value: unknown): Answer {
	return { status, body: new TextEncoder().encode(goMarshal(value) + "\n") };
}

// refuse is the daemon's error shape, {"detail": ...}.
const refuse = (status: number, detail: string): Answer => answer(status, { detail });

// rateLimited is the admission refusal: nothing was recorded, nothing ran;
// the source may retry after retry_after_s (the daemon treats a 429 at
// admission as definite and worth a retry).
const rateLimited = (taken: Taken): Answer => {
	const after = taken.ok ? 1 : taken.retryAfterS;
	return answer(429, { detail: `rate limited: retry after ${after} s; nothing was recorded`, error: "rate_limited", retry_after_s: after });
};
