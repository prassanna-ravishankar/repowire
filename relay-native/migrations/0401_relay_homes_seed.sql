-- Lane E: the Go relay's relay_homes rows, imported at cutover for the Tenant
-- objects. Each Tenant reads its own row (user_id = its tenant id) on first
-- wake, keeps it in its own storage, and deletes it here. Losing a row costs
-- only a re-election when the tenant's daemons next connect. Same shape as Go's
-- table; seen_at is Unix nanoseconds.
CREATE TABLE relay_homes_seed (
	user_id TEXT PRIMARY KEY,
	machine TEXT NOT NULL,
	install TEXT NOT NULL DEFAULT '',
	seen_at INTEGER NOT NULL DEFAULT 0
);
