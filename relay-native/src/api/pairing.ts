// Lane B: device pairing (relayserver pairing.go, #1143). The owner's daemon
// asks for a one-time code; a phone claims it; the owner approves that claim
// on the computer; then the phone collects a key of its own, minted under
// the owner's tenant. Without the owner's approval a claim gets nothing.
//
//	POST /api/v1/pair                        owner key → {pair_id, code, expires_at}
//	POST /api/v1/pair/claim                  no key: {code, device_name} → {claim_secret, expires_at}
//	GET  /api/v1/pair/{pair_id}?state=&wait=  owner key: the pairing, once its state is not state
//	POST /api/v1/pair/{pair_id}/approve      owner key: {approve} → the pairing
//	POST /api/v1/pair/collect                no key: {claim_secret, wait} → {state, api_key?, key_id?}
//
// A pairing is open, claimed, approved, then collected; or denied, cancelled
// (a newer code replaced it) or expired. It ends PAIR_TTL after its code was
// issued, whatever state it reached. D1 holds it; a Bell per pairing wakes
// its long-polls. Every state change is one conditional UPDATE, so two
// requests at once cannot both move it (Go's pairs.mu).
import { KEY_COLUMNS, KEY_DEVICE, clientIP, ipv6Groups, millis, nanos, randomID, secretHash, shortTenant } from "../keys";
import { PAIR_CLAIMS, PAIR_CODES, allow, allowFor } from "../limiter";
import type { Count } from "./bell";
import type { Env } from "../env";
import { goError, goJSON, rfc3339 } from "../wire";
import { isObject, pathSegment, readJSON, sorted } from "./http";
import { ownerKey } from "./keys";

const PAIR_TTL_MS = 5 * 60_000;
const PAIR_WAIT_CAP_MS = 60_000;
const PAIR_KEEP_MS = 24 * 60 * 60_000; // an ended pairing's row stays this long, for its logs
const MAX_DEVICES_PER_TENANT = 20;

const OPEN = "open";
const CLAIMED = "claimed";
const APPROVED = "approved";
const COLLECTED = "collected";
const DENIED = "denied";
const CANCELLED = "cancelled";
const EXPIRED = "expired";

const UNFINISHED = `('${OPEN}','${CLAIMED}','${APPROVED}')`;

interface Pairing {
	pair_id: string;
	tenant_id: string;
	state: string;
	created_at: number;
	expires_at: number;
	device_name: string;
	claim_ip: string;
	key_id: string;
	owner_ip: string;
}

const PAIR_COLUMNS = "pair_id,tenant_id,state,created_at,expires_at,device_name,claim_ip,key_id,owner_ip";

// PairError is a refusal with its status, as writePairError maps them.
class PairError extends Error {
	constructor(
		readonly status: number,
		detail: string,
	) {
		super(detail);
	}
}

const UNKNOWN = () => new PairError(404, "that code is not valid, or it has expired");
const GONE = () => new PairError(410, "this pairing has ended");
const NOT_WAITING = () => new PairError(409, "this pairing is not waiting for that");
const TOO_MANY_DEVICES = () => new PairError(409, "this account has the most paired devices it can; revoke one with `repowire relay devices revoke`");

function pairError(e: unknown): Response {
	if (e instanceof PairError) return goError(e.status, e.message);
	console.error(`relay: pairing: ${e}`);
	return goError(503, "pairing store unavailable");
}

// live is the state as of now: an unfinished pairing past its end expired.
function live(p: Pairing, now = Date.now()): string {
	return [OPEN, CLAIMED, APPROVED].includes(p.state) && now >= millis(p.expires_at) ? EXPIRED : p.state;
}

// The code is 10 symbols of Crockford's base32 (no I, L, O or U to misread),
// 50 bits, shown as XXXXX-XXXXX.
const CODE_ALPHABET = "0123456789ABCDEFGHJKMNPQRSTVWXYZ";

function newPairCode(): string {
	const raw = crypto.getRandomValues(new Uint8Array(10));
	const symbols = [...raw].map((b) => CODE_ALPHABET[b % 32]); // 256 is a multiple of 32: unbiased
	return symbols.slice(0, 5).join("") + "-" + symbols.slice(5).join("");
}

// normalCode is a typed code as stored: case, dashes and spaces ignored, and
// the letters Crockford reads as digits read as them.
function normalCode(code: string): string {
	return code.trim().toUpperCase().replace(/[- ]/g, "").replace(/O/g, "0").replace(/[IL]/g, "1");
}

