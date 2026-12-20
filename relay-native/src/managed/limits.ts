// Spend guardrails for managed agents (vault: metering-and-cost). Cloudflare
// budget alerts notify, and can arrive a day late; these refuse. Pure, so
// every rule is a unit test; the ledger supplies the numbers.

export const LIMITS = {
	ownerUsdPerDay: 2,
	ownerUsdPerMonth: 20,
	agentUsdPerDay: 1,
	// Runs an owner may have in flight at once.
	runsInFlight: 4,
	// Model requests one run may make, for a runtime that makes them.
	stepsPerRun: 24,
};
export type Limits = typeof LIMITS;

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
// the hold.
export function admission(spent: Spent, hold: number, limits: Limits = LIMITS): string | null {
	if (spent.ownerInFlight >= limits.runsInFlight) return `busy: ${spent.ownerInFlight} runs in flight, the most allowed`;
	const over = (label: string, used: number, cap: number, resets: string) =>
		used >= cap || used + hold > cap ? `budget_exceeded: ${label} spent or holds $${used.toFixed(2)} of $${cap.toFixed(2)}; resets ${resets}` : null;
	return (
		over("owner", spent.ownerDay + spent.ownerHeld, limits.ownerUsdPerDay, "00:00 UTC") ??
		over("owner this month", spent.ownerMonth + spent.ownerHeld, limits.ownerUsdPerMonth, "on the 1st (UTC)") ??
		over("agent", spent.agentDay + spent.agentHeld, limits.agentUsdPerDay, "00:00 UTC")
	);
}
