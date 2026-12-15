// Lane B: keys and devices (relayserver rotation.go, pairing.go's devices).
//
//	POST   /api/v1/register              {user_id} → a new key, recorded nowhere
//	POST   /api/v1/keys/rotate           owner key → its successor, same tenant
//	POST   /api/v1/keys/revoke-previous  owner key → ends its tenant's overlaps now
//	GET    /api/v1/devices               owner key → {devices}
//	DELETE /api/v1/devices/{key_id}      owner key, or the device itself
import {
	DEVICE_KEY_ERROR,
	END_ERROR,
	END_UNDELIVERED,
	KEY_COLUMNS,
	KEY_DEVICE,
	KEY_MINTED,
	KEY_SEEN,
	type APIKey,
	endKey,
	headerKey,
	keysInUse,
	millis,
	nanos,
	randomID,
	secretHash,
	shortTenant,
	validate,
} from "../keys";
import { NEW_KEYS, allow } from "../limiter";
import type { Env } from "../env";
import { revokeTenantGrants } from "../oauth/revoke";
import { dropKeyBindings } from "../push/store";
import { toTenant } from "../tunnel/ops";
import { goError, goJSON, rfc3339 } from "../wire";
import { isObject, pathSegment, readJSON, sorted } from "./http";

// The Go relay's keyOverlap: how long a rotated key keeps working beside its
// successor when the rotation names no overlap, and the longest it may name.
const KEY_OVERLAP_S = 24 * 60 * 60;

// clientKey is a valid header key, or the 401 the Go relay answers. A
// registry outage throws RegistryUnavailable, which the Worker answers 503.
export async function clientKey(env: Env, request: Request): Promise<APIKey | Response> {
	const raw = headerKey(request);
	return (raw === null ? null : await validate(env, raw, request)) ?? goError(401, "Invalid API key");
}

// ownerKey is a header key that may manage keys and pairing: not a device's.
export async function ownerKey(env: Env, request: Request): Promise<APIKey | Response> {
	const key = await clientKey(env, request);
	if (!(key instanceof Response) && key.device) return goError(403, DEVICE_KEY_ERROR);
	return key;
}

export async function register(request: Request): Promise<Response> {
	const body = await readJSON(request);
	const userID = isObject(body) ? body?.user_id : undefined;
	if (typeof userID !== "string" || !userID.trim()) return goError(400, "user_id is required");
	// Bearer capability: the whole secret is the namespace. The caller's
	// user_id never chooses one.
	const key = randomID("rw_", 24);
	return goJSON(200, { api_key: key, user_id: "token-" + (await secretHash(key)) });
}

