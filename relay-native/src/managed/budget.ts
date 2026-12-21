// The tenant's spend caps (vault: metering-and-cost): what admission weighs,
// set by the owner from the dashboard. Off the shelf they are LIMITS; a row
// here overrides them, outlives the instance, and applies to the next
// admission only. A run already admitted keeps its hold and is charged what
// it used, whatever the caps become: an edit never ends or re-bills a run.
import { LIMITS, type Limits } from "./limits";

export const BUDGET_SCHEMA = `
CREATE TABLE IF NOT EXISTS budget (
  k INTEGER PRIMARY KEY CHECK (k = 1), owner_usd_per_day REAL, owner_usd_per_month REAL, agent_usd_per_day REAL,
  runs_in_flight INTEGER, updated_at INTEGER NOT NULL);
`;

// The caps an owner may set. stepsPerRun stays the runtime's own.
export const CAP_KEYS = ["ownerUsdPerDay", "ownerUsdPerMonth", "agentUsdPerDay", "runsInFlight"] as const;
export type CapKey = (typeof CAP_KEYS)[number];
export type Caps = Pick<Limits, CapKey>;
export const DEFAULT_CAPS: Caps = { ownerUsdPerDay: LIMITS.ownerUsdPerDay, ownerUsdPerMonth: LIMITS.ownerUsdPerMonth, agentUsdPerDay: LIMITS.agentUsdPerDay, runsInFlight: LIMITS.runsInFlight };

// What a cap may be set to. Beyond these is refused, never clamped: the
// caps in force are always exactly what the owner set.
export const CAP_BOUNDS = { maxUsd: 10_000, maxRunsInFlight: 32 };

// A patch sets each cap it names: a number sets it, null returns it to the
// default; a cap left out keeps its value.
export type CapsPatch = Partial<Record<CapKey, number | null>>;

const COLUMN: Record<CapKey, string> = { ownerUsdPerDay: "owner_usd_per_day", ownerUsdPerMonth: "owner_usd_per_month", agentUsdPerDay: "agent_usd_per_day", runsInFlight: "runs_in_flight" };

// validate is the patch as CapsPatch, or the reason it is not. Amounts are
// dollars to the cent, zero allowed (zero admits nothing new); runs in
// flight a whole number. Unknown keys are refused rather than ignored, so
// a misspelt cap never leaves the old one in force unnoticed.
export function validate(patch: unknown): { caps: CapsPatch } | { detail: string } {
	if (typeof patch !== "object" || patch === null || Array.isArray(patch)) return { detail: "budget: expected an object of caps" };
	const caps: CapsPatch = {};
	for (const [key, value] of Object.entries(patch)) {
		if (!(CAP_KEYS as readonly string[]).includes(key)) return { detail: `budget: unknown cap ${key}; caps are ${CAP_KEYS.join(", ")}` };
		if (value === null) {
			caps[key as CapKey] = null;
			continue;
		}
		if (typeof value !== "number" || !Number.isFinite(value) || value < 0) return { detail: `budget: ${key} must be a number of at least 0, or null for the default` };
		if (key === "runsInFlight") {
			if (!Number.isInteger(value) || value > CAP_BOUNDS.maxRunsInFlight) return { detail: `budget: runsInFlight must be a whole number from 0 to ${CAP_BOUNDS.maxRunsInFlight}` };
		} else if (value > CAP_BOUNDS.maxUsd || Math.round(value * 100) !== value * 100) {
			return { detail: `budget: ${key} must be dollars to the cent, at most $${CAP_BOUNDS.maxUsd.toFixed(2)}` };
		}
		caps[key as CapKey] = value;
	}
	if (Object.keys(caps).length === 0) return { detail: "budget: nothing to set" };
	return { caps };
}

interface Row {
	owner_usd_per_day: number | null;
	owner_usd_per_month: number | null;
	agent_usd_per_day: number | null;
	runs_in_flight: number | null;
	updated_at: number;
}

export class Budget {
	constructor(private sql: SqlStorage) {}

	private row(): Row | null {
		return (this.sql.exec("SELECT * FROM budget WHERE k = 1").toArray()[0] as unknown as Row | undefined) ?? null;
	}

	// caps is what admission weighs now: the owner's settings over the
	// defaults. Read on every admission, in its synchronous block, so an
	// edit committed before a request applies to it and one after does not.
	caps(): Caps {
		const row = this.row();
		if (!row) return { ...DEFAULT_CAPS };
		return {
			ownerUsdPerDay: row.owner_usd_per_day ?? DEFAULT_CAPS.ownerUsdPerDay,
			ownerUsdPerMonth: row.owner_usd_per_month ?? DEFAULT_CAPS.ownerUsdPerMonth,
			agentUsdPerDay: row.agent_usd_per_day ?? DEFAULT_CAPS.agentUsdPerDay,
			runsInFlight: row.runs_in_flight ?? DEFAULT_CAPS.runsInFlight,
		};
	}

	limits(): Limits {
		return { ...LIMITS, ...this.caps() };
	}

	// updatedAt is when the owner last set a cap, null when never.
	updatedAt(): number | null {
		return this.row()?.updated_at ?? null;
	}

	// set applies a validated patch; the caps in force afterwards are returned
	// and are exactly what was set.
	set(caps: CapsPatch, now: number): Caps {
		const row = this.row();
		const next: Record<string, number | null> = row
			? { owner_usd_per_day: row.owner_usd_per_day, owner_usd_per_month: row.owner_usd_per_month, agent_usd_per_day: row.agent_usd_per_day, runs_in_flight: row.runs_in_flight }
			: { owner_usd_per_day: null, owner_usd_per_month: null, agent_usd_per_day: null, runs_in_flight: null };
		for (const key of CAP_KEYS) if (key in caps) next[COLUMN[key]] = caps[key] ?? null;
		this.sql.exec(
			`INSERT INTO budget (k, owner_usd_per_day, owner_usd_per_month, agent_usd_per_day, runs_in_flight, updated_at) VALUES (1, ?, ?, ?, ?, ?)
			 ON CONFLICT (k) DO UPDATE SET owner_usd_per_day = excluded.owner_usd_per_day, owner_usd_per_month = excluded.owner_usd_per_month,
			   agent_usd_per_day = excluded.agent_usd_per_day, runs_in_flight = excluded.runs_in_flight, updated_at = excluded.updated_at`,
			next.owner_usd_per_day,
			next.owner_usd_per_month,
			next.agent_usd_per_day,
			next.runs_in_flight,
			now,
		);
		return this.caps();
	}
}
