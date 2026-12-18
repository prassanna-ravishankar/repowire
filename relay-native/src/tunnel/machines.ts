// Machines as a primitive (rfcs/machines.md; relayserver machines.go). A
// daemon describes itself in machine_hello on every connect; the Tenant keeps
// that on the socket's Conn and loses it with the socket. The one thing it
// stores is the tenant's home: the machine whose inbox is the human's, where
// requests that name no machine go.
import { type Conn, sameMachine } from "./conn";
import { rfc3339, rfc3339Nano } from "../wire";

// Hello is what a daemon says about itself, normalised as Go reads it.
export interface Hello {
	backends: string[]; // sorted, non-empty
	capabilities: string[]; // the flags that are on, sorted
	version: string;
	schema: number;
}

export function parseHello(frame: Record<string, unknown>): Hello {
	return {
		backends: stringList(frame.backends),
		capabilities: flags(frame.capabilities),
		version: typeof frame.version === "string" ? frame.version : "",
		schema: typeof frame.schema === "number" && Number.isFinite(frame.schema) ? Math.trunc(frame.schema) : 0,
	};
}

// Home is the stored row: the machine, its install (so a renamed host stays
// home) and when it was last seen (epoch seconds, 0 for never).
export interface Home {
	machine: string;
	install: string;
	seenAt: number;
}

// HomeView is how every machines answer names home; the install never leaves.
export interface HomeView {
	home_id: string;
	home_seen_at?: string;
}

export function homeView(home: Home): HomeView {
	return home.seenAt ? { home_id: home.machine, home_seen_at: rfc3339(home.seenAt * 1000) } : { home_id: home.machine };
}

// homeStore keeps the tenant's one home row in the object's SQLite. Its
// table is made by the first put, never on a read: a Tenant woken for a key
// that never says hello (any well-formed key is a tenant) then writes
// nothing, so it is not kept (relay-native-cost-abuse, item a).
export class HomeStore {
	private made = false;

	constructor(private sql: SqlStorage) {}

	// has is whether this tenant has ever had a home: seeded or elected.
	has(): boolean {
		this.made ||= this.sql.exec("SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'home'").toArray().length > 0;
		return this.made;
	}

	get(): Home {
		const row = this.has() ? this.sql.exec<{ machine: string; install: string; seen_at: number }>("SELECT machine, install, seen_at FROM home").toArray()[0] : undefined;
		return row ? { machine: row.machine, install: row.install, seenAt: row.seen_at } : { machine: "", install: "", seenAt: 0 };
	}

	put(home: Home): void {
		if (!this.has()) {
			this.sql.exec("CREATE TABLE IF NOT EXISTS home (k INTEGER PRIMARY KEY CHECK (k = 1), machine TEXT NOT NULL, install TEXT NOT NULL, seen_at INTEGER NOT NULL)");
			this.made = true;
		}
		this.sql.exec(
			"INSERT INTO home (k, machine, install, seen_at) VALUES (1, ?, ?, ?) ON CONFLICT(k) DO UPDATE SET machine = excluded.machine, install = excluded.install, seen_at = excluded.seen_at",
			home.machine,
			home.install,
			home.seenAt,
		);
	}

	// takenFrom is whether daemon names home under another install: both
	// installs known and different (#1582). The dial refuses it, connected or
	// not, so a machine that only shares home's name never takes home or its
	// requests. An install either side does not know matches, as sameMachine.
	takenFrom(daemon: string, install: string): boolean {
		const row = this.get();
		return row.machine !== "" && row.machine === daemon && !sameMachine(row.install, install);
	}

	// settle decides home on a daemon's hello (relayserver settleHome): home
	// coming back is noted; otherwise the first machine with an inbox becomes
	// home, or the same install under a new id (a renamed host). Home never
	// moves to another machine by itself, nor to another install under home's
	// id (the dial refuses that one; this holds for a socket older than the
	// refusal). moved means every machine is told.
	settle(conn: Conn, inbox: boolean): { home: string; moved: boolean } {
		const row = this.get();
		const mine: Home = { machine: conn.daemon, install: conn.install, seenAt: nowSeconds() };
		if (row.machine === conn.daemon && !sameMachine(row.install, conn.install)) return { home: row.machine, moved: false };
		if (row.machine === conn.daemon) {
			if (row.install && !conn.install) mine.install = row.install;
			this.put(mine);
			return { home: conn.daemon, moved: false };
		}
		if (inbox && (row.machine === "" || (row.install !== "" && row.install === conn.install))) {
			this.put(mine);
			return { home: conn.daemon, moved: true };
		}
		return { home: row.machine, moved: false };
	}

	// left notes when home disconnects (seen_at, shown while it is offline).
	left(conn: Conn): void {
		const row = this.get();
		if (row.machine === conn.daemon) this.put({ ...row, seenAt: nowSeconds() });
	}
}

// ownerOf is the tenant id: the name the Worker addressed the Tenant by,
// which is the tenant validate() chose. An object reached any other way
// (idFromString) has none, and fails loudly rather than describe machines as
// no one's.
export function ownerOf(id: DurableObjectId): string {
	if (!id.name) throw new Error("Tenant addressed without a name");
	return id.name;
}

// descriptor is a connection as a GET /api/v1/machines row, in Go's field
// order (MachineDescriptor); version and schema are omitted when empty.
export function descriptor(conn: Conn, owner: string, home: string): Record<string, unknown> {
	const hello = conn.hello;
	const row: Record<string, unknown> = {
		id: conn.daemon,
		owner,
		kind: "daemon", // managed machines are described by the relay itself (Phase 2)
		backends: hello?.backends ?? [],
		capabilities: Object.fromEntries((hello?.capabilities ?? []).map((flag) => [flag, true])),
	};
	if (hello?.version) row.version = hello.version;
	if (hello?.schema) row.schema = hello.schema;
	row.home = conn.daemon === home;
	row.connected_at = rfc3339Nano(conn.connectedAt);
	return row;
}

// homeOfflineDetail is proto.HomeOfflineDetail: the one sentence the relay and
// every daemon use when home is offline.
export function homeOfflineDetail(home: string, seenAt: string): string {
	return seenAt ? `Home machine ${home} is offline (last seen ${seenAt}).` : `Home machine ${home} is offline.`;
}

// homeTakenDetail is the dial's 409 when its id is home under another
// install (#1582). It names the command that works from the refused machine:
// PUT /api/v1/machines/home goes over HTTP, not the refused socket.
export function homeTakenDetail(id: string): string {
	return `${id} is home for another install of repowire. If this is that machine reinstalled, make it home again: repowire machines home ${id}. If it is another machine, give it another name (daemon.machine_name in ~/.repowire/config.yaml).`;
}

export function byString<T>(key: (item: T) => string): (a: T, b: T) => number {
	return (a, b) => (key(a) < key(b) ? -1 : key(a) > key(b) ? 1 : 0);
}

function nowSeconds(): number {
	return Math.floor(Date.now() / 1000);
}

function stringList(value: unknown): string[] {
	return Array.isArray(value) ? value.filter((v): v is string => typeof v === "string" && v !== "").sort() : [];
}

// flags reads a capability set: an object of flags, as /conversations sends
// it, or a list of names.
function flags(value: unknown): string[] {
	if (Array.isArray(value)) return [...new Set(stringList(value))];
	if (value && typeof value === "object") {
		return Object.entries(value)
			.filter(([flag, on]) => flag !== "" && on === true)
			.map(([flag]) => flag)
			.sort();
	}
	return [];
}
