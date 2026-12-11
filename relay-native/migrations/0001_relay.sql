-- The Go relay's tables (daemon-go/relayserver), in their current shape, so a
-- snapshot migrates row for row (lane E). OAuth's tables come with lane C,
-- once the library-or-port decision is made. relay_homes is tenant-local: it
-- lives in each Tenant Durable Object's own storage, not here.

-- Keys whose life changed: rotated (with lineage to their tenant), expired or
-- revoked. A key never seen here is valid when well formed (rw_..., 10-512
-- bytes), and its tenant is "token-" + sha256(key).
CREATE TABLE relay_keys (
	key_hash TEXT PRIMARY KEY,
	tenant_id TEXT NOT NULL,
	key_id TEXT NOT NULL UNIQUE,
	origin TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	expires_at INTEGER,
	revoked_at INTEGER,
	label TEXT NOT NULL DEFAULT ''
);

CREATE TABLE relay_pairings (
	pair_id TEXT PRIMARY KEY,
	tenant_id TEXT NOT NULL,
	code_hash TEXT NOT NULL UNIQUE,
	state TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,
	device_name TEXT NOT NULL DEFAULT '',
	claim_ip TEXT NOT NULL DEFAULT '',
	claim_hash TEXT NOT NULL DEFAULT '',
	key_id TEXT NOT NULL DEFAULT '',
	owner_ip TEXT NOT NULL DEFAULT ''
);

CREATE TABLE relay_shares (
	share_id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL,
	peer_name TEXT NOT NULL,
	peer_id TEXT NOT NULL DEFAULT '',
	permissions TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	expires_at INTEGER,
	machine TEXT NOT NULL DEFAULT ''
);
CREATE INDEX relay_shares_user ON relay_shares(user_id);

CREATE TABLE push_bindings (
	token TEXT PRIMARY KEY,
	user_id TEXT NOT NULL,
	bound_at INTEGER NOT NULL,
	key_hash TEXT NOT NULL DEFAULT ''
);
