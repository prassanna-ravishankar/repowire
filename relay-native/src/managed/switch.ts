// MANAGED is the machine id of the hosted machine (rfcs/managed-in-the-mesh.md).
// The relay reserves it: no daemon may dial as it while a tenant has managed on.
export const MANAGED = "managed";

// Whether a tenant has managed on. Off is the absence of a row: a Tenant
// woken for a key that never turns it on writes nothing here (the cost-abuse
// rule HomeStore follows), and nothing in the Worker's routes turns it on.
// This round it is set only by the fixture RPC on the Tenant.
export class ManagedSwitch {
	private made = false;

	constructor(private sql: SqlStorage) {}

	private has(): boolean {
		this.made ||= this.sql.exec("SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'managed'").toArray().length > 0;
		return this.made;
	}

	on(): boolean {
		return this.has() && this.sql.exec("SELECT 1 FROM managed WHERE k = 1 AND enabled = 1").toArray().length > 0;
	}

	// since is when managed was last turned on (epoch ms), 0 when never.
	since(): number {
		const row = this.has() ? this.sql.exec<{ since: number }>("SELECT since FROM managed WHERE k = 1 AND enabled = 1").toArray()[0] : undefined;
		return row?.since ?? 0;
	}

	set(enabled: boolean): void {
		if (!this.has()) {
			if (!enabled) return;
			this.sql.exec("CREATE TABLE IF NOT EXISTS managed (k INTEGER PRIMARY KEY CHECK (k = 1), enabled INTEGER NOT NULL, since INTEGER NOT NULL)");
			this.made = true;
		}
		this.sql.exec("INSERT INTO managed (k, enabled, since) VALUES (1, ?, ?) ON CONFLICT(k) DO UPDATE SET enabled = excluded.enabled, since = excluded.since", enabled ? 1 : 0, Date.now());
	}
}
