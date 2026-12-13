// A Durable Object has one alarm. Alarms shares it between every kind of
// deadline the object keeps (a Tenant's key ends, a Limiter's idle cleanup),
// so no lane's setAlarm can cancel another's. Nothing else in a class calls
// setAlarm or deleteAlarm. Owned by the integrator.
//
// Deadlines live in the object's own SQLite, one row per (kind, key), so they
// survive eviction and hibernation. The alarm is always at the earliest row.

// A handler that throws is retried this much later, not dropped.
export const RETRY_MS = 30_000;

export type AlarmHandlers = Record<string, (key: string) => Promise<void> | void>;

export class Alarms {
	private ready = false;

	constructor(private readonly ctx: DurableObjectState) {}

	// table creates the alarms table on first use, and again after deleteAll.
	private table(): SqlStorage {
		const sql = this.ctx.storage.sql;
		if (!this.ready) {
			sql.exec("CREATE TABLE IF NOT EXISTS alarms (kind TEXT NOT NULL, key TEXT NOT NULL, at INTEGER NOT NULL, PRIMARY KEY (kind, key))");
			this.ready = true;
		}
		return sql;
	}

	// deleteAll wipes the object's whole storage, its alarm included (our
	// compatibility date makes storage.deleteAll() delete the alarm), for an
	// object that forgets itself. Use it instead of storage.deleteAll(), so
	// this instance knows its table is gone.
	async deleteAll(): Promise<void> {
		await this.ctx.storage.deleteAll();
		this.ready = false;
	}

	// arm sets (kind, key) to fire at `at` (epoch ms), keeping the earlier
	// time when one is already armed: a deadline only ever moves earlier (a
	// key's end, which a later write must not postpone).
	async arm(kind: string, key: string, at: number): Promise<void> {
		this.table().exec("INSERT INTO alarms (kind, key, at) VALUES (?, ?, ?) ON CONFLICT(kind, key) DO UPDATE SET at = min(at, excluded.at)", kind, key, at);
		await this.sync();
	}

	// rearm sets (kind, key) to fire at exactly `at`, earlier or later than
	// before: a recurring deadline (a sweep, an idle timer), including one
	// that re-arms itself from its own handler.
	async rearm(kind: string, key: string, at: number): Promise<void> {
		this.table().exec("INSERT INTO alarms (kind, key, at) VALUES (?, ?, ?) ON CONFLICT(kind, key) DO UPDATE SET at = excluded.at", kind, key, at);
		await this.sync();
	}

	// cancel drops (kind, key), if armed.
	async cancel(kind: string, key: string): Promise<void> {
		this.table().exec("DELETE FROM alarms WHERE kind = ? AND key = ?", kind, key);
		await this.sync();
	}

	// pending lists what is armed, earliest first. A read creates nothing:
	// an object that never armed one stores nothing.
	pending(): { kind: string; key: string; at: number }[] {
		const sql = this.ctx.storage.sql;
		if (!this.ready && !sql.exec("SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'alarms'").toArray().length) return [];
		return this.table().exec<{ kind: string; key: string; at: number }>("SELECT kind, key, at FROM alarms ORDER BY at, kind, key").toArray();
	}

	// run is the object's alarm(): it runs every due row's handler, deletes the
	// rows that succeeded and re-arms for the next. A row its own handler set
	// to a new time with rearm() is kept; arm() to a later time changes
	// nothing, so that row is done and deleted. A handler that throws keeps its row,
	// pushed RETRY_MS on. A kind with no handler is a bug: it is logged loudly
	// and dropped, so it cannot refire forever. A handler may end with
	// deleteAll(); run then stops, leaving the object empty.
	async run(handlers: AlarmHandlers): Promise<void> {
		const sql = this.table();
		const now = Date.now();
		const due = sql.exec<{ kind: string; key: string; at: number }>("SELECT kind, key, at FROM alarms WHERE at <= ? ORDER BY at", now).toArray();
		for (const row of due) {
			const handle = handlers[row.kind];
			if (!handle) {
				console.error(`alarms: no handler for kind ${JSON.stringify(row.kind)}; dropping ${JSON.stringify(row.key)}`);
				sql.exec("DELETE FROM alarms WHERE kind = ? AND key = ? AND at = ?", row.kind, row.key, row.at);
				continue;
			}
			try {
				await handle(row.key);
				if (!this.ready) return; // the handler forgot the whole object (deleteAll)
				sql.exec("DELETE FROM alarms WHERE kind = ? AND key = ? AND at = ?", row.kind, row.key, row.at);
			} catch (err) {
				console.error(`alarms: ${row.kind} ${JSON.stringify(row.key)} failed, retrying in ${RETRY_MS} ms:`, err);
				sql.exec("UPDATE alarms SET at = ? WHERE kind = ? AND key = ? AND at = ?", now + RETRY_MS, row.kind, row.key, row.at);
			}
		}
		await this.sync();
	}

	// sync points the object's one alarm at the earliest row, or clears it.
	private async sync(): Promise<void> {
		const next = this.table().exec<{ at: number | null }>("SELECT min(at) AS at FROM alarms").one().at;
		if (next === null) await this.ctx.storage.deleteAlarm();
		else await this.ctx.storage.setAlarm(next);
	}
}
