// Push bindings and possession challenges in D1, a port of
// relayserver/apns_bindings.go. A relay sends a daemon's push only to device
// tokens bound to the daemon's own tenant, so one tenant cannot put alerts on
// another tenant's phone.
//
// Knowing a token proves nothing (Apple treats tokens as identifiers), so a
// registration alone never binds. An accepted registration opens a challenge:
// a background push carrying a random nonce that only the device holding the
// token receives. The app echoes it to POST /push/devices/verify under its own
// relay key, and the token binds to that key's tenant only if the tenant
// opened the challenge. A later verified registration by another tenant moves
// the token: only the device's real holder can complete one.
//
// Challenges live in D1, not in the Tenant object, because the object may
// hibernate between the challenge push and the app's echo. Expired ones are
// dropped when the next one opens (lazy repair, no timer).
import { b64url } from "./apns";

const MAX_TOKENS_PER_USER = 20; // the oldest binding is dropped first
const CHALLENGE_TTL_MS = 10 * 60_000;
const MAX_CHALLENGES = 4096; // relay-wide; full refuses
const MAX_CHALLENGES_PER_USER = 20;

// normalToken is how a token is stored and compared.
export function normalToken(token: string): string {
	return token.trim().toLowerCase();
}

// validDeviceToken accepts lowercase hex APNs tokens, the daemon registry's rule.
export function validDeviceToken(token: string): boolean {
	return /^[0-9a-f]{32,200}$/.test(token);
}

// owned returns which of tokens (normalized) are bound to user.
export async function owned(db: D1Database, user: string, tokens: string[]): Promise<Set<string>> {
	if (!tokens.length) return new Set();
	const { results } = await db
		.prepare(`SELECT token FROM push_bindings WHERE user_id = ? AND token IN (SELECT value FROM json_each(?))`)
		.bind(user, JSON.stringify(tokens))
		.all<{ token: string }>();
	return new Set(results.map((r) => r.token));
}

// unbind forgets token only when user owns it.
export async function unbind(db: D1Database, token: string, user: string): Promise<void> {
	await db.prepare(`DELETE FROM push_bindings WHERE token = ? AND user_id = ?`).bind(token, user).run();
}

// dropKeyBindings is the statement that forgets every token bound by the keys
// keyHashes selects (SQL returning key hashes, with its params): revoking a
// paired device, or rotating its key away, drops the tokens it bound (#1143).
// It is a statement, not a call, so lane B runs it in the same batch as the
// revoke: a revoked phone never keeps its pushes because a second write
// failed. Its meta.changes is push_tokens_dropped.
export function dropKeyBindings(db: D1Database, keyHashes: string, ...params: unknown[]): D1PreparedStatement {
	return db.prepare(`DELETE FROM push_bindings WHERE key_hash != '' AND key_hash IN (${keyHashes})`).bind(...params);
}

// openChallenge starts a challenge for token on behalf of user and returns
// its nonce, or null when the table (or user's share of it) is full. A newer
// challenge from the same user for the same token replaces its older one;
// other users' challenges for the token are untouched.
export async function openChallenge(db: D1Database, token: string, user: string, now = Date.now()): Promise<string | null> {
	const [, counts] = await db.batch([
		db.prepare(`DELETE FROM push_challenges WHERE expires_at <= ?`).bind(now),
		db.prepare(`SELECT COUNT(*) AS total, COALESCE(SUM(user_id = ?1), 0) AS mine, COALESCE(MAX(token = ?2 AND user_id = ?1), 0) AS replacing FROM push_challenges`).bind(user, token),
	]);
	const { total, mine, replacing } = (counts.results as { total: number; mine: number; replacing: number }[])[0];
	if (!replacing && (total >= MAX_CHALLENGES || mine >= MAX_CHALLENGES_PER_USER)) return null;
	const nonce = "pv_" + b64url(crypto.getRandomValues(new Uint8Array(24)));
	await db
		.prepare(`INSERT INTO push_challenges(token, user_id, nonce, expires_at) VALUES (?, ?, ?, ?) ON CONFLICT(token, user_id) DO UPDATE SET nonce = excluded.nonce, expires_at = excluded.expires_at`)
		.bind(token, user, nonce, now + CHALLENGE_TTL_MS)
		.run();
	return nonce;
}

// verifyChallenge binds token to user, recording the verifying key's hash,
// when user has a live challenge for token and nonce matches it. The bind,
// the per-user trim (a no-op when nothing bound) and spending the challenge are one batch (a transaction),
// so two echoes of one nonce cannot both bind; a mismatch leaves it open.
export async function verifyChallenge(db: D1Database, token: string, nonce: string, user: string, keyHash: string, now = Date.now()): Promise<boolean> {
	const live = `FROM push_challenges WHERE token = ?1 AND user_id = ?2 AND nonce = ?3 AND expires_at > ?4`;
	const [, , spent] = await db.batch([
		db
			.prepare(`INSERT INTO push_bindings(token, user_id, bound_at, key_hash) SELECT token, user_id, ?5, ?6 ${live} ON CONFLICT(token) DO UPDATE SET user_id = excluded.user_id, bound_at = excluded.bound_at, key_hash = excluded.key_hash`)
			.bind(token, user, nonce, now, Math.floor(now / 1000), keyHash),
		db
			.prepare(`DELETE FROM push_bindings WHERE user_id = ?1 AND token NOT IN (SELECT token FROM push_bindings WHERE user_id = ?1 ORDER BY bound_at DESC, rowid DESC LIMIT ?2)`)
			.bind(user, MAX_TOKENS_PER_USER),
		db.prepare(`DELETE ${live} RETURNING token`).bind(token, user, nonce, now),
	]);
	return spent.results.length > 0;
}