// sameNetwork reports whether a claim came from where the owner paired from:
// the same IPv4 address (one home behind its NAT), or the same IPv6 /64.
function sameNetwork(owner: string, claim: string): boolean {
	const v4 = /^\d{1,3}(\.\d{1,3}){3}$/;
	const unmap = (ip: string) => (ip.toLowerCase().startsWith("::ffff:") && ip.includes(".") ? ip.slice(7) : ip);
	const [a, b] = [unmap(owner.trim()), unmap(claim.trim())];
	if (v4.test(a) || v4.test(b)) return v4.test(a) && a === b;
	const [ga, gb] = [ipv6Groups(a), ipv6Groups(b)];
	return !!ga && !!gb && ga.slice(0, 4).join(":") === gb.slice(0, 4).join(":");
}

function pairView(p: Pairing): Record<string, unknown> {
	const out: Record<string, unknown> = { pair_id: p.pair_id, state: live(p), expires_at: rfc3339(millis(p.expires_at)) };
	if (p.device_name) {
		out.device_name = p.device_name;
		out.claim_ip = p.claim_ip;
		out.same_network = sameNetwork(p.owner_ip, p.claim_ip);
	}
	if (p.key_id) out.key_id = p.key_id;
	return out;
}

function bell(env: Env, id: string) {
	return env.BELL.getByName(id);
}

// ring wakes the pairings' long-polls, after their change committed. It is
// best effort: a bell that fails must not turn a committed change into an
// error (a collect would lose its key), and a waiter it missed still
// returns at its own deadline.
async function ring(env: Env, ids: string[]): Promise<void> {
	await Promise.all(
		ids.map((id) =>
			bell(env, id)
				.ring()
				.catch((e: unknown) => console.error(`relay: pairing ${id}: bell: ${e}`)),
		),
	);
}

// waitPairing returns read's pairing once its state is not seen, it ends, or
// waitMs passes. A change rings the pairing's bell; nothing polls.
//
// An ended pairing never changes again, so a wait on its state needs no
// bell: the Worker sleeps to the deadline, as Go's wait would, and no object
// stays awake for it. A bell that fails ends the wait with the pairing as it
// is, as Go's wait returns the current pairing when it ends.
async function waitPairing(env: Env, waitMs: number, seen: string, read: () => Promise<Pairing>): Promise<Pairing> {
	const deadline = Date.now() + Math.min(waitMs, PAIR_WAIT_CAP_MS);
	for (;;) {
		let p = await read();
		if (seen === "") return p;
		if (![OPEN, CLAIMED, APPROVED].includes(live(p))) {
			if (live(p) === seen && Date.now() < deadline) await scheduler.wait(deadline - Date.now());
			return p;
		}
		const b = bell(env, p.pair_id);
		let count: Count;
		try {
			count = await b.count();
		} catch (e) {
			console.error(`relay: pairing ${p.pair_id}: bell: ${e}`);
			return p;
		}
		// Read again after counting: a change between the two reads has
		// already moved the count, so the wait below returns at once.
		p = await read();
		const now = Date.now();
		const state = live(p, now);
		if (state !== seen || now >= deadline) return p;
		const until = [OPEN, CLAIMED, APPROVED].includes(state) ? Math.min(deadline, millis(p.expires_at)) : deadline;
		try {
			await b.wait(count, until - now);
		} catch (e) {
			console.error(`relay: pairing ${p.pair_id}: bell: ${e}`);
			return read();
		}
	}
}

async function ownPairing(env: Env, tenant: string, id: string): Promise<Pairing> {
	const p = await env.RELAY_DB.prepare(`SELECT ${PAIR_COLUMNS} FROM relay_pairings WHERE pair_id=? AND tenant_id=?`).bind(id, tenant).first<Pairing>();
	if (!p) throw UNKNOWN();
	return p;
}

async function pairingByClaim(env: Env, secret: string): Promise<Pairing> {
	if (!secret.startsWith("pc_")) throw UNKNOWN();
	const p = await env.RELAY_DB.prepare(`SELECT ${PAIR_COLUMNS} FROM relay_pairings WHERE claim_hash=?`).bind(await secretHash(secret)).first<Pairing>();
	if (!p) throw UNKNOWN();
	return p;
}

const LIVE_DEVICES = `(SELECT count(*) FROM relay_keys WHERE tenant_id=? AND origin='${KEY_DEVICE}' AND revoked_at IS NULL)`;

