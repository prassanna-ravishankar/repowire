// Lane B: share links (relayserver tokens.go shares, server.go share routes).
// A share lets a guest watch one peer's events, and with "rw" send it a
// message, without a key. D1 holds the links: every create and revoke commits
// before it succeeds, and every lookup reads the table, so a revoked link
// cannot come back. An expired link is dropped by the request that finds it.
//
//	POST   /api/v1/share             header key: {peer_name, peer_id?, machine?, permissions?, ttl_secs?}
//	GET    /api/v1/share             header key → the tenant's live shares
//	DELETE /api/v1/share/{share_id}  header key, the share's owner
//	GET    /s/{share_id}             the viewer page
//	GET    /s/{share_id}/stream      the shared peer's events (SSE), filtered
//	POST   /s/{share_id}/ask         rw only: {text} → the peer, from "guest"
import type { Env } from "../env";
import { millis, nanos, randomID } from "../keys";
import { goError, goJSON, rfc3339Nano } from "../wire";
import { escapeHTML, isObject, pathSegment, readJSON } from "./http";
import { clientKey } from "./keys";
import { anyDaemon, shareAsk as askOwner, shareStream as streamOwner, shareTarget } from "./share_tenant";

// A share made without a TTL lasts 30 days (#666: one used to last until
// revoked, so the list only grew).
const DEFAULT_SHARE_TTL_S = 30 * 24 * 60 * 60;
// Native bounds what one tenant can store (an intentional difference: Go has
// neither cap). Any well-formed key is a tenant, so without them an invented
// key with a dialled socket could add rows without end.
const MAX_SHARE_TTL_S = DEFAULT_SHARE_TTL_S;
const MAX_LIVE_SHARES = 100;

export interface Share {
	share_id: string;
	user_id: string;
	peer_name: string;
	peer_id: string;
	permissions: string;
	created_at: number;
	expires_at: number | null;
	machine: string;
}

const SHARE_COLUMNS = "share_id,user_id,peer_name,peer_id,machine,permissions,created_at,expires_at";

// shareView is the ShareToken JSON, in its struct's field order.
function shareView(s: Share): Record<string, unknown> {
	return {
		share_id: s.share_id,
		peer_name: s.peer_name,
		...(s.peer_id ? { peer_id: s.peer_id } : {}),
		permissions: s.permissions,
		...(s.machine ? { machine: s.machine } : {}),
		created_at: rfc3339Nano(millis(s.created_at)),
		expires_at: s.expires_at === null ? null : rfc3339Nano(millis(s.expires_at)),
	};
}

const expired = (s: Share, now = Date.now()) => s.expires_at !== null && now >= millis(s.expires_at);

// share looks a link up; an expired one is dropped and reported absent.
// A store failure throws: callers answer 503, never "not found".
export async function share(env: Env, id: string): Promise<Share | null> {
	const s = await env.RELAY_DB.prepare(`SELECT ${SHARE_COLUMNS} FROM relay_shares WHERE share_id=?`).bind(id).first<Share>();
	if (s && expired(s)) {
		await env.RELAY_DB.prepare("DELETE FROM relay_shares WHERE share_id=?").bind(id).run();
		return null;
	}
	return s;
}

// address is how the relay names the shared peer to the daemon: its peer_id
// when known, else the name the share was made with.
const address = (s: Share) => s.peer_id || s.peer_name;

export async function createShare(request: Request, env: Env): Promise<Response> {
	const key = await clientKey(env, request);
	if (key instanceof Response) return key;
	const body = await readJSON(request);
	const req = isObject(body) ? (body ?? {}) : null;
	const strings = ["peer_name", "peer_id", "machine", "permissions"].every((f) => req?.[f] == null || typeof req[f] === "string");
	if (!req || !strings || !(req.ttl_secs == null || Number.isInteger(req.ttl_secs)) || typeof req.peer_name !== "string" || !req.peer_name.trim()) {
		return goError(400, "peer_name is required");
	}
	const permissions = (req.permissions as string | null) || "ro";
	if (permissions !== "ro" && permissions !== "rw") return goError(400, "permissions must be 'ro' or 'rw'");
	if (req.ttl_secs != null && (req.ttl_secs as number) <= 0) return goError(400, "ttl_secs must be a positive integer");
	if (req.ttl_secs != null && (req.ttl_secs as number) > MAX_SHARE_TTL_S) return goError(400, `ttl_secs must be at most ${MAX_SHARE_TTL_S} (30 days)`);
	const ttl = (req.ttl_secs as number | null) ?? DEFAULT_SHARE_TTL_S;
	if (!(await anyDaemon(env, key.tenant))) return goError(502, "No daemon connected");
	const now = Date.now();
	const s: Share = {
		share_id: randomID("sh_", 12),
		user_id: key.tenant,
		peer_name: req.peer_name,
		peer_id: ((req.peer_id as string | null) ?? "").trim(),
		machine: ((req.machine as string | null) ?? "").trim(),
		permissions,
		created_at: nanos(now),
		expires_at: nanos(now + ttl * 1000),
	};
	// The cap is counted in the INSERT itself, so concurrent creates cannot
	// pass it together.
	let added: number;
	try {
		const live = "SELECT count(*) FROM relay_shares WHERE user_id=? AND (expires_at IS NULL OR expires_at>?)";
		const r = await env.RELAY_DB.prepare(`INSERT INTO relay_shares(${SHARE_COLUMNS}) SELECT ?,?,?,?,?,?,?,? WHERE (${live}) < ${MAX_LIVE_SHARES}`)
			.bind(s.share_id, s.user_id, s.peer_name, s.peer_id, s.machine, s.permissions, s.created_at, s.expires_at, s.user_id, nanos(now))
			.run();
		added = r.meta.changes;
	} catch (e) {
		console.error(`relay: share store: ${e}`);
		return goError(503, "Share store unavailable");
	}
	if (!added) return goError(429, `too many live share links (${MAX_LIVE_SHARES}); revoke some first`);
	return goJSON(200, shareView(s));
}

