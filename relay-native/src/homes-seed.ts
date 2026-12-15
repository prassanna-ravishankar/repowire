// Lane E: a tenant's home from the Go relay, carried over at cutover. The
// migration imports Go's relay_homes rows into D1's relay_homes_seed
// (0401); each Tenant moves its own row into its own storage once and
// deletes it. Without this every tenant would re-elect whichever machine says
// hello first, and a home its owner moved (PUT /api/v1/machines/home) would
// silently move back.
//
// The Tenant calls it from its constructor under blockConcurrencyWhile, so no
// hello is settled before the seed is in. It never throws (a throw there
// resets the object): a failed read is retried on the next wake, and until
// then the worst case is a re-election, as Go after a lost row.
//
// A tenant that has ever had a home (its home table exists, seeded or
// elected) never reads its seed again; nor does it need to, since a home
// elected natively wins over the seed. Until then each wake reads D1 once and
// writes nothing: a marker would be a storage write on every Tenant ever
// woken, invented keys' included, and would keep each of them stored. A
// tenant's first hello from a machine with an inbox elects a home, which ends
// the reads. It also leaves no way for a wake before the import to lock a
// tenant out of its seed.

export interface HomeRow {
	machine: string;
	install: string;
	seenAt: number; // Unix seconds, as Go stores relay_homes.seen_at
}

export async function seedHome(ctx: DurableObjectState, db: D1Database, homes: { has(): boolean; put(home: HomeRow): void }): Promise<void> {
	const tenant = ctx.id.name;
	if (!tenant || homes.has()) return;
	try {
		const row = await db.prepare(`SELECT machine, install, seen_at FROM relay_homes_seed WHERE user_id = ?`).bind(tenant).first<{ machine: string; install: string; seen_at: number }>();
		if (row) {
			homes.put({ machine: row.machine, install: row.install, seenAt: row.seen_at });
			await db.prepare(`DELETE FROM relay_homes_seed WHERE user_id = ?`).bind(tenant).run();
		}
	} catch (e) {
		console.warn(`relay: home seed for ${tenant} not read, retried on next wake: ${e instanceof Error ? e.message : String(e)}`);
	}
}
