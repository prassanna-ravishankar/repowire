// Spend guardrails for managed agents (vault: metering-and-cost). Cloudflare
// budget alerts notify, and can arrive a day late; these refuse. Pure, so
// every rule is a unit test; the ledger supplies the numbers.

export const LIMITS = {
	ownerUsdPerDay: 2,
	ownerUsdPerMonth: 20,
	agentUsdPerDay: 1,
	// A run admitted counts this much until it settles, so runs admitted
	// together cannot take the budget past its cap by more than what a run
	// costs above its reserve. A run's real cost replaces it at settle.
	reserveUsdPerRun: 0.05,
	// Runs an owner may have in flight at once: the most a burst can reserve.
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
	// Runs in flight for the owner and for the agent, each reserved.
	ownerInFlight: number;
	agentInFlight: number;
}

// admission is the refusal for a new run, or null when it may start. Spent
// money and reserved runs count together against each cap.
export function admission(spent: Spent, limits: Limits = LIMITS): string | null {
	if (spent.ownerInFlight >= limits.runsInFlight) return `busy: ${spent.ownerInFlight} runs in flight, the most allowed`;
	const reserve = limits.reserveUsdPerRun;
	const owner = spent.ownerDay + spent.ownerInFlight * reserve;
	const month = spent.ownerMonth + spent.ownerInFlight * reserve;
	const agent = spent.agentDay + spent.agentInFlight * reserve;
	const over = (label: string, used: number, cap: number, resets: string) =>
		used + reserve > cap ? `budget_exceeded: ${label} spent $${used.toFixed(2)} of $${cap.toFixed(2)}; resets ${resets}` : null;
	return over("owner", owner, limits.ownerUsdPerDay, "00:00 UTC") ?? over("owner this month", month, limits.ownerUsdPerMonth, "on the 1st (UTC)") ?? over("agent", agent, limits.agentUsdPerDay, "00:00 UTC");
}
