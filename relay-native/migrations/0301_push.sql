-- Lane D: push. push_bindings came with 0001 (its Go shape, for lane E's
-- migration); these are its lookups, by tenant for a push and by key hash for
-- a device revoke, plus the open possession challenges.
CREATE INDEX push_bindings_user ON push_bindings(user_id);
CREATE INDEX push_bindings_key ON push_bindings(key_hash);

-- One open challenge per (token, tenant): one tenant registering a token
-- never replaces another tenant's challenge for it. expires_at is in ms.
CREATE TABLE push_challenges (
	token TEXT NOT NULL,
	user_id TEXT NOT NULL,
	nonce TEXT NOT NULL,
	expires_at INTEGER NOT NULL,
	PRIMARY KEY (token, user_id)
);
CREATE INDEX push_challenges_expiry ON push_challenges(expires_at);

-- The relay's one APNs provider token (an ES256 JWT, minted_at in ms), shared
-- by every isolate so Apple sees one token at a time, as from Go's one
-- process. id is "team/key id".
CREATE TABLE push_provider_tokens (
	id TEXT PRIMARY KEY,
	jwt TEXT NOT NULL,
	minted_at INTEGER NOT NULL
);
