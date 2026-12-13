// Remote MCP's sign-in (decision 1: Cloudflare's workers-oauth-provider). The
// library's authorization server owns discovery, registration, the token
// endpoint (exchange, refresh, revocation) and its store (OAUTH_KV); this
// relay owns the consent page and /mcp, which checks its bearer here. Part of
// the separately loaded MCP module (build-mcp.mjs), never Worker startup.
import { type AuthRequest, GrantType, OAuthAuthorizationServer } from "@cloudflare/workers-oauth-provider";
import type { Env } from "../env";
import { type McpAuth, type McpScope, SCOPE_NAMES, unauthorized } from "../mcp/auth";
import { oauthError } from "./http";

// The Go relay's lifetimes (relayserver accessLifetime, grantLifetime): a
// grant lasts 30 days from consent, however often it is refreshed.
const ACCESS_SECONDS = 15 * 60;
const GRANT_SECONDS = 30 * 24 * 60 * 60;

// GrantProps travel with a grant, encrypted in OAUTH_KV: the tenant, the
// relay key that approved it (so a key's end can end its grants), when, and
// the grant's id, which names the sender ("relay-mcp-" + id, as Go's
// relaySender) once the code is exchanged.
export interface GrantProps {
	tenant: string;
	keyId: string;
	at: number;
	grantId?: string;
}

// grantUser is the library's userId for a tenant. The library writes it into
// every token in clear ("userId:grantId:secret"), and a tenant id is the hash
// of the account's first key, so a client holds an HMAC of it under
// OAUTH_KEY instead: unlinkable without the secret, and recomputable from the
// tenant to list or revoke its grants. Rotating OAUTH_KEY changes every
// userId, and bearerAuth refuses a token whose userId is not the tenant's
// under the live key, so rotating it ends every grant automatically.
export async function grantUser(env: Env, tenant: string): Promise<string> {
	return "u" + hex(await hmac(env, "grant-user", tenant)).slice(0, 32);
}

// hmac is HMAC-SHA256 under OAUTH_KEY, with a label per use so one secret
// serves each purpose apart. No secret, no OAuth: OAuthKeyMissing.
export async function hmac(env: Env, label: string, data: string): Promise<Uint8Array> {
	if (!env.OAUTH_KEY) throw new OAuthKeyMissing();
	const key = await crypto.subtle.importKey("raw", new TextEncoder().encode(env.OAUTH_KEY), { name: "HMAC", hash: "SHA-256" }, false, ["sign"]);
	return new Uint8Array(await crypto.subtle.sign("HMAC", key, new TextEncoder().encode(label + "\0" + data)));
}

export class OAuthKeyMissing extends Error {
	constructor() {
		super("OAUTH_KEY is not set");
		this.name = "OAuthKeyMissing";
	}
}

function hex(bytes: Uint8Array): string {
	return [...bytes].map((b) => b.toString(16).padStart(2, "0")).join("");
}

// A token is "userId:grantId:secret" (the library's format); tokenGrant is its
// first two parts. They are in clear, so they prove nothing: every rule
// below also matches the token's hash against what the relay or the library
// recorded before it acts.
function tokenGrant(token: string): { userId: string; grantId: string } | null {
	const parts = token.split(":");
	return parts.length === 3 && parts.every(Boolean) ? { userId: parts[0], grantId: parts[1] } : null;
}

// GrantRecord is the part of the library's grant:{userId}:{grantId} KV record
// the relay reads (storage-schema.md; test/oauth.test.ts pins it).
interface GrantRecord {
	clientId: string;
	refreshTokenId?: string;
	previousRefreshTokenId?: string;
}

function grantRecord(env: Env, userId: string, grantId: string): Promise<GrantRecord | null> {
	return env.OAUTH_KV.get<GrantRecord>(`grant:${userId}:${grantId}`, "json");
}

// endGrant revokes a grant: first in D1, which /mcp reads, so it holds in
// every colo at once; then in the library's store.
export async function endGrant(env: Env, issuer: string, userId: string, grantId: string): Promise<void> {
	const now = Date.now();
	await env.RELAY_DB.batch([
		env.RELAY_DB.prepare("DELETE FROM oauth_grant_revoked WHERE grant_id IN (SELECT grant_id FROM oauth_grant_revoked WHERE expires_at<=? LIMIT 50)").bind(now),
		env.RELAY_DB.prepare("INSERT INTO oauth_grant_revoked(grant_id,expires_at) VALUES(?,?) ON CONFLICT(grant_id) DO NOTHING").bind(grantId, now + GRANT_SECONDS * 1000),
	]);
	await authorizationServer(issuer).getOAuthApi(env).revokeGrant(grantId, userId);
}

