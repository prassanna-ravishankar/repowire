-- Lane C (decision 1): what the relay keeps beside workers-oauth-provider's
-- KV store, in D1 because a revocation or a replay must hold in every colo at
-- once, and KV reads can lag a write by up to a minute.

-- Refresh tokens already exchanged, by hash (the Go relay's UsedRefresh
-- tombstones): presenting one again revokes its grant.
CREATE TABLE IF NOT EXISTS oauth_refresh_used (
	token_hash TEXT PRIMARY KEY,
	user_id TEXT NOT NULL,
	grant_id TEXT NOT NULL,
	expires_at INTEGER NOT NULL -- ms; a grant lives 30 days, so its tokens are dead by then
);
CREATE INDEX IF NOT EXISTS oauth_refresh_used_expires_at ON oauth_refresh_used(expires_at);

-- Grants revoked. The library deletes a grant's tokens through a KV list,
-- which can miss a token issued moments before; /mcp checks here too.
CREATE TABLE IF NOT EXISTS oauth_grant_revoked (
	grant_id TEXT PRIMARY KEY,
	expires_at INTEGER NOT NULL -- ms; past the grant's own end
);
CREATE INDEX IF NOT EXISTS oauth_grant_revoked_expires_at ON oauth_grant_revoked(expires_at);

-- Per tenant: grants approved at or before this time (ms) are revoked, as a
-- key rotation revokes all of an account's grants (relayserver revokeGrants).
-- The tenant '*' is every account: written before OAUTH_KEY is rotated, since
-- a new key changes every grant's user id (docs/operate/self-host-relay.md).
CREATE TABLE IF NOT EXISTS oauth_tenant_revoked (
	tenant TEXT PRIMARY KEY,
	at INTEGER NOT NULL
);
