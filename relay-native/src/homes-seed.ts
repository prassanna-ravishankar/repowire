// Lane E: a tenant's home from the Go relay, carried over at cutover. The
// migration imports Go's relay_homes rows into D1's relay_homes_seed
// (0401); each Tenant moves its own row into its own storage once and
// deletes it. Without this every tenant would re-elect whichever machine says
// hello first, and a home its owner moved (PUT /api/v1/machines/home) would
// silently move back.
//
// The Tenant calls it from its constructor under blockConcurrencyWhile, so no
// hello is settled before the seed is in. A marker in the object's own
// storage means D1 is read once per tenant, not on every wake. It never
// throws (a throw there resets the object): a failed read is retried on the
// next wake, and until then the worst case is a re-election, as Go after a
// lost row.
//
// The marker is set after a read that found no row too, so a tenant that
// wakes before the import is in never reads its seed. The cutover runbook
// rules that out: nothing reaches the production native Worker until the
// import is verified, canaries included. Marking only when a row is found
// would instead make every tenant without a Go home (every tenant made after
// cutover) read D1 on every wake, for good.

const SEEDED = "home_seeded";

export interface HomeRow {
	machine: string;
	install: string;
	seenAt: number; // Unix seconds, as Go stores relay_homes.seen_at
}

export async function seedHome(ctx: DurableObjectState, db: D1Database, homes: { get(): HomeRow; put(home: HomeRow): void }): Promise<void> {
	const tenant = ctx.id.name;
	if (!tenant || ctx.storage.kv.get(SEEDED)) return;
	try {
		const row = await db.prepare(`SELECT machine, install, seen_at FROM relay_homes_seed WHERE user_id = ?`).bind(tenant).first<{ machine: string; install: string; seen_at: number }>();
		// A home elected natively already (a hello raced the cutover) wins.
		if (row && !homes.get().machine) homes.put({ machine: row.machine, install: row.install, seenAt: row.seen_at });
		if (row) await db.prepare(`DELETE FROM relay_homes_seed WHERE user_id = ?`).bind(tenant).run();
		ctx.storage.kv.put(SEEDED, true);
	} catch (e) {
		console.warn(`relay: home seed for ${tenant} not read, retried on next wake: ${e instanceof Error ? e.message : String(e)}`);
	}
}