// createPairing issues the tenant's one live code; an unfinished earlier one
// is cancelled. Rows that ended long ago are dropped here, on the next pair,
// not by a timer.
export async function createPairing(request: Request, env: Env): Promise<Response> {
	const key = await ownerKey(env, request);
	if (key instanceof Response) return key;
	// Each code opens a pairing row and its bell. Go has no limit here; keys
	// are free, so native bounds codes per tenant (10, then one every 6 s),
	// far above an owner pairing a phone.
	try {
		if (!(await allowFor(env, `tenant:${key.tenant}`, PAIR_CODES))) return goError(429, "too many pairing codes; wait a minute");
	} catch (e) {
		return pairError(e);
	}
	const now = Date.now();
	const code = newPairCode();
	const p: Pairing = {
		pair_id: randomID("pair_", 12),
		tenant_id: key.tenant,
		state: OPEN,
		created_at: nanos(now),
		expires_at: nanos(now + PAIR_TTL_MS),
		device_name: "",
		claim_ip: "",
		key_id: "",
		owner_ip: clientIP(request),
	};
	try {
		const db = env.RELAY_DB;
		const [, cancelled] = await db.batch([
			db.prepare("DELETE FROM relay_pairings WHERE expires_at < ?").bind(nanos(now - PAIR_KEEP_MS)),
			db.prepare(`UPDATE relay_pairings SET state='${CANCELLED}' WHERE tenant_id=? AND state IN ${UNFINISHED} RETURNING pair_id`).bind(key.tenant),
			db
				.prepare("INSERT INTO relay_pairings(pair_id,tenant_id,code_hash,state,created_at,expires_at,owner_ip) VALUES(?,?,?,?,?,?,?)")
				.bind(p.pair_id, p.tenant_id, await secretHash(normalCode(code)), p.state, p.created_at, p.expires_at, p.owner_ip),
		]);
		await ring(
			env,
			(cancelled.results as { pair_id: string }[]).map((r) => r.pair_id),
		);
	} catch (e) {
		return pairError(e);
	}
	console.log(`relay: pairing ${p.pair_id} opened for ${shortTenant(key.tenant)}`);
	return goJSON(200, sorted({ ...pairView(p), code }));
}

// claimPairing gives an open code to one device, once: a used, ended or
// unknown code is refused alike. It returns the secret the device collects
// its key with.
export async function claimPairing(request: Request, env: Env): Promise<Response> {
	try {
		if (!(await allow(env, request, PAIR_CLAIMS))) return goError(429, "too many pairing attempts; wait a minute");
	} catch (e) {
		return pairError(e);
	}
	const body = await readJSON(request);
	const req = isObject(body) ? (body ?? {}) : null;
	if (!req || typeof req.code !== "string" || !req.code || !(req.device_name == null || typeof req.device_name === "string")) {
		return goError(400, "code is required");
	}
	const name = [...(((req.device_name as string | null) ?? "").trim() || "a device")].slice(0, 64).join("");
	const secret = randomID("pc_", 24);
	let p: Pairing | null;
	try {
		p = await env.RELAY_DB.prepare(
			`UPDATE relay_pairings SET state='${CLAIMED}', device_name=?, claim_ip=?, claim_hash=? WHERE code_hash=? AND state='${OPEN}' AND expires_at>? RETURNING ${PAIR_COLUMNS}`,
		)
			.bind(name, clientIP(request), await secretHash(secret), await secretHash(normalCode(req.code)), nanos(Date.now()))
			.first<Pairing>();
		if (!p) throw UNKNOWN();
		await ring(env, [p.pair_id]);
	} catch (e) {
		return pairError(e);
	}
	console.log(`relay: pairing ${p.pair_id} claimed by ${JSON.stringify(name)}`);
	return goJSON(200, { claim_secret: secret, expires_at: rfc3339(millis(p.expires_at)), state: p.state });
}

// waitParam is Go's strconv.Atoi of ?wait=, in ms: a bad or negative value
// is no wait.
function waitParam(raw: string | null): number {
	const n = /^[+-]?\d{1,18}$/.test(raw ?? "") ? Number(raw) : 0; // past int64, Atoi errs
	return n > 0 ? n * 1000 : 0;
}

export async function readPairing(request: Request, env: Env, url: URL): Promise<Response> {
	const key = await ownerKey(env, request);
	if (key instanceof Response) return key;
	const id = pathSegment(url, 4);
	if (id === null) return pairError(UNKNOWN());
	try {
		const p = await waitPairing(env, waitParam(url.searchParams.get("wait")), url.searchParams.get("state") ?? "", () => ownPairing(env, key.tenant, id));
		return goJSON(200, sorted(pairView(p)));
	} catch (e) {
		return pairError(e);
	}
}