// rotate mints a successor under the caller's tenant and sets the caller to
// expire after the overlap. Unless keep_shares, the tenant's shares (and,
// with lane C, its OAuth grants) are revoked once the successor is stored.
// The response carries the successor once; a revocation that fails after
// the rotation is reported beside it, never instead of it.
export async function rotate(request: Request, env: Env): Promise<Response> {
	const caller = await ownerKey(env, request);
	if (caller instanceof Response) return caller;
	// No body is the defaults, as a Go request with ContentLength 0.
	const body = request.body === null || request.headers.get("Content-Length") === "0" ? null : await readJSON(request);
	const req = isObject(body) ? (body ?? {}) : undefined;
	if (
		!req ||
		!optional(req.keep_shares, "boolean") ||
		!optional(req.revoke_devices, "boolean") ||
		!(req.overlap_seconds == null || Number.isInteger(req.overlap_seconds))
	) {
		return goError(400, "invalid body");
	}
	const overlap = req.overlap_seconds == null ? KEY_OVERLAP_S : (req.overlap_seconds as number);
	if (overlap < 1 || overlap > KEY_OVERLAP_S) return goError(400, `overlap_seconds must be 1 to ${KEY_OVERLAP_S}`);
	if (caller.ends !== null) return goError(409, KEY_ROTATED);

	const now = Date.now();
	const expires = now + overlap * 1000;
	const next = randomID("rw_", 24);
	const nextHash = await secretHash(next);
	let oldKeyID: string;
	try {
		if (!(await allow(env, request, NEW_KEYS))) return goError(429, "too many new keys from this client; try again in a minute");
		// One transaction. The caller is recorded first (a plain key has no
		// row); the successor is inserted only while the caller is unrotated,
		// so of two rotations at once exactly one mints a successor.
		const live = "key_hash=? AND expires_at IS NULL AND revoked_at IS NULL";
		const [, minted, , old] = await env.RELAY_DB.batch([
			env.RELAY_DB.prepare(`INSERT INTO relay_keys(${KEY_COLUMNS}) VALUES(?,?,?,?,'',?,NULL,NULL) ON CONFLICT(key_hash) DO NOTHING`).bind(
				caller.hash,
				caller.tenant,
				randomID("key_", 12),
				KEY_SEEN,
				nanos(now),
			),
			env.RELAY_DB.prepare(`INSERT INTO relay_keys(${KEY_COLUMNS}) SELECT ?, tenant_id, ?, ?, '', ?, NULL, NULL FROM relay_keys WHERE ${live}`).bind(
				nextHash,
				randomID("key_", 12),
				KEY_MINTED,
				nanos(now),
				caller.hash,
			),
			env.RELAY_DB.prepare(`UPDATE relay_keys SET expires_at=? WHERE ${live}`).bind(nanos(expires), caller.hash),
			env.RELAY_DB.prepare("SELECT key_id FROM relay_keys WHERE key_hash=?").bind(caller.hash),
		]);
		if (!minted.meta.changes) return goError(409, KEY_ROTATED); // rotated since it was validated
		oldKeyID = (old.results[0] as { key_id: string }).key_id;
	} catch (e) {
		console.error(`relay: key rotation: ${e}`);
		return goError(503, "key registry unavailable; the key was not rotated");
	}
	// A key that had no row (its first rotation) was dialled unrecorded: its
	// connections are no sweep's until this end reaches the tenant
	// (Tenant.swept). So the end is delivered before the rotation answers,
	// or the rotation is undone and refused, and the caller retries. The
	// undo removes exactly the rows this request wrote, before anything that
	// cannot be undone (devices, shares). Should the undo fail too, the
	// rotation stands (a 503 would withhold the successor of a key that now
	// expires) and says plainly that its old connections may stay.
	let ended = await endKey(env, caller.tenant, caller.hash, expires, !caller.recorded);
	let endError = END_ERROR;
	if (!ended && !caller.recorded) {
		try {
			await env.RELAY_DB.batch([
				env.RELAY_DB.prepare("DELETE FROM relay_keys WHERE key_hash=?").bind(nextHash),
				env.RELAY_DB.prepare("DELETE FROM relay_keys WHERE key_hash=? AND tenant_id=? AND origin=? AND expires_at=?").bind(caller.hash, caller.tenant, KEY_SEEN, nanos(expires)),
			]);
			console.error(`relay: key rotation for ${shortTenant(caller.tenant)}: its end could not reach the tenant, so the rotation was undone`);
			return goError(503, "key registry unavailable; the key was not rotated");
		} catch (e) {
			console.error(`relay: key rotation for ${shortTenant(caller.tenant)}: its end could not reach the tenant, and undoing it failed, so it stands: ${e}`);
			ended = await endKey(env, caller.tenant, caller.hash, expires); // and its background retries
			endError = END_UNDELIVERED;
		}
	}
	console.log(`relay: key ${oldKeyID} rotated for ${caller.tenant}; it expires ${rfc3339(expires)}`);

	const out: Record<string, unknown> = { api_key: next, previous_expires_at: rfc3339(expires), shares_revoked: 0, grants_revoked: 0, devices_revoked: 0 };
	if (req.revoke_devices) {
		try {
			const { revoked } = await revokeDevices(env, caller.tenant, "");
			out.devices_revoked = revoked.length;
			if (!(await endDevices(env, revoked))) out.end_error = END_ERROR;
		} catch (e) {
			console.error(`relay: key rotation: revoking devices for ${shortTenant(caller.tenant)}: ${e}`);
			out.device_revoke_error = "the key was rotated, but not every paired device was revoked: run `repowire relay devices` to see which remain";
		}
	}
	// The paired devices that still work: a rotation leaves them unless asked.
	out.devices = await deviceViews(env, caller.tenant).catch(() => []);
	if (!req.keep_shares) {
		try {
			const shares = await env.RELAY_DB.prepare("DELETE FROM relay_shares WHERE user_id=?").bind(caller.tenant).run();
			out.shares_revoked = shares.meta.changes;
			// OAuth grants (lane C): refused in /mcp at once, then cleared.
			out.grants_revoked = await revokeTenantGrants(env, caller.tenant);
		} catch (e) {
			console.error(`relay: key rotation: revoking shares and grants for ${caller.tenant}: ${e}`);
			out.revoke_error = "the key was rotated, but its shares and OAuth grants were not all revoked: rotate the new key to revoke them";
		}
	}
	if (!ended) out.end_error = endError;
	return goJSON(200, sorted(out));
}