// refreshReplayed is the Go relay's refresh-token replay rule, kept in front
// of the library: a refresh token already exchanged is theft or a broken
// client, so its whole grant is revoked, whichever client presents it.
// "Already exchanged" is a tombstone (oauth_refresh_used), or the grant's
// previous refresh token (the library keeps it usable until its successor is
// used), never a mere mismatch: anyone who saw a token knows its grant id.
// True when the token was a used one.
export async function refreshReplayed(env: Env, issuer: string, token: string): Promise<boolean> {
	const hash = await sha256(token);
	const row = await env.RELAY_DB.prepare("SELECT user_id, grant_id FROM oauth_refresh_used WHERE token_hash=? AND expires_at>?").bind(hash, Date.now()).first<{ user_id: string; grant_id: string }>();
	let used = row ? { userId: row.user_id, grantId: row.grant_id } : null;
	if (!used) {
		const grant = tokenGrant(token);
		if (grant && (await grantRecord(env, grant.userId, grant.grantId))?.previousRefreshTokenId === hash) used = grant;
	}
	if (!used) return false;
	await endGrant(env, issuer, used.userId, used.grantId);
	console.log(`oauth: a used refresh token was presented again; grant ${used.grantId} revoked`);
	return true;
}

// refreshUsed records a refresh token the library just exchanged. False when
// it was already recorded: two exchanges of one token raced, and the caller
// treats the second as a replay. Expired rows go on the way (lazy, no timer).
export async function refreshUsed(env: Env, token: string): Promise<boolean> {
	const grant = tokenGrant(token);
	if (!grant) return true; // the library took it, so it has this shape; never a reason to refuse
	const now = Date.now();
	const [, inserted] = await env.RELAY_DB.batch([
		env.RELAY_DB.prepare("DELETE FROM oauth_refresh_used WHERE token_hash IN (SELECT token_hash FROM oauth_refresh_used WHERE expires_at<=? LIMIT 50)").bind(now),
		env.RELAY_DB.prepare("INSERT INTO oauth_refresh_used(token_hash,user_id,grant_id,expires_at) VALUES(?,?,?,?) ON CONFLICT(token_hash) DO NOTHING RETURNING token_hash").bind(await sha256(token), grant.userId, grant.grantId, now + GRANT_SECONDS * 1000),
	]);
	return inserted.results.length === 1;
}

// revokedByToken is relayserver oauthRevoke: any live token of a grant (its
// refresh token, the one just replaced, or an access token), presented by the
// client the grant belongs to, revokes the whole grant. The library alone
// would end only an access token. False when the token is none of these; the
// library then answers as RFC 7009 has it.
export async function revokedByToken(env: Env, issuer: string, token: string, clientId: string): Promise<boolean> {
	const grant = tokenGrant(token);
	if (!grant) return false;
	const record = await grantRecord(env, grant.userId, grant.grantId);
	if (!record || record.clientId !== clientId) return false;
	const hash = await sha256(token);
	const live = record.refreshTokenId === hash || record.previousRefreshTokenId === hash || (await env.OAUTH_KV.get(`token:${grant.userId}:${grant.grantId}:${hash}`)) !== null;
	if (!live) return false;
	await endGrant(env, issuer, grant.userId, grant.grantId);
	return true;
}

// liveGrants lists a tenant's grants the relay still honours: in the
// library's store, not revoked in D1, and approved after the tenant's
// watermark (oauth_tenant_revoked), so the list matches what /mcp accepts.
export async function liveGrants(env: Env, issuer: string, tenant: string) {
	const oauth = authorizationServer(issuer).getOAuthApi(env);
	const userId = await grantUser(env, tenant);
	const since = (await env.RELAY_DB.prepare("SELECT at FROM oauth_tenant_revoked WHERE tenant=?").bind(tenant).first<{ at: number }>())?.at ?? 0;
	const out = [];
	let cursor: string | undefined;
	do {
		const page = await oauth.listUserGrants(userId, { cursor });
		for (const g of page.items) {
			const at = (g.metadata as { at?: number } | undefined)?.at ?? 0;
			if (since && at <= since) continue;
			if (await env.RELAY_DB.prepare("SELECT 1 FROM oauth_grant_revoked WHERE grant_id=?").bind(g.id).first()) continue;
			out.push(g);
		}
		cursor = page.cursor;
	} while (cursor);
	return { userId, grants: out };
}