export async function listShares(request: Request, env: Env): Promise<Response> {
	const key = await clientKey(env, request);
	if (key instanceof Response) return key;
	try {
		const now = nanos(Date.now());
		const [, rows] = await env.RELAY_DB.batch([
			env.RELAY_DB.prepare("DELETE FROM relay_shares WHERE expires_at IS NOT NULL AND expires_at<=?").bind(now),
			env.RELAY_DB.prepare(`SELECT ${SHARE_COLUMNS} FROM relay_shares WHERE user_id=? ORDER BY created_at`).bind(key.tenant),
		]);
		return goJSON(200, (rows.results as unknown as Share[]).map(shareView));
	} catch (e) {
		console.error(`relay: share store: ${e}`);
		return goError(503, "Share store unavailable");
	}
}

export async function revokeShare(request: Request, env: Env, url: URL): Promise<Response> {
	const key = await clientKey(env, request);
	if (key instanceof Response) return key;
	const id = pathSegment(url, 4);
	if (id === null) return goError(404, "Share token not found");
	try {
		const s = await share(env, id);
		if (!s) return goError(404, "Share token not found");
		if (s.user_id !== key.tenant) return goError(403, "Not your share token");
		await env.RELAY_DB.prepare("DELETE FROM relay_shares WHERE share_id=?").bind(id).run();
	} catch {
		// Not logged: this request's URL holds the share id, and Workers Logs
		// attaches it to any console event (src/reqlog.ts holdsCapability).
		return goError(503, "Share store unavailable");
	}
	return goJSON(200, { ok: true, share_id: id });
}

// goText is Go's http.Error: plain text and a newline.
function goText(status: number, text: string): Response {
	return new Response(text + "\n", { status, headers: { "Content-Type": "text/plain; charset=utf-8", "X-Content-Type-Options": "nosniff" } });
}

// lookup reads a /s/ link; with the store down it answers 503, never "gone".
async function lookup(env: Env, url: URL): Promise<Share | null | Error> {
	const id = pathSegment(url, 2);
	if (id === null) return null;
	try {
		return await share(env, id);
	} catch (e) {
		// Not logged: a /s/ URL holds the share id (src/reqlog.ts holdsCapability).
		return e instanceof Error ? e : new Error(String(e));
	}
}

export async function shareViewer(_request: Request, env: Env, url: URL): Promise<Response> {
	const s = await lookup(env, url);
	if (s instanceof Error) return goText(503, "Share links are unavailable right now.");
	if (!s) return goText(404, "Share link not found or expired.");
	if (!(await shareTarget(env, s.user_id, s.machine))) return goText(503, "Session owner is not connected.");
	return new Response(viewerHTML(s), { headers: { "Content-Type": "text/html; charset=utf-8" } });
}

export async function shareAsk(request: Request, env: Env, url: URL): Promise<Response> {
	const s = await lookup(env, url);
	if (s instanceof Error) return goError(503, "Share store unavailable");
	if (!s) return goError(404, "Share not found or expired");
	if (s.permissions !== "rw") return goError(403, "This share link is read-only");
	if (!(await shareTarget(env, s.user_id, s.machine))) return goError(503, "Session owner not connected");
	const body = await readJSON(request);
	const text = isObject(body) && typeof body?.text === "string" ? body.text.trim() : "";
	if (!text) return goError(400, "text is required");
	// json.Marshal of a map: keys sorted, HTML escaped.
	const ask = JSON.stringify({ from_peer: "guest", text, to_peer: address(s) }).replace(/[<>&\u2028\u2029]/g, (c) => "\\u" + c.charCodeAt(0).toString(16).padStart(4, "0"));
	const answer = await askOwner(env, s, ask);
	if (!answer.ok && (await ownerGone(env, s))) return goError(503, "Session owner not connected");
	return answer;
}

// ownerGone tells a daemon's own refusal from the race where the share's
// machine left between the check and the call (the Tenant then refuses
// with its machine_offline, home_offline or no-daemon answer): Go checks
// under one lock and answers 503 "Session owner not connected".
async function ownerGone(env: Env, s: Share): Promise<boolean> {
	return !(await shareTarget(env, s.user_id, s.machine).catch(() => false));
}