export const KEY_ROTATED = "this key was rotated; use its successor";

function optional(value: unknown, type: string): boolean {
	return value == null || typeof value === type;
}

// revokePrevious ends the overlap of every key of the caller's tenant that
// was rotated and still works (`rotate-key --now`, once the daemon saved its
// successor), and cuts what still uses them.
export async function revokePrevious(request: Request, env: Env): Promise<Response> {
	const caller = await ownerKey(env, request);
	if (caller instanceof Response) return caller;
	if (caller.ends !== null) return goError(409, KEY_ROTATED);
	const now = Date.now();
	let revoked: { key_hash: string; key_id: string }[];
	try {
		const res = await env.RELAY_DB.prepare(
			"UPDATE relay_keys SET revoked_at=? WHERE tenant_id=? AND key_hash<>? AND revoked_at IS NULL AND expires_at IS NOT NULL AND expires_at>? RETURNING key_hash,key_id",
		)
			.bind(nanos(now), caller.tenant, caller.hash, nanos(now))
			.all<{ key_hash: string; key_id: string }>();
		revoked = res.results;
	} catch (e) {
		console.error(`relay: key revocation: ${e}`);
		return goError(503, "key registry unavailable");
	}
	let ended = true;
	for (const rec of revoked) {
		ended = (await endKey(env, caller.tenant, rec.key_hash, now)) && ended;
		console.log(`relay: key ${rec.key_id} revoked for ${caller.tenant}`);
	}
	return goJSON(200, ended ? { revoked: revoked.length } : { end_error: END_ERROR, revoked: revoked.length });
}

interface DeviceRow {
	key_hash: string;
	key_id: string;
	label: string;
	created_at: number;
	tenant_id: string;
}

// deviceViews is the tenant's live device keys as their owner sees them.
export async function deviceViews(env: Env, tenant: string): Promise<{ key_id: string; label: string; created_at: string; connected: boolean }[]> {
	const { results } = await env.RELAY_DB.prepare(
		"SELECT key_hash,key_id,label,created_at,tenant_id FROM relay_keys WHERE tenant_id=? AND origin=? AND revoked_at IS NULL ORDER BY created_at",
	)
		.bind(tenant, KEY_DEVICE)
		.all<DeviceRow>();
	const inUse = await keysInUse(
		env,
		tenant,
		results.map((r) => r.key_hash),
	);
	return results.map((r) => ({ key_id: r.key_id, label: r.label, created_at: rfc3339(millis(r.created_at)), connected: inUse.has(r.key_hash) }));
}