// revokeAllGrants clears a tenant's grants out of the library's store after
// a rotation's watermark (src/oauth/revoke.ts) has already refused them in
// /mcp; the count is the rotation's grants_revoked.
export async function revokeAllGrants(env: Env, issuer: string, tenant: string): Promise<number> {
	const oauth = authorizationServer(issuer).getOAuthApi(env);
	const userId = await grantUser(env, tenant);
	let n = 0;
	let cursor: string | undefined;
	do {
		const page = await oauth.listUserGrants(userId, { cursor });
		for (const g of page.items) {
			await oauth.revokeGrant(g.id, userId);
			n++;
		}
		cursor = page.cursor;
	} while (cursor);
	return n;
}

// disconnect is relayserver oauthDisconnect's revocation: the grant, if it is
// this tenant's.
export async function disconnect(env: Env, issuer: string, tenant: string, grantId: string): Promise<void> {
	const userId = await grantUser(env, tenant);
	if (await grantRecord(env, userId, grantId)) await endGrant(env, issuer, userId, grantId);
}

// Pending is a consent request between the page and its POST (relayserver
// oauthPending): the library's parsed request, the browser it was shown to
// (the hash of its rw_oauth_csrf nonce), and when it lapses. Sealed: signed
// under OAUTH_KEY, not encrypted, since nothing in it is secret.
export interface Pending {
	id: string;
	request: AuthRequest;
	browser: string;
	expires: number; // ms
}

const PENDING_LIMIT = 12 << 10; // securecookie MaxLength, as Go seals it

export async function seal(env: Env, pending: Pending): Promise<string> {
	const body = b64url(new TextEncoder().encode(JSON.stringify(pending)));
	return body + "." + b64url(await hmac(env, "consent", body));
}

// unseal is the pending request, or null when it is forged, malformed or
// too long. Expiry and browser are the caller's checks.
export async function unseal(env: Env, sealed: string): Promise<Pending | null> {
	const [body, mac, extra] = sealed.split(".");
	if (!body || !mac || extra !== undefined || sealed.length > PENDING_LIMIT) return null;
	const want = await hmac(env, "consent", body);
	const got = unb64url(mac);
	if (!got || !timingSafeEqual(got, want)) return null;
	try {
		return JSON.parse(new TextDecoder().decode(unb64url(body) ?? new Uint8Array())) as Pending;
	} catch {
		return null;
	}
}

function timingSafeEqual(a: Uint8Array, b: Uint8Array): boolean {
	return a.byteLength === b.byteLength && crypto.subtle.timingSafeEqual(a, b);
}

function b64url(bytes: Uint8Array): string {
	let s = "";
	for (const b of bytes) s += String.fromCharCode(b);
	return btoa(s).replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "");
}

function unb64url(s: string): Uint8Array | null {
	if (!/^[A-Za-z0-9_-]*$/.test(s)) return null;
	const bin = atob(s.replaceAll("-", "+").replaceAll("_", "/") + "=".repeat((4 - (s.length % 4)) % 4));
	return Uint8Array.from(bin, (c) => c.charCodeAt(0));
}

// consentUsed records an approved consent request; false when it already was
// (Go: "Consent was already used"). now is the time the caller checked the
// request's expiry against, so the prune of lapsed rows can never take this
// request's own row: its expires_at is still ahead of now.
export async function consentUsed(env: Env, pending: Pending, now: number): Promise<boolean> {
	const [, inserted] = await env.RELAY_DB.batch([
		env.RELAY_DB.prepare("DELETE FROM oauth_consent_used WHERE id IN (SELECT id FROM oauth_consent_used WHERE expires_at<=? LIMIT 50)").bind(now),
		env.RELAY_DB.prepare("INSERT INTO oauth_consent_used(id,expires_at) VALUES(?,?) ON CONFLICT(id) DO NOTHING RETURNING id").bind(pending.id, pending.expires),
	]);
	return inserted.results.length === 1;
}

// consentWasUsed: an approved request comes back (Go checks it for a deny
// too, so a replayed deny after an allow is refused as well).
export async function consentWasUsed(env: Env, pending: Pending): Promise<boolean> {
	return (await env.RELAY_DB.prepare("SELECT 1 FROM oauth_consent_used WHERE id=?").bind(pending.id).first()) !== null;
}

export async function sha256(s: string): Promise<string> {
	return hex(new Uint8Array(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(s))));
}

const servers = new Map<string, OAuthAuthorizationServer<Env>>();

