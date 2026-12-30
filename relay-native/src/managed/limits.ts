// Spend guardrails for managed agents (vault: metering-and-cost). Cloudflare
// budget alerts notify, and can arrive a day late; these refuse. Pure, so
// every rule is a unit test; the ledger supplies the numbers.

export const LIMITS = {
	ownerUsdPerDay: 2,
	ownerUsdPerMonth: 20,
	agentUsdPerDay: 1,
	// The most one run may hold (its worst case, before dispatch). The
	// owner's cap; the platform's own (provider_runtime BOUNDS.maxRunUsd)
	// is separate and refuses first.
	runUsdMax: 0.01,
	// Runs an owner may have in flight at once.
	runsInFlight: 4,
	// Model requests one run may make, for a runtime that makes them.
	stepsPerRun: 24,
};
export type Limits = typeof LIMITS;

// Admission rate (rate.ts): a bucket refills one token every everyMs up to
// burst. They bound how fast records grow, before any row is written.
export interface Bucket {
	burst: number;
	everyMs: number;
}
export const RATE = {
	// New requests (ask or notify) for the tenant's agents, all sources together.
	owner: { burst: 30, everyMs: 2_000 } as Bucket, // 30 a minute sustained
	// New requests from one source peer.
	source: { burst: 10, everyMs: 6_000 } as Bucket, // 10 a minute sustained
	// Fences one source may leave by reading ids that never arrived.
	fences: { burst: 20, everyMs: 3_000 } as Bucket, // 20 a minute sustained
};

export const utcDay = (ms: number) => new Date(ms).toISOString().slice(0, 10);
export const utcMonthStart = (day: string) => `${day.slice(0, 7)}-01`;

export interface Spent {
	ownerDay: number;
	ownerMonth: number;
	agentDay: number;
	// The holds of runs in flight: what each may cost at most, persisted at
	// admission, for the owner and for the agent.
	ownerHeld: number;
	agentHeld: number;
	ownerInFlight: number;
}

// admission is the refusal for a new run whose hold is `hold` dollars, or
// null when it may start. Money spent, money held by runs in flight and this
// run's hold count together against each cap, so a burst admitted together
// cannot pass a cap, and a run that ends with its outcome unknown is charged
// its hold rather than freeing it. A cap reached admits nothing, whatever
// the hold. ceiling is the admin's monthly ceiling (grant.ts), when the
// mode has one: it stands over the owner's monthly cap, so the lower of the
// two is the month's cap, and the refusal names which one bound.
export function admission(spent: Spent, hold: number, limits: Limits = LIMITS, ceiling: number | null = null): string | null {
	if (limits.runUsdMax <= 0 || hold > limits.runUsdMax) return `run_cap: this run could cost $${hold.toFixed(4)}; the most allowed a run is $${limits.runUsdMax.toFixed(4)}`;
	if (spent.ownerInFlight >= limits.runsInFlight) return `busy: ${spent.ownerInFlight} runs in flight, the most allowed`;
	const over = (label: string, used: number, cap: number, resets: string) =>
		used >= cap || used + hold > cap ? `budget_exceeded: ${label} spent or holds $${used.toFixed(2)} of $${cap.toFixed(2)}; resets ${resets}` : null;
	const ceiled = ceiling !== null && ceiling < limits.ownerUsdPerMonth;
	return (
		over("owner", spent.ownerDay + spent.ownerHeld, limits.ownerUsdPerDay, "00:00 UTC") ??
		over(ceiled ? "the account's monthly ceiling" : "owner this month", spent.ownerMonth + spent.ownerHeld, ceiled ? ceiling : limits.ownerUsdPerMonth, "on the 1st (UTC)") ??
		over("agent", spent.agentDay + spent.agentHeld, limits.agentUsdPerDay, "00:00 UTC")
	);
}
