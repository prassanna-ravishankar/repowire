// The tenant's records of requests other machines sent to its managed agents
// (rfcs/cross-machine-circles.md, the target side), with the fences that
// guard an id read before it arrived. Each multi-statement change is one
// synchronous transaction and each terminal write a compare-and-set, as the
// daemon's state store does it, so a settle, a read and a retried create
// change nothing once a result is recorded.

export type InboundState = "dispatching" | "open" | "delivered" | "settled";

export interface Envelope {
	id: string;
	kind: "ask" | "notify";
	from_machine: string;
	from_peer: string;
	from_name: string;
	from_circle: string;
	to_agent: string;
	text: string;
	created_at: number; // unix seconds, from the id
}

export interface Inbound extends Envelope {
	state: InboundState;
	close_reason: string | null;
	reply: string | null;
}

export const RECORDS_SCHEMA = `
CREATE TABLE IF NOT EXISTS remote_inbound (
  id TEXT PRIMARY KEY, kind TEXT NOT NULL, from_machine TEXT NOT NULL, from_peer TEXT NOT NULL, from_name TEXT NOT NULL,
  from_circle TEXT NOT NULL, to_agent TEXT NOT NULL, text TEXT NOT NULL, created_at INTEGER NOT NULL, state TEXT NOT NULL,
  close_reason TEXT, reply TEXT, settled_at INTEGER);
CREATE TABLE IF NOT EXISTS remote_fences (
  id TEXT NOT NULL, from_machine TEXT NOT NULL, from_peer TEXT NOT NULL, created_at INTEGER NOT NULL, PRIMARY KEY (id, from_machine));
`;

const fenced = (id: string, fromMachine: string, fromPeer: string, createdAt: number): Inbound => ({
	id,
	kind: id.startsWith("notif-") ? "notify" : "ask",
	from_machine: fromMachine,
	from_peer: fromPeer,
	from_name: "",
	from_circle: "",
	to_agent: "",
	text: "",
	created_at: createdAt,
	state: "settled",
	close_reason: "not_delivered",
	reply: null,
});

export class Records {
	constructor(
		private sql: SqlStorage,
		private storage: DurableObjectStorage,
	) {}

	// storeEpoch is written once on first use; a source whose expected epoch
	// differs is told, and settles its ask result_lost (the daemon's rule).
	storeEpoch(): string {
		let epoch = this.storage.kv.get<string>("managed:store_epoch");
		if (!epoch) {
			epoch = crypto.randomUUID();
			this.storage.kv.put("managed:store_epoch", epoch);
		}
		return epoch;
	}

	// create records a request before dispatch. A fence for the id answers
	// not_delivered; a known id answers its record, created=false; the same
	// id with a different envelope is a conflict. A new id passes `admit`
	// first, in the same step: a refusal (rate) writes nothing, and a retry
	// of a known id never spends admission.
	create(record: Envelope, admit: () => string | null): { conflict: true } | { refused: string } | { record: Inbound; created: boolean } {
		return this.storage.transactionSync(() => {
			const fence = this.sql.exec("SELECT 1 FROM remote_fences WHERE id = ? AND from_machine = ?", record.id, record.from_machine).toArray()[0];
			if (fence) return { record: fenced(record.id, record.from_machine, record.from_peer, record.created_at), created: false };
			const known = this.get(record.id);
			if (known) {
				const same = (["kind", "from_machine", "from_peer", "from_name", "from_circle", "to_agent", "text"] as const).every((k) => known[k] === record[k]);
				return same ? { record: known, created: false } : { conflict: true as const };
			}
			const refused = admit();
			if (refused) return { refused };
			this.sql.exec(
				`INSERT INTO remote_inbound (id, kind, from_machine, from_peer, from_name, from_circle, to_agent, text, created_at, state)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'dispatching')`,
				record.id,
				record.kind,
				record.from_machine,
				record.from_peer,
				record.from_name,
				record.from_circle,
				record.to_agent,
				record.text,
				record.created_at,
			);
			return { record: this.get(record.id)!, created: true };
		});
	}

	// read is the recorded origin reading its request. Another origin is
	// not_found. An unknown id inside the create horizon is fenced, so a late
	// create of it can no longer run; one past the horizon may have existed
	// and been pruned, so it is expired. A new fence passes `admit` first,
	// in the same step: refused, nothing is written and the read is refused.
	read(id: string, fromMachine: string, fromPeer: string, createdAt: number, horizon: number, admit: () => string | null): Inbound | "not_found" | "expired" | { refused: string } {
		return this.storage.transactionSync(() => {
			const known = this.get(id);
			if (known) return known.from_machine === fromMachine && known.from_peer === fromPeer ? known : "not_found";
			const fence = this.sql.exec("SELECT from_peer FROM remote_fences WHERE id = ? AND from_machine = ?", id, fromMachine).toArray()[0];
			if (!fence) {
				if (createdAt < horizon) return "expired";
				const refused = admit();
				if (refused) return { refused };
				this.sql.exec("INSERT INTO remote_fences (id, from_machine, from_peer, created_at) VALUES (?, ?, ?, ?)", id, fromMachine, fromPeer, createdAt);
			} else if (fence.from_peer !== fromPeer) return "not_found";
			return fenced(id, fromMachine, fromPeer, createdAt);
		});
	}

	// unsettled counts the records without a result: in dispatch or running.
	unsettled(): number {
		return Number(this.sql.exec("SELECT COUNT(*) AS n FROM remote_inbound WHERE state != 'settled'").one().n);
	}

	// stuck is every record left mid-dispatch: recorded, but the step that
	// admits it never committed. Nothing ran, so each settles not_delivered.
	stuck(): Inbound[] {
		return this.sql.exec("SELECT * FROM remote_inbound WHERE state = 'dispatching'").toArray() as unknown as Inbound[];
	}

	get(id: string): Inbound | null {
		return (this.sql.exec("SELECT * FROM remote_inbound WHERE id = ?", id).toArray()[0] as unknown as Inbound | undefined) ?? null;
	}

	advance(id: string, from: InboundState, to: InboundState): boolean {
		return this.sql.exec("UPDATE remote_inbound SET state = ? WHERE id = ? AND state = ?", to, id, from).rowsWritten > 0;
	}

	// settle writes the first result and reports whether this call won.
	settle(id: string, reason: string, reply: string | null, now: number): boolean {
		return (
			this.sql.exec("UPDATE remote_inbound SET state = 'settled', close_reason = ?, reply = ?, settled_at = ? WHERE id = ? AND state != 'settled'", reason, reply, now, id).rowsWritten >
			0
		);
	}
}
