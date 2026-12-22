// The tenant's ledger: every run of every managed agent and the usage it was
// charged for. It is the tenant's, not an agent's, because spend caps sum
// across agents. Every write is keyed by (agent, op) or an event id, so a
// retried report charges nothing twice; every read that decides admission
// runs in the same synchronous block as the row it admits.
import { LIMITS, type Limits, admission, utcDay, utcMonthStart } from "./limits";
import type { Usage } from "./runtime";

export const LEDGER_SCHEMA = `
CREATE TABLE IF NOT EXISTS runs (
  agent TEXT NOT NULL, op TEXT NOT NULL, source TEXT, started_at INTEGER NOT NULL, settled_at INTEGER,
  status TEXT NOT NULL, reason TEXT, answer TEXT, tokens_in INTEGER NOT NULL DEFAULT 0, tokens_out INTEGER NOT NULL DEFAULT 0,
  cost_usd REAL NOT NULL DEFAULT 0, hold_usd REAL NOT NULL DEFAULT 0, PRIMARY KEY (agent, op));
CREATE INDEX IF NOT EXISTS runs_open ON runs (status, agent);
CREATE TABLE IF NOT EXISTS usage_event (
  id TEXT PRIMARY KEY, at INTEGER NOT NULL, day TEXT NOT NULL, agent TEXT NOT NULL, kind TEXT NOT NULL,
  tokens_in INTEGER NOT NULL DEFAULT 0, tokens_out INTEGER NOT NULL DEFAULT 0, cost_usd REAL NOT NULL, basis TEXT NOT NULL DEFAULT 'reported', detail TEXT);
CREATE TABLE IF NOT EXISTS usage_day (
  day TEXT NOT NULL, agent TEXT NOT NULL, kind TEXT NOT NULL, events INTEGER NOT NULL DEFAULT 0,
  tokens_in INTEGER NOT NULL DEFAULT 0, tokens_out INTEGER NOT NULL DEFAULT 0, cost_usd REAL NOT NULL DEFAULT 0,
  estimated_usd REAL NOT NULL DEFAULT 0, PRIMARY KEY (day, agent, kind));
`;

export interface Run {
	agent: string;
	op: string;
	source: string | null;
	started_at: number;
	settled_at: number | null;
	status: "working" | "done" | "unanswered";
	reason: string | null;
	answer: string | null;
	tokens_in: number;
	tokens_out: number;
	cost_usd: number;
	hold_usd: number;
}

// Totals: cost_usd is everything charged against the budgets; estimated_usd
// is the part of it no provider confirmed (timeouts, errors, interruptions,
// answers without usage). Reported charges are the difference.
export interface Totals {
	runs: number;
	tokens_in: number;
	tokens_out: number;
	cost_usd: number;
	estimated_usd: number;
}

// Standing: the amounts weighed against the caps at one moment.
export interface Standing {
	spent_day_usd: number;
	estimated_day_usd: number;
	spent_month_usd: number;
	held_usd: number;
	in_flight: number;
}

export class Ledger {
	// limits is read on every admission, in its synchronous block: the caps
	// the owner has set by then for that agent (budget.ts), the defaults
	// otherwise.
	constructor(
		private sql: SqlStorage,
		private limits: (agent: string) => Limits = () => LIMITS,
	) {}

	private spent(where: string, ...args: SqlStorageValue[]): { usd: number; estimated: number } {
		const row = this.sql.exec(`SELECT COALESCE(SUM(cost_usd), 0) AS usd, COALESCE(SUM(estimated_usd), 0) AS estimated FROM usage_day WHERE kind = 'model' AND ${where}`, ...args).one();
		return { usd: Number(row.usd), estimated: Number(row.estimated) };
	}

	private held(where: string, ...args: SqlStorageValue[]): { usd: number; runs: number } {
		const row = this.sql.exec(`SELECT COALESCE(SUM(hold_usd), 0) AS usd, COUNT(*) AS runs FROM runs WHERE status = 'working' AND ${where}`, ...args).one();
		return { usd: Number(row.usd), runs: Number(row.runs) };
	}

	// standing is what counts against the caps right now, for the owner
	// (agent undefined) or one agent: the day's and month's charges, with the
	// estimated part of the day's, and the holds of runs in flight.
	standing(now: number, agent?: string): Standing {
		const day = utcDay(now);
		const scope = agent === undefined ? "1" : "agent = ?";
		const args = agent === undefined ? [] : [agent];
		const today = this.spent(`day = ? AND ${scope}`, day, ...args);
		const month = this.spent(`day >= ? AND ${scope}`, utcMonthStart(day), ...args);
		const held = this.held(scope, ...args);
		return { spent_day_usd: today.usd, estimated_day_usd: today.estimated, spent_month_usd: month.usd, held_usd: held.usd, in_flight: held.runs };
	}

	run(agent: string, op: string): Run | null {
		return (this.sql.exec("SELECT * FROM runs WHERE agent = ? AND op = ?", agent, op).toArray()[0] as unknown as Run | undefined) ?? null;
	}

	working(agent?: string): number {
		return agent
			? Number(this.sql.exec("SELECT COUNT(*) AS n FROM runs WHERE status = 'working' AND agent = ?", agent).one().n)
			: Number(this.sql.exec("SELECT COUNT(*) AS n FROM runs WHERE status = 'working'").one().n);
	}