export async function shareStream(_request: Request, env: Env, url: URL): Promise<Response> {
	const s = await lookup(env, url);
	if (s instanceof Error) return goError(503, "Share store unavailable");
	if (!s) return goError(404, "Share not found or expired");
	if (!(await shareTarget(env, s.user_id, s.machine))) return goError(503, "Session owner not connected");
	// A share's query never passes through: the relay builds the stream URL.
	const upstream = await streamOwner(env, s);
	if (!upstream.ok && (await ownerGone(env, s))) return goError(503, "Session owner not connected");
	if (!upstream.body) return upstream;
	// Filtered whatever the daemon's status, as Go's streamTunnel copies any
	// answer through ssePeerFilter.
	return new Response(upstream.body.pipeThrough(sharedEvents(env, s)), upstream);
}

// shows decides what a share viewer sees: events about the shared peer. The
// human's inbox, and the conversation signals about it (#740), are never
// part of a shared session. With a peer_id the match is on the peer_id
// fields only, so a rename keeps the stream and a peer that later takes the
// old name never shows up in it; without one, by name.
export function shows(s: Pick<Share, "peer_id" | "peer_name">, event: Record<string, unknown>): boolean {
	const type = goString(event.type);
	if (type.startsWith("inbox_") || ["conversation_item", "activity_item", "runtime_activity"].includes(type)) return false;
	const [fields, want] = s.peer_id
		? [["peer_id", "from_peer_id", "to_peer_id"], s.peer_id]
		: [["peer", "peer_name", "from", "from_peer", "to", "to_peer", "display_name"], s.peer_name];
	return fields.some((f) => goString(event[f]) === want);
}

// goString is the Go relay's stringValue: fmt.Sprint of a JSON value.
function goString(v: unknown): string {
	return v == null ? "" : typeof v === "object" ? "" : String(v);
}

// sharedEvents is Go's ssePeerFilter: it passes whole SSE frames about the
// shared peer, and comments, and drops the rest. It reads the link again for
// every chunk and fails closed: a revoked or expired link, or a store error,
// ends the stream with share_expired.
function sharedEvents(env: Env, s: Share): TransformStream<Uint8Array, Uint8Array> {
	const encoder = new TextEncoder();
	const decoder = new TextDecoder();
	let buf = "";
	return new TransformStream({
		async transform(chunk, controller) {
			buf += decoder.decode(chunk, { stream: true });
			let out = "";
			for (let i = buf.indexOf("\n\n"); i >= 0; i = buf.indexOf("\n\n")) {
				const frame = buf.slice(0, i + 2);
				buf = buf.slice(i + 2);
				const trimmed = frame.trim();
				if (trimmed.startsWith(":")) {
					out += frame;
					continue;
				}
				try {
					const event = JSON.parse(trimmed.replace(/^data:/, "").trim());
					if (isObject(event) && event && shows(s, event)) out += frame;
				} catch {
					// not an event: dropped
				}
			}
			const live = await share(env, s.share_id).catch(() => null);
			if (!live) {
				controller.enqueue(encoder.encode('data: {"type":"share_expired"}\n\n'));
				controller.terminate();
				return;
			}
			if (out) controller.enqueue(encoder.encode(out));
		},
	});
}

// viewerHTML is the Go relay's share viewer page, byte for byte.
function viewerHTML(s: Share): string {
	const peer = escapeHTML(s.peer_name);
	const id = escapeHTML(s.share_id);
	const rw = s.permissions === "rw";
	const compose = rw ? `<form id="compose"><textarea id="message" placeholder="Message @${peer}"></textarea><button id="send-btn">Send</button></form>` : "";
	const script = rw
		? `document.getElementById('compose').onsubmit=async e=>{e.preventDefault();const box=document.getElementById('message');const text=box.value.trim();if(!text)return;const r=await fetch('/s/${id}/ask',{method:'POST',headers:{'content-type':'application/json'},body:JSON.stringify({text})});if(r.ok)box.value='';};`
		: "";
	return `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>repowire — ${peer}</title><style>
body{font:15px system-ui;background:#0a0a0f;color:#ddd;margin:0}.wrap{max-width:760px;margin:auto;padding:2rem}.event{white-space:pre-wrap;border-bottom:1px solid #242433;padding:.7rem 0}.badge{color:#999}form{display:flex;gap:.5rem;margin-top:1rem}textarea{flex:1;min-height:4rem;background:#15151d;color:#eee;border:1px solid #333;border-radius:6px;padding:.6rem}button{padding:.6rem 1rem}
</style></head><body><main class="wrap"><h1>@${peer}</h1><p class="badge">${rw ? "read-write" : "read-only"}</p><div id="events"></div>${compose}</main><script>
const events=document.getElementById('events');const stream=new EventSource('/s/${id}/stream');stream.onmessage=e=>{const row=document.createElement('div');row.className='event';try{row.textContent=JSON.stringify(JSON.parse(e.data),null,2)}catch{row.textContent=e.data}events.append(row)};
${script}</script></body></html>`;
}
