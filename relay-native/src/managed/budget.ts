// The tenant's spend caps (vault: metering-and-cost): what admission weighs,
// set by the owner from the dashboard. Off the shelf they are LIMITS; a row
// here overrides them, outlives the instance, and applies to the next
// admission only. A run already admitted keeps its hold and is charged what
// it used, whatever the caps become: an edit never ends or re-bills a run.
import { LIMITS, type Limits } from "./limits";

export const BUDGET_SCHEMA = `
CREATE TABLE IF NOT EXISTS budget (
  k INTEGER PRIMARY KEY CHECK (k = 1), owner_usd_per_day REAL, owner_usd_per_month REAL, agent_usd_per_day REAL,
  run_usd_max REAL, runs_in_flight INTEGER, updated_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS budget_agent (agent TEXT PRIMARY KEY, usd_per_day REAL NOT NULL, updated_at INTEGER NOT NULL);
`;

// The caps an owner may set. agentUsdPerDay is every agent's unless the
// agent has its own (agents); stepsPerRun stays the runtime's own.
export const CAP_KEYS = ["ownerUsdPerDay", "ownerUsdPerMonth", "agentUsdPerDay", "runUsdMax", "runsInFlight"] as const;
export type CapKey = (typeof CAP_KEYS)[number];
export type Caps = Pick<Limits, CapKey> & { agents: Record<string, number> };
export const DEFAULT_CAPS: Caps = { ownerUsdPerDay: LIMITS.ownerUsdPerDay, ownerUsdPerMonth: LIMITS.ownerUsdPerMonth, agentUsdPerDay: LIMITS.agentUsdPerDay, runUsdMax: LIMITS.runUsdMax, runsInFlight: LIMITS.runsInFlight, agents: {} };

// What a cap may be set to. Beyond these is refused, never clamped: the
// caps in force are always exactly what the owner set. Daily and monthly
// amounts are to the cent; a run's, which is weighed against holds of a
// fraction of a cent, to a hundredth of a cent.
export const CAP_BOUNDS = { maxUsd: 10_000, maxRunUsd: 100, maxRunsInFlight: 32 };
export const AGENT_ID = /^[a-z0-9][a-z0-9_-]{0,63}$/;

// A patch sets each cap it names: a number sets it, null returns it to the
// default; a cap left out keeps its value. agents does the same per agent
// id, null returning that agent to agentUsdPerDay.
export type CapsPatch = Partial<Record<CapKey, number | null>> & { agents?: Record<string, number | null> };

const COLUMN: Record<CapKey, string> = { ownerUsdPerDay: "owner_usd_per_day", ownerUsdPerMonth: "owner_usd_per_month", agentUsdPerDay: "agent_usd_per_day", runUsdMax: "run_usd_max", runsInFlight: "runs_in_flight" };

// usd: a finite amount from 0 to max with no more than `decimals` decimals.
// Round-trip through decimal units so 0.29 passes but fractional units never do.
const usd = (value: unknown, decimals: number, max: number): boolean => {
	if (typeof value !== "number" || !Number.isFinite(value) || value < 0 || value > max) return false;
	const scaled = value * 10 ** decimals;
	return Math.round(scaled) / 10 ** decimals === value;
};

// validate is the patch as CapsPatch, or the reason it is not. Zero is
// allowed everywhere: it admits nothing new. Unknown keys and agents the
// caller does not vouch for are refused rather than ignored, so a misspelt
// cap never leaves the old one in force unnoticed.
export function validate(patch: unknown, knownAgent: (id: string) => boolean = () => true): { caps: CapsPatch } | { detail: string } {
	if (typeof patch !== "object" || patch === null || Array.isArray(patch)) return { detail: "budget: expected an object of caps" };
	const caps: CapsPatch = {};
	let named = 0;
	for (const [key, value] of Object.entries(patch)) {
		if (key === "agents") {
			if (typeof value !== "object" || value === null || Array.isArray(value)) return { detail: "budget: agents must be an object of agent id to daily dollars or null" };
			const agents: Record<string, number | null> = {};
			for (const [id, amount] of Object.entries(value)) {
				if (!AGENT_ID.test(id) || !knownAgent(id)) return { detail: `budget: unknown agent ${id}` };
				if (amount !== null && !usd(amount, 2, CAP_BOUNDS.maxUsd)) return { detail: `budget: agents.${id} must be dollars to the cent, at most $${CAP_BOUNDS.maxUsd.toFixed(2)}, or null for agentUsdPerDay` };
				agents[id] = amount as number | null;
				named++;
			}
			caps.agents = agents;
			continue;
		}
		if (!(CAP_KEYS as readonly string[]).includes(key)) return { detail: `budget: unknown cap ${key}; caps are ${CAP_KEYS.join(", ")}, agents` };
		named++;
		if (value === null) {
			caps[key as CapKey] = null;
			continue;
		}
		if (key === "runsInFlight") {
			if (typeof value !== "number" || !Number.isInteger(value) || value < 0 || value > CAP_BOUNDS.maxRunsInFlight) return { detail: `budget: runsInFlight must be a whole number from 0 to ${CAP_BOUNDS.maxRunsInFlight}, or null for the default` };
		} else if (key === "runUsdMax") {
			if (!usd(value, 4, CAP_BOUNDS.maxRunUsd)) return { detail: `budget: runUsdMax must be dollars to the hundredth of a cent, at most $${CAP_BOUNDS.maxRunUsd.toFixed(2)}, or null for the default` };
		} else if (!usd(value, 2, CAP_BOUNDS.maxUsd)) {
			return { detail: `budget: ${key} must be dollars to the cent, at most $${CAP_BOUNDS.maxUsd.toFixed(2)}, or null for the default` };
		}
		caps[key as CapKey] = value as number;
	}
	if (named === 0) return { detail: "budget: nothing to set" };
	return { caps };
}