// authorizationServer is the one for this relay's issuer (the library fixes
// it at construction; OAUTH_ISSUER is per deploy).
export function authorizationServer(issuer: string): OAuthAuthorizationServer<Env> {
	let server = servers.get(issuer);
	if (!server) {
		server = new OAuthAuthorizationServer<Env>({
			issuer,
			resources: [mcpResource(issuer)],
			defaultResource: mcpResource(issuer),
			authorizeEndpoint: "/oauth/authorize",
			tokenEndpoint: "/oauth/token",
			clientRegistrationEndpoint: "/oauth/register",
			scopesSupported: Object.values(SCOPE_NAMES),
			accessTokenTTL: ACCESS_SECONDS,
			refreshTokenTTL: GRANT_SECONDS,
			clientRegistrationCallback: ({ clientMetadata }) => registrationRefusal(clientMetadata),
			// The code's exchange is the first time a grant's id is known.
			tokenExchangeCallback: ({ grantType, grantId, props }) => (grantType === GrantType.AUTHORIZATION_CODE ? { newProps: { ...(props as GrantProps), grantId } } : undefined),
		});
		servers.set(issuer, server);
	}
	return server;
}

export function mcpResource(issuer: string): string {
	return issuer + "/mcp";
}

// registrationRefusal is relayserver oauthRegister's checks beyond the
// library's own (which already takes only https or loopback http callbacks):
// public clients, 1 to 8 callbacks of at most 2048 bytes and 4096 in all, a
// name of at most 120 bytes.
function registrationRefusal(meta: Record<string, unknown>): { code: string; description: string } | undefined {
	const redirects = meta.redirect_uris;
	const name = meta.client_name;
	const method = meta.token_endpoint_auth_method;
	if (!Array.isArray(redirects) || redirects.length === 0 || redirects.length > 8 || (name !== undefined && (typeof name !== "string" || utf8Length(name) > 120)) || (method !== undefined && method !== "none")) {
		return { code: "invalid_client_metadata", description: "Public clients with redirect_uris are required" };
	}
	let total = 0;
	for (const raw of redirects) {
		if (typeof raw !== "string" || utf8Length(raw) > 2048 || (total += utf8Length(raw)) > 4096) {
			return { code: "invalid_redirect_uri", description: "Use HTTPS or a loopback HTTP callback without fragments or credentials" };
		}
	}
	return undefined;
}

function utf8Length(s: string): number {
	return new TextEncoder().encode(s).byteLength;
}

// bearerAuth is /mcp's OAuth: the access token, valid for this relay's /mcp
// and its grant not revoked (D1: the grant, or every grant of its tenant up
// to a time), as the tenant, scopes and sender its grant carries; anything
// else is Go's 401. A store that fails is 503.
export async function bearerAuth(env: Env, request: Request): Promise<McpAuth | Response> {
	const issuer = env.OAUTH_ISSUER;
	const header = request.headers.get("Authorization") ?? "";
	if (!issuer || !header.startsWith("Bearer ")) return unauthorized(issuer);
	try {
		const token = await authorizationServer(issuer).validateToken<GrantProps>(mcpResource(issuer), header.slice(7), env);
		const props = token?.props;
		if (!token || !props?.grantId) return unauthorized(issuer);
		// A grant filed under another OAUTH_KEY is refused: rotating the key
		// ends every grant, in each colo as soon as the new key is live there.
		if (token.userId !== (await grantUser(env, props.tenant))) return unauthorized(issuer);
		const revoked = await env.RELAY_DB.prepare("SELECT EXISTS(SELECT 1 FROM oauth_grant_revoked WHERE grant_id=?1) AS grant_gone, (SELECT at FROM oauth_tenant_revoked WHERE tenant=?2) AS tenant_since")
			.bind(props.grantId, props.tenant)
			.first<{ grant_gone: number; tenant_since: number | null }>();
		if (!revoked || revoked.grant_gone || (revoked.tenant_since !== null && props.at <= revoked.tenant_since)) return unauthorized(issuer);
		const scopes = (Object.keys(SCOPE_NAMES) as McpScope[]).filter((s) => token.scope.includes(SCOPE_NAMES[s]));
		if (!scopes.includes("read")) return unauthorized(issuer);
		return { tenant: props.tenant, scopes, sender: "relay-mcp-" + props.grantId };
	} catch (err) {
		console.error("mcp: OAuth storage unavailable:", err);
		return oauthError(503, "temporarily_unavailable", "OAuth storage unavailable");
	}
}