	// admit starts a run for (agent, op) holding holdUsd if the budgets
	// allow, in one synchronous step: the check and the working row it
	// writes never interleave with another admission. The hold is persisted
	// on the row, so an instance that dies with the run in flight leaves the
	// amount to charge (interrupt). A known op is not started again. The
	// refusal, if any, is metered as a limit event so it shows in usage.
	// ceiling is the admin's monthly ceiling over the owner's cap (grant.ts).
	admit(agent: string, op: string, source: string | null, holdUsd: number, now: number, ceiling: number | null = null): { started: boolean; refusal: string | null } {
		if (this.run(agent, op)) return { started: false, refusal: null };
		const owner = this.standing(now);
		const mine = this.standing(now, agent);
		const refusal = admission(
			{ ownerDay: owner.spent_day_usd, ownerMonth: owner.spent_month_usd, agentDay: mine.spent_day_usd, ownerHeld: owner.held_usd, agentHeld: mine.held_usd, ownerInFlight: owner.in_flight },
			holdUsd,
			this.limits(agent),
			ceiling,
		);
		if (refusal) {
			this.meter(`limit:${agent}:${op}`, agent, "limit", { tokensIn: 0, tokensOut: 0, costUsd: 0, basis: "reported" }, now, refusal);
			return { started: false, refusal };
		}
		this.sql.exec("INSERT INTO runs (agent, op, source, started_at, status, hold_usd) VALUES (?, ?, ?, ?, 'working', ?)", agent, op, source, now, holdUsd);
		return { started: true, refusal: null };
	}

	// settle records a run's end and charges its usage, once: a second settle
	// of the same run changes nothing and charges nothing.
	settle(agent: string, op: string, result: { status: "done" | "unanswered"; reason: string | null; text: string | null; usage: Usage }, now: number): boolean {
		const changed =
			this.sql.exec(
				`UPDATE runs SET settled_at = ?, status = ?, reason = ?, answer = ?, tokens_in = ?, tokens_out = ?, cost_usd = ?
				 WHERE agent = ? AND op = ? AND status = 'working'`,
				now,
				result.status,
				result.reason,
				result.text,
				result.usage.tokensIn,
				result.usage.tokensOut,
				result.usage.costUsd,
				agent,
				op,
			).rowsWritten > 0;
		if (changed) this.meter(`run:${agent}:${op}`, agent, "model", result.usage, now, null);
		return changed;
	}

	// interrupt ends every run left working by an earlier instance of the
	// object: their runtime promises died with it, so each ends unanswered,
	// reason interrupted, charged its hold as an estimate (the provider may
	// have run it). The same settle path and event id as a normal end, so a
	// run is never charged twice. Returns the runs ended.
	interrupt(now: number): { agent: string; op: string }[] {
		const rows = this.sql.exec("SELECT agent, op, hold_usd FROM runs WHERE status = 'working'").toArray() as { agent: string; op: string; hold_usd: number }[];
		for (const row of rows) {
			this.settle(row.agent, row.op, { status: "unanswered", reason: "interrupted", text: null, usage: { tokensIn: 0, tokensOut: 0, costUsd: row.hold_usd, basis: "estimated" } }, now);
		}
		return rows;
	}

	// meter records one usage event once; the day's rollup moves only when
	// the event is new.
	private meter(id: string, agent: string, kind: string, usage: Usage, now: number, detail: string | null): void {
		const day = utcDay(now);
		const estimated = usage.basis === "estimated" ? usage.costUsd : 0;
		const inserted = this.sql.exec(
			"INSERT OR IGNORE INTO usage_event (id, at, day, agent, kind, tokens_in, tokens_out, cost_usd, basis, detail) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			id,
			now,
			day,
			agent,
			kind,
			usage.tokensIn,
			usage.tokensOut,
			usage.costUsd,
			usage.basis,
			detail,
		).rowsWritten;
		if (!inserted) return;
		this.sql.exec(
			`INSERT INTO usage_day (day, agent, kind, events, tokens_in, tokens_out, cost_usd, estimated_usd) VALUES (?, ?, ?, 1, ?, ?, ?, ?)
			 ON CONFLICT (day, agent, kind) DO UPDATE SET events = events + 1, tokens_in = tokens_in + excluded.tokens_in,
			   tokens_out = tokens_out + excluded.tokens_out, cost_usd = cost_usd + excluded.cost_usd, estimated_usd = estimated_usd + excluded.estimated_usd`,
			day,
			agent,
			kind,
			usage.tokensIn,
			usage.tokensOut,
			usage.costUsd,
			estimated,
		);
	}

	// totals is what the tenant's agents spent on model runs since the given
	// day (inclusive), for tests and a later usage view.
	totals(sinceDay: string): Totals {
		const row = this.sql
			.exec(
				"SELECT COALESCE(SUM(events), 0) AS runs, COALESCE(SUM(tokens_in), 0) AS tokens_in, COALESCE(SUM(tokens_out), 0) AS tokens_out, COALESCE(SUM(cost_usd), 0) AS cost_usd, COALESCE(SUM(estimated_usd), 0) AS estimated_usd FROM usage_day WHERE kind = 'model' AND day >= ?",
				sinceDay,
			)
			.one();
		return { runs: Number(row.runs), tokens_in: Number(row.tokens_in), tokens_out: Number(row.tokens_out), cost_usd: Number(row.cost_usd), estimated_usd: Number(row.estimated_usd) };
	}
}