interface Row {
	owner_usd_per_day: number | null;
	owner_usd_per_month: number | null;
	agent_usd_per_day: number | null;
	run_usd_max: number | null;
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
		const agents: Record<string, number> = {};
		for (const a of this.sql.exec("SELECT agent, usd_per_day FROM budget_agent ORDER BY agent").toArray() as { agent: string; usd_per_day: number }[]) agents[a.agent] = a.usd_per_day;
		if (!row) return { ...DEFAULT_CAPS, agents };
		return {
			ownerUsdPerDay: row.owner_usd_per_day ?? DEFAULT_CAPS.ownerUsdPerDay,
			ownerUsdPerMonth: row.owner_usd_per_month ?? DEFAULT_CAPS.ownerUsdPerMonth,
			agentUsdPerDay: row.agent_usd_per_day ?? DEFAULT_CAPS.agentUsdPerDay,
			runUsdMax: row.run_usd_max ?? DEFAULT_CAPS.runUsdMax,
			runsInFlight: row.runs_in_flight ?? DEFAULT_CAPS.runsInFlight,
			agents,
		};
	}

	// limits is what admission weighs for one agent: the caps, with the
	// agent's own daily amount where it has one.
	limits(agent: string): Limits {
		const { agents, ...caps } = this.caps();
		return { ...LIMITS, ...caps, agentUsdPerDay: Object.hasOwn(agents, agent) ? agents[agent] : caps.agentUsdPerDay };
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
			? { owner_usd_per_day: row.owner_usd_per_day, owner_usd_per_month: row.owner_usd_per_month, agent_usd_per_day: row.agent_usd_per_day, run_usd_max: row.run_usd_max, runs_in_flight: row.runs_in_flight }
			: { owner_usd_per_day: null, owner_usd_per_month: null, agent_usd_per_day: null, run_usd_max: null, runs_in_flight: null };
		for (const key of CAP_KEYS) if (key in caps) next[COLUMN[key]] = caps[key] ?? null;
		this.sql.exec(
			`INSERT INTO budget (k, owner_usd_per_day, owner_usd_per_month, agent_usd_per_day, run_usd_max, runs_in_flight, updated_at) VALUES (1, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT (k) DO UPDATE SET owner_usd_per_day = excluded.owner_usd_per_day, owner_usd_per_month = excluded.owner_usd_per_month,
			   agent_usd_per_day = excluded.agent_usd_per_day, run_usd_max = excluded.run_usd_max, runs_in_flight = excluded.runs_in_flight, updated_at = excluded.updated_at`,
			next.owner_usd_per_day,
			next.owner_usd_per_month,
			next.agent_usd_per_day,
			next.run_usd_max,
			next.runs_in_flight,
			now,
		);
		for (const [agent, amount] of Object.entries(caps.agents ?? {})) {
			if (amount === null) this.sql.exec("DELETE FROM budget_agent WHERE agent = ?", agent);
			else this.sql.exec("INSERT INTO budget_agent (agent, usd_per_day, updated_at) VALUES (?, ?, ?) ON CONFLICT (agent) DO UPDATE SET usd_per_day = excluded.usd_per_day, updated_at = excluded.updated_at", agent, amount, now);
		}
		return this.caps();
	}
}