// approvePairing is the owner's answer to a claim.
export async function approvePairing(request: Request, env: Env, url: URL): Promise<Response> {
	const key = await ownerKey(env, request);
	if (key instanceof Response) return key;
	const body = await readJSON(request);
	const req = isObject(body) ? (body ?? {}) : null;
	if (!req || !(req.approve == null || typeof req.approve === "boolean")) return goError(400, "invalid body");
	const id = pathSegment(url, 4);
	if (id === null) return pairError(UNKNOWN());
	try {
		let p = await ownPairing(env, key.tenant, id);
		const state = live(p);
		if ([EXPIRED, CANCELLED, DENIED, COLLECTED].includes(state)) throw GONE();
		if (state !== CLAIMED) throw NOT_WAITING();
		const next = req.approve ? APPROVED : DENIED;
		// Approval waits on a free device slot; both checks hold at the write.
		const slot = req.approve ? ` AND ${LIVE_DEVICES} < ${MAX_DEVICES_PER_TENANT}` : "";
		const binds: unknown[] = [next, id, nanos(Date.now())];
		if (req.approve) binds.push(key.tenant);
		const moved = await env.RELAY_DB.prepare(`UPDATE relay_pairings SET state=? WHERE pair_id=? AND state='${CLAIMED}' AND expires_at>?${slot} RETURNING ${PAIR_COLUMNS}`)
			.bind(...binds)
			.first<Pairing>();
		if (!moved) {
			// Moved, or ended, since it was read; or no device slot is free.
			p = await ownPairing(env, key.tenant, id);
			if (live(p) !== CLAIMED) throw [EXPIRED, CANCELLED, DENIED, COLLECTED].includes(live(p)) ? GONE() : NOT_WAITING();
			throw TOO_MANY_DEVICES();
		}
		await ring(env, [id]);
		console.log(`relay: pairing ${id} ${next} by ${shortTenant(key.tenant)}`);
		return goJSON(200, sorted(pairView(moved)));
	} catch (e) {
		return pairError(e);
	}
}

// collectPairing answers the claiming device: still waiting (claimed), its
// key once approved (minted here, under the owner's tenant, handed out once;
// only its hash is kept), or 410 with how it ended.
export async function collectPairing(request: Request, env: Env): Promise<Response> {
	const body = await readJSON(request);
	const req = isObject(body) ? (body ?? {}) : null;
	if (!req || typeof req.claim_secret !== "string" || !req.claim_secret || !(req.wait == null || Number.isSafeInteger(req.wait))) {
		return goError(400, "claim_secret is required");
	}
	const secret = req.claim_secret;
	try {
		let p = await waitPairing(env, Math.max((req.wait as number | null) ?? 0, 0) * 1000, CLAIMED, () => pairingByClaim(env, secret));
		if (live(p) === APPROVED) {
			const raw = randomID("rw_", 24);
			const keyID = randomID("key_", 12);
			const now = Date.now();
			const db = env.RELAY_DB;
			const approved = `SELECT 1 FROM relay_pairings WHERE pair_id=? AND state='${APPROVED}' AND expires_at>?`;
			const [minted] = await db.batch([
				db
					.prepare(
						`INSERT INTO relay_keys(${KEY_COLUMNS}) SELECT ?,?,?,'${KEY_DEVICE}',?,?,NULL,NULL WHERE EXISTS(${approved}) AND ${LIVE_DEVICES} < ${MAX_DEVICES_PER_TENANT}`,
					)
					.bind(await secretHash(raw), p.tenant_id, keyID, p.device_name, nanos(now), p.pair_id, nanos(now), p.tenant_id),
				db
					.prepare(`UPDATE relay_pairings SET state='${COLLECTED}', key_id=? WHERE pair_id=? AND state='${APPROVED}' AND EXISTS(SELECT 1 FROM relay_keys WHERE key_id=?)`)
					.bind(keyID, p.pair_id, keyID),
			]);
			if (minted.meta.changes) {
				await ring(env, [p.pair_id]);
				console.log(`relay: pairing ${p.pair_id} collected: device key ${keyID} for ${shortTenant(p.tenant_id)}`);
				return goJSON(200, { api_key: raw, key_id: keyID, state: COLLECTED });
			}
			p = await pairingByClaim(env, secret);
			if (live(p) === APPROVED) throw TOO_MANY_DEVICES();
		}
		const state = live(p);
		if (state === CLAIMED) return goJSON(200, { expires_at: rfc3339(millis(p.expires_at)), state });
		return goJSON(410, { detail: GONE().message, state });
	} catch (e) {
		return pairError(e);
	}
}
