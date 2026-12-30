// Relay keys, as the Go relay reads them (relayserver/tokens.go, keys.go,
// rotation.go). Any well-formed key is valid, and its tenant is
// "token-" + sha256(key). relay_keys (D1) records only keys whose life
// changed: a rotated key (with its expiry or revocation), its successor
// (under the tenant it replaced), and paired devices' keys. A key absent
// there is a plain key under its own hash, so validate is one point read.
import { waitUntil } from "cloudflare:workers";
import type { Env } from "./env";

// validKeyShape: a relay key is rw_ and 10 to 512 bytes (Go's len).
export function validKeyShape(key: string): boolean {
	if (!key.startsWith("rw_")) return false;
	const bytes = new TextEncoder().encode(key).length;
	return bytes >= 10 && bytes <= 512;
}

export async function secretHash(value: string): Promise<string> {
	const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(value));
	return [...new Uint8Array(digest)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

// randomID is the Go relay's randomID: prefix + base64url of n random bytes.
export function randomID(prefix: string, bytes: number): string {
	const raw = crypto.getRandomValues(new Uint8Array(bytes));
	return prefix + (raw as unknown as { toBase64(o: object): string }).toBase64({ alphabet: "base64url", omitPadding: true });
}

// headerKey is the key an app or a daemon sends in a header, never the
// cookie (relayserver headerKey): X-API-Key, else a bearer token, its scheme
// in any case (RFC 7235).
export function headerKey(request: Request): string | null {
	const auth = request.headers.get("Authorization") ?? "";
	const key = request.headers.get("X-API-Key") || (auth.slice(0, 7).toLowerCase() === "bearer " ? auth.slice(7).trim() : null);
	return key && validKeyShape(key) ? key : null;
}

// requestKey is the one reader of a client request's key (relayserver
// clientKey): a header key, else the dashboard's rw_token cookie.
export function requestKey(request: Request): string | null {
	return headerKey(request) ?? shaped(cookieKey(request));
}

// sendsHeaderKey reports whether a request carries a key in a header, valid
// or not: such a request is refused, never redirected, and a dial that sends
// one never falls back to the URL's.
export function sendsHeaderKey(request: Request): boolean {
	return !!request.headers.get("Authorization") || !!request.headers.get("X-API-Key");
}

function shaped(key: string | null): string | null {
	return key && validKeyShape(key) ? key : null;
}

// cookieKey reads only the dashboard's rw_token cookie, never a header, as
// the Go relay's cookieKey does for /auth/check, /dashboard and /.
export function cookieKey(request: Request): string | null {
	return cookie(request, "rw_token");
}

function cookie(request: Request, name: string): string | null {
	for (const part of (request.headers.get("Cookie") ?? "").split(";")) {
		const [k, ...v] = part.trim().split("=");
		if (k === name) return v.join("=");
	}
	return null;
}

export const KEY_MINTED = "minted";
export const KEY_SEEN = "seen";
// A paired device's key (#1143): a client of its owner's tenant, never a
// daemon, and never one that rotates the tenant's key or pairs a device.
export const KEY_DEVICE = "device";
export const DEVICE_KEY_ERROR = "a device key cannot do this; use the key of the computer it was paired from";

// A key that validate accepted: the one decision on a key, used by every
// route that reads one (relayserver keyFor), so a caller takes the tenant
// from here, never computes it from the key. ends is when it stops working (epoch ms), a
// rotated key's expiry or revocation; null while it has neither. recorded
// is whether relay_keys has the key's row; keyId is "" when it has none.
export interface APIKey {
	key: string;
	tenant: string;
	hash: string;
	keyId: string;
	recorded: boolean;
	device: boolean;
	ends: number | null;
}

// One relay_keys row. Times are Unix nanoseconds, as the Go relay stores
// them, so a snapshot migrates row for row. D1 reads them back as doubles,
// so they keep about 0.25 µs of precision: far below anything compared.
export interface KeyRow {
	key_hash: string;
	tenant_id: string;
	key_id: string;
	origin: string;
	label: string;
	created_at: number;
	expires_at: number | null;
	revoked_at: number | null;
}

export const KEY_COLUMNS = "key_hash,tenant_id,key_id,origin,label,created_at,expires_at,revoked_at";

export const nanos = (ms: number): number => ms * 1_000_000;
export const millis = (ns: number): number => Math.floor(ns / 1_000_000);

// rowEnds is when a recorded key stops working (epoch ms): its revocation or
// its expiry, whichever comes first.
export function rowEnds(row: KeyRow): number | null {
	const ends = [row.expires_at, row.revoked_at].filter((t): t is number => t !== null);
	return ends.length ? millis(Math.min(...ends)) : null;
}

// validate accepts a well-formed key under its tenant: its own hash's, or
// for a successor or device key the tenant recorded for it. A rotated key
// works until its expiry or revocation, then never again. One D1 read.
// With the request, a refused retired key is logged (relayserver noteRetired).
//
// The read goes to the D1 primary, never a replica or a Sessions read: a
// replica that lags a rotation would take a fresh successor for a plain key
// under the wrong tenant, and would let a revoked key work.
export async function validate(env: Pick<Env, "RELAY_DB">, key: string | null, request?: Request): Promise<APIKey | null> {
	if (!key || !validKeyShape(key)) return null;
	const hash = await secretHash(key);
	const row = await keyRow(env, hash);
	if (!row) return { key, tenant: "token-" + hash, hash, keyId: "", recorded: false, device: false, ends: null };
	const ends = rowEnds(row);
	if (ends !== null && Date.now() >= ends) {
		if (request) noteRetired(request, row);
		return null;
	}
	return { key, tenant: row.tenant_id, hash, keyId: row.key_id, recorded: true, device: row.origin === KEY_DEVICE, ends };
}

// RegistryUnavailable is the one error a key check throws: the registry
// could not be read. The Worker answers it 503 "key registry unavailable"
// wherever it surfaces (index.ts), never 401, so a daemon or app does not
// drop a good key over an outage.
export class RegistryUnavailable extends Error {
	constructor(cause: unknown) {
		super(`key registry unavailable: ${cause}`, { cause });
		this.name = "RegistryUnavailable";
	}
}

async function keyRow(env: Pick<Env, "RELAY_DB">, hash: string): Promise<KeyRow | null> {
	try {
		return await env.RELAY_DB.prepare(`SELECT ${KEY_COLUMNS} FROM relay_keys WHERE key_hash=?`).bind(hash).first<KeyRow>();
	} catch (e) {
		throw new RegistryUnavailable(e);
	}
}

// KeyState is a key's life: when it stops working (epoch ms, or null), and
// whether it was revoked.
export type KeyState = { ends: number | null; revoked: boolean };

// keyStates is the life of each key by hash, the same primary read validate
// makes, in as few reads as D1's 100 bound values allow: the Tenant's sweep
// of the keys its sockets and streams use (lane A). A key with no record is
// absent: a plain key, valid with no end. One failed read fails the whole
// call, chunks already read included: the sweep then ends nothing and tries
// again a minute on (only a tenant with over 100 keys in use has chunks).
export async function keyStates(env: Env, hashes: string[]): Promise<Map<string, KeyState>> {
	const out = new Map<string, KeyState>();
	for (let i = 0; i < hashes.length; i += 100) {
		const chunk = hashes.slice(i, i + 100);
		let rows: KeyRow[];
		try {
			const q = `SELECT ${KEY_COLUMNS} FROM relay_keys WHERE key_hash IN (${chunk.map(() => "?").join(",")})`;
			rows = (await env.RELAY_DB.prepare(q).bind(...chunk).all<KeyRow>()).results;
		} catch (e) {
			throw new RegistryUnavailable(e);
		}
		for (const row of rows) out.set(row.key_hash, { ends: rowEnds(row), revoked: row.revoked_at !== null });
	}
	return out;
}

// A dial with a retired key is the best sign that a key leaked, or that a
// machine was left on the old one (#1087): log it, at most once a minute per
// key in this isolate, naming the key's public id and the caller's network,
// never the key or the path (a legacy tunnel's path holds the key).
const retiredSeen = new Map<string, { at: number; suppressed: number }>();
const RETIRED_LOG_EVERY_MS = 60_000;

function noteRetired(request: Request, row: KeyRow): void {
	const now = Date.now();
	const last = retiredSeen.get(row.key_id);
	if (last && now - last.at < RETIRED_LOG_EVERY_MS) {
		last.suppressed++;
		return;
	}
	if (retiredSeen.size >= 1024) retiredSeen.clear();
	retiredSeen.set(row.key_id, { at: now, suppressed: 0 });
	const how = row.revoked_at !== null && (row.expires_at === null || row.expires_at >= row.revoked_at) ? "a revoked" : "an expired";
	const more = last?.suppressed ? `; refused ${last.suppressed} more times since the last line` : "";
	console.log(`relay: refused ${how} key: key ${row.key_id} of ${row.tenant_id}, on "${request.method}", from ${clientNetwork(request, true)}${more}`);
}

// clientIP is the caller's address as Cloudflare's edge saw it. The Worker
// is the edge, so CF-Connecting-IP is the edge's own: no proxy to trust.
// For abuse limits and a pairing's network, never an identity.
export function clientIP(request: Request): string {
	return request.headers.get("CF-Connecting-IP") ?? "";
}

// clientNetwork is the caller's network: for IPv4 the address itself (a
// limit's bucket) or with logging its /24; for IPv6 its /64, so
// privacy-address rotation stays in one bucket.
export function clientNetwork(request: Request, logging = false): string {
	const raw = clientIP(request);
	// An IPv4-mapped IPv6 address is its IPv4 address (Go's Unmap).
	const ip = raw.toLowerCase().startsWith("::ffff:") && raw.includes(".") ? raw.slice(7) : raw;
	if (!ip.includes(":")) {
		if (!ip) return "an unknown address";
		return logging ? ip.split(".").slice(0, 3).join(".") + ".0/24" : ip;
	}
	return ipv6Groups(ip)?.slice(0, 4).join(":").concat("::/64") ?? "an unknown address";
}

// ipv6Groups expands an IPv6 address into its 8 groups, lowercased, without
// leading zeros; null when it is not one.
export function ipv6Groups(ip: string): string[] | null {
	const [head, tail, extra] = ip.toLowerCase().split("::");
	if (extra !== undefined) return null;
	const left = head ? head.split(":") : [];
	const right = tail ? tail.split(":") : [];
	const missing = 8 - left.length - right.length;
	if (tail === undefined ? missing !== 0 : missing < 1) return null;
	const groups = [...left, ...Array(tail === undefined ? 0 : missing).fill("0"), ...right];
	return groups.every((g) => /^[0-9a-f]{1,4}$/.test(g)) ? groups.map((g) => parseInt(g, 16).toString(16)) : null;
}

// endKey asks the tenant's object to close every socket dialled with the
// key at `at` (4001), since a connected daemon never makes the request
// validate would refuse (lane A's Tenant.endKey). It reports whether the
// first try worked; after a failure it retries in the background (it is
// idempotent, and only ever moves an end earlier), the caller says so in its
// response, and lane A's sweep of the keys a tenant's sockets and streams
// use (keyStates, once a minute) is the backstop.
//
// inline makes all three tries before answering, for a caller that must
// know the end arrived (a key's first rotation, which the sweep does not
// back). Each try is bounded by END_TRY_MS and they run back to back, so the
// three take at most about 9 s, well inside a client's patience. A try
// reported failed may still have armed the end (a timeout, a lost answer):
// the Tenant reads the registry before it cuts (Tenant.keyDue), so an end
// left by an undone rotation cuts nothing.
export async function endKey(env: Env, tenant: string, hash: string, at: number, inline = false): Promise<boolean> {
	const stub = env.TENANT.getByName(tenant) as unknown as { endKey(hash: string, at: number): Promise<void> };
	const attempt = async (n: number): Promise<boolean> => {
		let timer: ReturnType<typeof setTimeout> | undefined;
		try {
			const late = new Promise<never>((_, reject) => {
				timer = setTimeout(() => reject(new Error(`no answer in ${END_TRY_MS} ms`)), END_TRY_MS);
			});
			await Promise.race([stub.endKey(hash, at), late]);
			return true;
		} catch (e) {
			console.error(`relay: could not end key uses for ${shortTenant(tenant)} (try ${n} of 3): ${e}`);
			return false;
		} finally {
			if (timer !== undefined) clearTimeout(timer);
		}
	};
	if (await attempt(1)) return true;
	if (inline) return (await attempt(2)) || (await attempt(3));
	waitUntil((async () => (await attempt(2)) || (await attempt(3)))());
	return false;
}

// END_TRY_MS bounds one endKey try (one Tenant RPC, normally milliseconds).
export const END_TRY_MS = 3_000;

// END_ERROR is a response's note that a key ended in the registry but some
// of its live connections may stay up until the tenant re-checks them.
export const END_ERROR = "the key was ended, but not every live connection using it was cut; they are cut within a minute";

// END_UNDELIVERED is rotation's note when a key's first rotation could
// neither tell its tenant nor be undone: the rotation stands, but the old
// key's connections from before it are no sweep's (Tenant.swept), so no
// minute is promised.
export const END_UNDELIVERED = "the key was rotated, but connections using the old key may stay connected until they reconnect: restart the daemons that use it";

// keysInUse is which of hashes hold a live use (a stream or a connection) in
// the tenant's object: a device's "connected". Lane A's Tenant.keysInUse;
// until it lands, none, and it says so.
export async function keysInUse(env: Env, tenant: string, hashes: string[]): Promise<Set<string>> {
	if (!hashes.length) return new Set();
	const stub = env.TENANT.getByName(tenant) as unknown as { keysInUse(hashes: string[]): Promise<string[]> };
	try {
		return new Set(await stub.keysInUse(hashes));
	} catch (e) {
		console.error(`relay: could not read key uses for ${shortTenant(tenant)}: ${e}`);
		return new Set();
	}
}

export function shortTenant(tenant: string): string {
	return tenant.length > 14 ? tenant.slice(0, 14) + "…" : tenant;
}
