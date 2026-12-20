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
  cost_usd REAL NOT NULL DEFAULT 0, PRIMARY KEY (agent, op));
CREATE INDEX IF NOT EXISTS runs_open ON runs (status, agent);
CREATE TABLE IF NOT EXISTS usage_event (
  id TEXT PRIMARY KEY, at INTEGER NOT NULL, day TEXT NOT NULL, agent TEXT NOT NULL, kind TEXT NOT NULL,
  tokens_in INTEGER NOT NULL DEFAULT 0, tokens_out INTEGER NOT NULL DEFAULT 0, cost_usd REAL NOT NULL, detail TEXT);
CREATE TABLE IF NOT EXISTS usage_day (
  day TEXT NOT NULL, agent TEXT NOT NULL, kind TEXT NOT NULL, events INTEGER NOT NULL DEFAULT 0,
  tokens_in INTEGER NOT NULL DEFAULT 0, tokens_out INTEGER NOT NULL DEFAULT 0, cost_usd REAL NOT NULL DEFAULT 0,
  PRIMARY KEY (day, agent, kind));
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
}

export interface Totals {
	runs: number;
	tokens_in: number;
	tokens_out: number;
	cost_usd: number;
}

export class Ledger {
	constructor(
		private sql: SqlStorage,
		private limits: Limits = LIMITS,
	) {}

	run(agent: string, op: string): Run | null {
		return (this.sql.exec("SELECT * FROM runs WHERE agent = ? AND op = ?", agent, op).toArray()[0] as unknown as Run | undefined) ?? null;
	}

	working(agent?: string): number {
		return agent
			? Number(this.sql.exec("SELECT COUNT(*) AS n FROM runs WHERE status = 'working' AND agent = ?", agent).one().n)
			: Number(this.sql.exec("SELECT COUNT(*) AS n FROM runs WHERE status = 'working'").one().n);
	}

	// admit starts a run for (agent, op) if the budgets allow, in one
	// synchronous step: the check and the working row it reserves never
	// interleave with another admission. A known op is not started again. The
	// refusal, if any, is metered as a limit event so it shows in usage.
	admit(agent: string, op: string, source: string | null, now: number): { started: boolean; refusal: string | null } {
		if (this.run(agent, op)) return { started: false, refusal: null };
		const day = utcDay(now);
		const sum = (where: string, ...args: SqlStorageValue[]) => Number(this.sql.exec(`SELECT COALESCE(SUM(cost_usd), 0) AS usd FROM usage_day WHERE kind = 'model' AND ${where}`, ...args).one().usd);
		const refusal = admission(
			{
				ownerDay: sum("day = ?", day),
				ownerMonth: sum("day >= ?", utcMonthStart(day)),
				agentDay: sum("day = ? AND agent = ?", day, agent),
				ownerInFlight: this.working(),
				agentInFlight: this.working(agent),
			},
			this.limits,
		);
		if (refusal) {
			this.meter(`limit:${agent}:${op}`, agent, "limit", { tokensIn: 0, tokensOut: 0, costUsd: 0 }, now, refusal);
			return { started: false, refusal };
		}
		this.sql.exec("INSERT INTO runs (agent, op, source, started_at, status) VALUES (?, ?, ?, ?, 'working')", agent, op, source, now);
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
	// object: their runtime promises died with it, so they end unanswered,
	// reason interrupted, and nothing is charged. Returns the runs ended.
	interrupt(now: number): { agent: string; op: string }[] {
		const rows = this.sql.exec("SELECT agent, op FROM runs WHERE status = 'working'").toArray() as { agent: string; op: string }[];
		if (rows.length) this.sql.exec("UPDATE runs SET settled_at = ?, status = 'unanswered', reason = 'interrupted' WHERE status = 'working'", now);
		return rows;
	}

	// meter records one usage event once; the day's rollup moves only when
	// the event is new.
	private meter(id: string, agent: string, kind: string, usage: Usage, now: number, detail: string | null): void {
		const day = utcDay(now);
		const inserted = this.sql.exec(
			"INSERT OR IGNORE INTO usage_event (id, at, day, agent, kind, tokens_in, tokens_out, cost_usd, detail) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
			id,
			now,
			day,
			agent,
			kind,
			usage.tokensIn,
			usage.tokensOut,
			usage.costUsd,
			detail,
		).rowsWritten;
		if (!inserted) return;
		this.sql.exec(
			`INSERT INTO usage_day (day, agent, kind, events, tokens_in, tokens_out, cost_usd) VALUES (?, ?, ?, 1, ?, ?, ?)
			 ON CONFLICT (day, agent, kind) DO UPDATE SET events = events + 1, tokens_in = tokens_in + excluded.tokens_in,
			   tokens_out = tokens_out + excluded.tokens_out, cost_usd = cost_usd + excluded.cost_usd`,
			day,
			agent,
			kind,
			usage.tokensIn,
			usage.tokensOut,
			usage.costUsd,
		);
	}

	// totals is what the tenant's agents spent on model runs since the given
	// day (inclusive), for tests and a later usage view.
	totals(sinceDay: string): Totals {
		const row = this.sql
			.exec(
				"SELECT COALESCE(SUM(events), 0) AS runs, COALESCE(SUM(tokens_in), 0) AS tokens_in, COALESCE(SUM(tokens_out), 0) AS tokens_out, COALESCE(SUM(cost_usd), 0) AS cost_usd FROM usage_day WHERE kind = 'model' AND day >= ?",
				sinceDay,
			)
			.one();
		return { runs: Number(row.runs), tokens_in: Number(row.tokens_in), tokens_out: Number(row.tokens_out), cost_usd: Number(row.cost_usd) };
	}
}
