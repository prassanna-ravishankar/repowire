// Retention for the managed object's tables: the daemon's rule for
// cross-machine records (state/retention.go RemoteWindow), a fixed window
// whatever the owner's policy, since a resend or read-back of an id may come
// until the create horizon (6 days) has passed. The sweep is lazy (nothing
// runs on a timer): a request runs it when one is due, at most hourly, in
// bounded batches, so no request waits long and a backlog is taken in parts.
//
// What goes, past the window: settled records and their fences, ended runs,
// and the usage events that deduplicated their charges. What stays: any run
// still working and any record not settled (recovery ends those first, on
// the cold start that finds them), the daily usage rollups (the budgets'
// history, one small row a day per agent and kind), the agents, the epoch.

export const REMOTE_WINDOW_S = 7 * 24 * 3600;
export const SWEEP_INTERVAL_MS = 3600_000;
const BATCH = 500;
const MAX_BATCHES = 20;
const SWEPT_AT = "managed:swept_at";

interface Rule {
	name: string;
	table: string;
	where: string;
	args: SqlStorageValue[];
}

// rules at now (ms): every row they match is past the window and terminal.
export function rules(now: number): Rule[] {
	const cutoffS = Math.floor(now / 1000) - REMOTE_WINDOW_S;
	const cutoffMs = now - REMOTE_WINDOW_S * 1000;
	return [
		{ name: "remote_inbound", table: "remote_inbound", where: "state = 'settled' AND created_at < ?", args: [cutoffS] },
		{ name: "remote_fences", table: "remote_fences", where: "created_at < ?", args: [cutoffS] },
		// A run ages with the record it answered (its op is the record's id),
		// so the two go together; an ended run whose record is gone guards nothing.
		{ name: "runs", table: "runs", where: "status != 'working' AND started_at < ?", args: [cutoffMs] },
		{ name: "usage_event", table: "usage_event", where: "at < ?", args: [cutoffMs] },
	];
}

export class Retention {
	constructor(
		private sql: SqlStorage,
		private kv: DurableObjectStorage["kv"],
	) {}

	// due is whether a sweep should run now: none recorded, or the last one
	// an interval ago.
	due(now: number): boolean {
		const last = this.kv.get<number>(SWEPT_AT);
		return last === undefined || now - last >= SWEEP_INTERVAL_MS;
	}

	// sweep runs every rule once in batches and records the time; returns
	// the rows each rule deleted. A rule with work left when the budget runs
	// out finishes on a later sweep.
	sweep(now: number): Record<string, number> {
		this.kv.put(SWEPT_AT, now);
		const counts: Record<string, number> = {};
		let budget = MAX_BATCHES;
		for (const rule of rules(now)) {
			while (budget > 0) {
				budget--;
				const changed = this.sql.exec(`DELETE FROM ${rule.table} WHERE rowid IN (SELECT rowid FROM ${rule.table} WHERE ${rule.where} LIMIT ${BATCH})`, ...rule.args).rowsWritten;
				if (changed) counts[rule.name] = (counts[rule.name] ?? 0) + changed;
				if (changed < BATCH) break;
			}
		}
		return counts;
	}
}
