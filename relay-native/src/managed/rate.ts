// Admission rate: token buckets in the managed object's own storage, taken
// in the same synchronous step as the record they guard, so a burst cannot
// slip between the check and the row. They bound how fast records grow:
// per tenant, per source peer, and for the fences a read of an unknown id
// leaves. A refusal is definite and cheap (no row, no run); the daemon's
// source side treats a 429 at admission as refused and worth a retry.
import { type Bucket, RATE } from "./limits";

export const RATE_SCHEMA = `
CREATE TABLE IF NOT EXISTS admission_rate (name TEXT PRIMARY KEY, tokens REAL NOT NULL, at INTEGER NOT NULL);
`;

export type Taken = { ok: true } | { ok: false; retryAfterS: number };

export class Rate {
	constructor(private sql: SqlStorage) {}

	// take spends one token of the named bucket at now (ms), or says how long
	// until one is there. Persisted, so a cold start keeps the count.
	take(name: string, bucket: Bucket, now: number): Taken {
		const last = this.sql.exec("SELECT tokens, at FROM admission_rate WHERE name = ?", name).toArray()[0] as { tokens: number; at: number } | undefined;
		const tokens = last ? Math.min(bucket.burst, last.tokens + Math.max(0, now - last.at) / bucket.everyMs) : bucket.burst;
		if (tokens < 1) return { ok: false, retryAfterS: Math.ceil(((1 - tokens) * bucket.everyMs) / 1000) };
		this.sql.exec("INSERT INTO admission_rate (name, tokens, at) VALUES (?, ?, ?) ON CONFLICT (name) DO UPDATE SET tokens = excluded.tokens, at = excluded.at", name, tokens - 1, now);
		return { ok: true };
	}

	// creates is the gate for a new record from source on this tenant: the
	// source's bucket and the tenant's, in that order, so one source cannot
	// drain the tenant's for the others without first exhausting its own.
	creates(source: string, now: number): Taken {
		const mine = this.take(`source:${source}`, RATE.source, now);
		if (!mine.ok) return mine;
		return this.take("owner", RATE.owner, now);
	}

	// fences is the gate for a fence a read of an unknown id would leave.
	fences(source: string, now: number): Taken {
		return this.take(`fence:${source}`, RATE.fences, now);
	}
}
