// Who may use the hosted machine, and under what ceiling, by MANAGED_ENABLED
// mode. owner (owner.ts) is one configured tenant; "1" is the fixture switch
// (switch.ts); accounts is this file: the admin's table in D1, one row per
// GitHub sign-in, approved by hand. The Tenant reads the grant on every gate
// (visibility, the dial reservation, routing, the budget RPCs) and hands it
// to its Managed object with each call, so nothing holds a grant past the
// request that read it: a suspension is seen by the next request, and the
// private service (wrangler.managed.jsonc) needs no D1 binding of its own.
export const ACCOUNTS = "accounts";

export interface Grant {
	// The admin's ceiling on the tenant's monthly spend, in dollars, weighed
	// at admission over the owner's own monthly cap (limits.ts admission).
	// Zero admits nothing. null: the mode has no admin ceiling (owner and
	// fixture modes).
	ceilingUsdPerMonth: number | null;
}

export const UNCEILED: Grant = { ceilingUsdPerMonth: null };

// accountGrant is the tenant's grant in accounts mode, or null: no row, a
// status other than approved, an amount that is not a whole non-negative
// number of cents, no database, or any failure reading it. Denial is the
// only answer to doubt; the failure is logged without the tenant's name.
export async function accountGrant(db: D1Database | undefined, tenant: string | undefined): Promise<Grant | null> {
	if (!db || !tenant) return null;
	let row: { monthly_cents: unknown } | null;
	try {
		row = await db.prepare("SELECT monthly_cents FROM managed_accounts WHERE tenant = ? AND status = 'approved'").bind(tenant).first<{ monthly_cents: unknown }>();
	} catch (error) {
		console.error(`relay: managed grant lookup failed, denied: ${error instanceof Error ? error.message : String(error)}`);
		return null;
	}
	const cents = row?.monthly_cents;
	if (typeof cents !== "number" || !Number.isInteger(cents) || cents < 0) return null;
	return { ceilingUsdPerMonth: cents / 100 };
}
