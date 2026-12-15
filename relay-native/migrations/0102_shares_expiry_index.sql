-- Lane B: listing shares sweeps the expired ones first
-- (DELETE ... WHERE expires_at <= now); without an index that is a full scan
-- of relay_shares on every list.
CREATE INDEX IF NOT EXISTS relay_shares_expires_at ON relay_shares(expires_at);