// revokeDevices revokes the tenant's live device keys whose key_id is keyID,
// or all of them when keyID is "", and drops the push tokens they bound, in
// one transaction. It returns those it revoked and how many tokens it dropped.
export async function revokeDevices(env: Env, tenant: string, keyID: string): Promise<{ revoked: DeviceRow[]; dropped: number }> {
	const db = env.RELAY_DB;
	const which = `tenant_id=? AND origin='${KEY_DEVICE}' AND revoked_at IS NULL AND (?='' OR key_id=?)`;
	const [dropped, revoked] = await db.batch([
		dropKeyBindings(db, `SELECT key_hash FROM relay_keys WHERE ${which}`, tenant, keyID, keyID),
		db.prepare(`UPDATE relay_keys SET revoked_at=? WHERE ${which} RETURNING key_hash,key_id,label,created_at,tenant_id`).bind(nanos(Date.now()), tenant, keyID, keyID),
	]);
	return { revoked: revoked.results as unknown as DeviceRow[], dropped: dropped.meta.changes };
}

// endDevices cuts what each revoked device key still holds: its streams.
// It reports whether every end reached the tenant.
export async function endDevices(env: Env, revoked: DeviceRow[]): Promise<boolean> {
	const now = Date.now();
	let ended = true;
	for (const rec of revoked) {
		ended = (await endKey(env, rec.tenant_id, rec.key_hash, now)) && ended;
		console.log(`relay: device key ${rec.key_id} (${JSON.stringify(rec.label)}) revoked for ${shortTenant(rec.tenant_id)}`);
	}
	return ended;
}

export async function listDevices(request: Request, env: Env): Promise<Response> {
	const key = await ownerKey(env, request);
	if (key instanceof Response) return key;
	try {
		return goJSON(200, { devices: await deviceViews(env, key.tenant) });
	} catch (e) {
		console.error(`relay: devices: ${e}`);
		return goError(503, "key registry unavailable");
	}
}

// revokeDevice is the owner revoking a device, or a device signing itself
// out; a device may not revoke another.
export async function revokeDevice(request: Request, env: Env, url: URL): Promise<Response> {
	const key = await clientKey(env, request);
	if (key instanceof Response) return key;
	const id = pathSegment(url, 4);
	if (id === null) return goError(404, "no such device");
	if (key.device && key.keyId !== id) return goError(403, DEVICE_KEY_ERROR);
	let revoked: DeviceRow[];
	let dropped: number;
	try {
		({ revoked, dropped } = await revokeDevices(env, key.tenant, id));
	} catch (e) {
		console.error(`relay: device revocation: ${e}`);
		return goError(503, "key registry unavailable");
	}
	if (!revoked.length) return goError(404, "no such device");
	const ended = await endDevices(env, revoked);
	return goJSON(200, sorted({ push_tokens_dropped: dropped, revoked: revoked.length, ...(ended ? {} : { end_error: END_ERROR }) }));
}

// legacyTunnel is /d/{token}/{path...} (relayserver legacyTunnel): old
// clients that carry the key in the path. The key is checked as any other
// (a retired one refused and logged), and the rest of the path, with the
// query, goes to the owner's daemon as lane A tunnels every request.
export async function legacyTunnel(request: Request, env: Env, url: URL): Promise<Response> {
	const m = /^\/d\/([^/]+)\/(.*)$/.exec(url.pathname);
	if (!m) return new Response("404 page not found\n", { status: 404, headers: { "Content-Type": "text/plain; charset=utf-8", "X-Content-Type-Options": "nosniff" } });
	let token: string;
	try {
		token = decodeURIComponent(m[1]);
	} catch {
		return goError(401, "Invalid API key");
	}
	const valid = await validate(env, token, request); // an outage is the front door's 503
	if (!valid) return goError(401, "Invalid API key");
	const target = new URL(url);
	target.pathname = "/" + m[2];
	return toTenant(env, new Request(target, request), valid);
}
