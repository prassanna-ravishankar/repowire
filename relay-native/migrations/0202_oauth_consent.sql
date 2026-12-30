-- Lane C (decision 1): consent requests already approved, by id (the Go
-- relay's Consumed records), so one approval issues one code.
CREATE TABLE IF NOT EXISTS oauth_consent_used (
	id TEXT PRIMARY KEY,
	expires_at INTEGER NOT NULL -- ms; the request's own 10 minutes
);
CREATE INDEX IF NOT EXISTS oauth_consent_used_expires_at ON oauth_consent_used(expires_at);
