// Tenant: one Durable Object per tenant, holding every daemon socket of that
// tenant with the Hibernation API, so an idle tunnel costs nothing and a
// deploy does not drop it (G1). Every routing decision is within one tenant.
//
// The registry is the sockets themselves: each carries its Conn as its
// attachment (kept across hibernation) and its key's hash as a tag, so
// listing daemons, replacing one and ending a key need no table of their own.
import { DurableObject } from "cloudflare:workers";
import { decodeBody, encodeBody } from "./codec";
import type { Env } from "./env";
import * as proto from "./proto.gen";
import { type Conn, RELAY_KEY_ENDS, RELAY_KEY_HASH, keyTag, sameMachine } from "./tunnel/conn";
import { goError, goJSON, rfc3339Nano } from "./tunnel/wire";

// The Go relay's default tunnel deadline (relayserver tunnelDeadline), and
// how long a stream may take to start (streamStartTimeout).
const TUNNEL_TIMEOUT_MS = 30_000;
const STREAM_START_MS = 10_000;
// Go's StatusServiceRestart and its reason (relayserver restartCloseMsg).
const CLOSE_RESTART = 1012;
// Headers that never reach a daemon: hop-by-hop, the caller's credentials,
// and the Go relay's edge secret, which it drops at its door in every mode.
// The Worker's own headers to the Tenant never pass either.
const DROPPED_HEADERS = new Set([
	"host",
	"connection",
	"transfer-encoding",
	"cookie",
	"authorization",
	"x-api-key",
	"x-repowire-edge-secret",
	RELAY_KEY_HASH.toLowerCase(),
	RELAY_KEY_ENDS.toLowerCase(),
]);

// canonicalHeader spells a name as Go's textproto.CanonicalMIMEHeaderKey
// does, which is how the Go relay sends them: the runtime lowercases names,
// and a daemon or client may look one up by its canonical spelling.
function canonicalHeader(name: string): string {
	if (!/^[A-Za-z0-9-]+$/.test(name)) return name; // Go leaves such a name as it is
	return name.toLowerCase().replace(/(^|-)([a-z])/g, (_, dash: string, c: string) => dash + c.toUpperCase());
}

type Frame = Record<string, unknown>;
// A request waiting on a daemon, bound to the connection it was sent on: only
// that connection may answer it, and its end fails it (relayserver
// deliverPending, failPendingLocked).
// A stream also names its key, so the key's end closes it (relayserver
// keyUses: a daemon connection and an event stream are a key's long uses).
type Pending = { conn: string; resolve: (frame: Frame) => void; stream?: ReadableStreamDefaultController<Uint8Array>; keyHash?: string };
type Live = { ws: WebSocket; conn: Conn };

export class Tenant extends DurableObject<Env> {
	// In memory only: a request in flight keeps the object awake, so nothing
	// pending is lost to hibernation.
	private pending = new Map<string, Pending>();

	constructor(ctx: DurableObjectState, env: Env) {
		super(ctx, env);
		// When each key stops working, for the alarm that closes its sockets.
		ctx.storage.sql.exec("CREATE TABLE IF NOT EXISTS key_ends (key_hash TEXT PRIMARY KEY, at INTEGER NOT NULL)");
	}

	async fetch(request: Request): Promise<Response> {
		const url = new URL(request.url);
		if (url.pathname === "/ws/relay") {
			return this.dial(request, url);
		}
		const to = this.target(url);
		if (!to) {
			return goError(502, "No daemon connected");
		}
		const keyHash = request.headers.get(RELAY_KEY_HASH) ?? "";
		return url.pathname === "/events/stream" ? this.stream(to, url, keyHash) : this.tunnel(to, url, request);
	}

	// live is every connected daemon of the tenant, as its socket and Conn.
	// An open socket with no Conn was accepted before the registry existed (a
	// deploy keeps hibernated sockets, G1): it is invisible to every lookup,
	// so it is closed 1012 here, lazily, and its daemon redials into the
	// registry.
	private live(): Live[] {
		const out: Live[] = [];
		for (const ws of this.ctx.getWebSockets()) {
			const conn = ws.deserializeAttachment() as Conn | null;
			if (conn) {
				out.push({ ws, conn });
			} else if (ws.readyState === WebSocket.OPEN) {
				ws.close(CLOSE_RESTART, "relay restarting");
			}
		}
		return out;
	}

	// current reports whether a socket is still its daemon's: between picking
	// it and sending to it, a dial may have replaced it or its key ended.
	private current(to: Live): boolean {
		return (to.ws.deserializeAttachment() as Conn | null)?.id === to.conn.id;
	}

	private connected(daemon: string): Live | undefined {
		return this.live().find((l) => l.conn.daemon === daemon);
	}

	// dial takes a daemon's socket (relayserver relayWebSocket). The Worker
	// authenticated the key and names its hash. Another install holding the id
	// is refused 409; the same install (or one too old to say) replaces its
	// old socket, which closes 4000. Check and accept run with no await
	// between them, so no second dial can slip in: the Go relay's 4009 race
	// close has no counterpart here.
	private async dial(request: Request, url: URL): Promise<Response> {
		const daemon = url.searchParams.get("daemon_id") ?? "";
		const install = url.searchParams.get("install") ?? "";
		const keyHash = request.headers.get(RELAY_KEY_HASH) ?? "";
		const ends = Number(request.headers.get(RELAY_KEY_ENDS) ?? 0);
		// A key still in its rotation overlap closes the socket when it ends.
		// Armed first, so a failure leaves no socket accepted without it; an
		// end armed for a dial refused below finds no socket and is dropped.
		if (ends > 0) await this.endKey(keyHash, ends);
		const existing = this.connected(daemon);
		if (existing && !sameMachine(existing.conn.install, install)) {
			return goJSON(409, {
				detail: `Another machine is connected as ${daemon}; give this machine another name (its hostname)`,
				error: proto.RelayMachineTaken,
				machine: daemon,
			});
		}
		const [client, server] = Object.values(new WebSocketPair());
		const conn: Conn = { id: crypto.randomUUID(), daemon, install, connectedAt: Date.now(), keyHash };
		this.ctx.acceptWebSocket(server, [keyTag(keyHash)]);
		server.serializeAttachment(conn);
		if (existing) {
			// Work sent to the replaced socket fails now, not at its deadline.
			this.failPending(existing.conn.id);
			existing.ws.serializeAttachment(null); // no longer the daemon's, even before its close lands
			existing.ws.close(proto.RelayCloseReplaced, "Replaced by new connection");
		}
		return new Response(null, { status: 101, webSocket: client });
	}

	// daemons is GET /api/v1/daemons: the tenant's connected daemons by id,
	// each a Go map (so its keys sorted: connected_at first).
	async daemons(): Promise<{ connected_at: string; daemon_id: string }[]> {
		return this.live()
			.map((l) => l.conn)
			.sort((a, b) => (a.daemon < b.daemon ? -1 : a.daemon > b.daemon ? 1 : 0))
			.map((c) => ({ connected_at: rfc3339Nano(c.connectedAt), daemon_id: c.daemon }));
	}

	// endKey closes every socket dialled with the key whose hash this is,
	// 4001, at `at` (epoch ms; now if it has passed). Lane B calls it on
	// rotation and revocation; a dial with a key in its overlap calls it too.
	// The one alarm in the relay: the deadline fires with no request to carry it.
	async endKey(keyHash: string, at: number): Promise<void> {
		const sql = this.ctx.storage.sql;
		sql.exec("INSERT INTO key_ends (key_hash, at) VALUES (?, ?) ON CONFLICT(key_hash) DO UPDATE SET at = min(at, excluded.at)", keyHash, at);
		await this.armKeyEnds();
	}

	async alarm(): Promise<void> {
		const sql = this.ctx.storage.sql;
		const now = Date.now();
		for (const row of sql.exec<{ key_hash: string }>("SELECT key_hash FROM key_ends WHERE at <= ?", now).toArray()) {
			for (const ws of this.ctx.getWebSockets(keyTag(row.key_hash))) {
				const conn = ws.deserializeAttachment() as Conn | null;
				if (!conn) continue; // already replaced or gone
				this.failPending(conn.id);
				ws.serializeAttachment(null);
				ws.close(proto.RelayCloseKeyEnded, "relay key expired or revoked");
			}
			// The key's streams end too, wherever their daemon dialled from.
			for (const [id, entry] of this.pending) {
				if (entry.keyHash !== row.key_hash) continue;
				this.pending.delete(id);
				entry.resolve({ type: "key_ended" });
				entry.stream?.close();
				const to = this.live().find((l) => l.conn.id === entry.conn);
				if (to) send(to.ws, { type: proto.RelayStreamCancel, request_id: id });
			}
		}
		sql.exec("DELETE FROM key_ends WHERE at <= ?", now);
		await this.armKeyEnds();
	}

	// armKeyEnds sets the alarm to the next key end, if any remains.
	private async armKeyEnds(): Promise<void> {
		const next = this.ctx.storage.sql.exec<{ at: number | null }>("SELECT min(at) AS at FROM key_ends").one().at;
		if (next === null) {
			await this.ctx.storage.deleteAlarm();
		} else {
			await this.ctx.storage.setAlarm(next);
		}
	}

	// target is the daemon a request goes to: ?machine= names one; otherwise
	// the first connected (lane A: the tenant's home).
	private target(url: URL): Live | null {
		const named = url.searchParams.get("machine");
		return (named ? this.connected(named) : this.live()[0]) ?? null;
	}

	private async tunnel(to: Live, url: URL, request: Request): Promise<Response> {
		const body = new Uint8Array(await request.arrayBuffer());
		if (body.length > proto.RelayFrameLimit) {
			return goError(413, `Request body is larger than the tunnel carries (${proto.RelayFrameLimit} bytes)`);
		}
		const headers: Record<string, string> = {};
		for (const [name, value] of request.headers) {
			if (!DROPPED_HEADERS.has(name)) headers[canonicalHeader(name)] = value;
		}
		const id = crypto.randomUUID();
		const frame: Frame = { type: proto.RelayHTTPRequest, request_id: id, method: request.method, path: url.pathname, headers, query_string: url.search.slice(1), timeout_ms: TUNNEL_TIMEOUT_MS };
		if (body.length) frame.body = encodeBody(body);
		const text = JSON.stringify(frame);
		if (text.length > proto.RelayFrameLimit) {
			// Base64 grows a body by a third: about 12 MiB is the most a request carries.
			return goError(413, `Request is larger than the tunnel carries (${proto.RelayFrameLimit}-byte frames once encoded); send less, such as a smaller attachment`);
		}
		// The body was read with the object open to other events: the socket
		// may have been replaced meanwhile (relayserver addPending refuses then).
		if (!this.current(to)) return goError(502, "Daemon disconnected");
		const reply = new Promise<Frame>((resolve) => this.pending.set(id, { conn: to.conn.id, resolve }));
		if (!send(to.ws, frame, text)) {
			this.pending.delete(id);
			return goError(502, "Failed to reach daemon");
		}
		const response = await Promise.race([reply, scheduler.wait(TUNNEL_TIMEOUT_MS).then((): Frame => ({ type: "timeout" }))]);
		this.pending.delete(id);
		if (response.type === "timeout") {
			return goError(504, "Daemon did not respond in time");
		}
		if (response.type !== proto.RelayHTTPResponse) {
			return goError(502, "Daemon disconnected");
		}
		return new Response(decodeBody(response.body as string | undefined), { status: Number(response.status ?? 200), headers: (response.headers as Record<string, string>) ?? {} });
	}

	private async stream(to: Live, url: URL, keyHash: string): Promise<Response> {
		const id = crypto.randomUUID();
		const entry: Pending = { conn: to.conn.id, resolve: () => {}, keyHash };
		const started = new Promise<Frame>((resolve) => {
			entry.resolve = resolve;
		});
		this.pending.set(id, entry);
		const body = new ReadableStream<Uint8Array>({
			start: (controller) => {
				entry.stream = controller;
			},
			cancel: () => {
				if (this.pending.delete(id)) send(to.ws, { type: proto.RelayStreamCancel, request_id: id });
			},
		});
		if (!send(to.ws, { type: proto.RelayStreamRequest, request_id: id, method: "GET", path: url.pathname, headers: {}, query_string: url.search.slice(1) })) {
			this.pending.delete(id);
			return goError(502, "Failed to reach daemon");
		}
		const start = await Promise.race([started, scheduler.wait(STREAM_START_MS).then((): Frame => ({ type: "timeout" }))]);
		if (start.type === "timeout") {
			this.pending.delete(id);
			send(to.ws, { type: proto.RelayStreamCancel, request_id: id });
			return goError(504, "Daemon stream did not start");
		}
		if (start.type !== proto.RelayStreamStart) {
			this.pending.delete(id);
			return goError(502, "Daemon stream failed");
		}
		const status = Number(start.status ?? 200);
		const headers = new Headers((start.headers as Record<string, string>) ?? {});
		if (status === 200) headers.set("Content-Type", "text/event-stream");
		headers.set("Cache-Control", "no-cache");
		return new Response(body, { status, headers });
	}

	async webSocketMessage(ws: WebSocket, message: string | ArrayBuffer): Promise<void> {
		const conn = ws.deserializeAttachment() as Conn | null;
		if (!conn) return; // replaced or ended: what it still sends is dropped
		const frame = JSON.parse(typeof message === "string" ? message : new TextDecoder().decode(message)) as Frame;
		const id = String(frame.request_id);
		const entry = this.pending.get(id);
		// Only the connection a request went to may answer it.
		if (!entry || entry.conn !== conn.id) return; // lane A: machine_*; lane D: push
		switch (frame.type) {
			case proto.RelayHTTPResponse:
				this.pending.delete(id);
				entry.resolve(frame);
				break;
			case proto.RelayStreamStart:
				entry.resolve(frame);
				break;
			case proto.RelayStreamChunk:
				entry.stream?.enqueue(decodeBody(frame.body as string | undefined));
				break;
			case proto.RelayStreamEnd:
				this.pending.delete(id);
				entry.stream?.close();
				break;
		}
	}

	async webSocketClose(ws: WebSocket, code: number, reason: string): Promise<void> {
		this.gone(ws);
		try {
			ws.close(code, reason);
		} catch {
			// already closed from this side (replaced, or its key ended)
		}
	}

	async webSocketError(ws: WebSocket): Promise<void> {
		this.gone(ws);
	}

	// gone forgets a socket that closed: its requests fail at once.
	private gone(ws: WebSocket): void {
		const conn = ws.deserializeAttachment() as Conn | null;
		if (!conn) return;
		ws.serializeAttachment(null);
		this.failPending(conn.id);
	}

	// failPending ends every request waiting on a connection.
	private failPending(connId: string): void {
		for (const [id, entry] of this.pending) {
			if (entry.conn !== connId) continue;
			this.pending.delete(id);
			entry.resolve({ type: "daemon_disconnected" });
			entry.stream?.close();
		}
	}
}

// send writes a frame to a daemon's socket, reporting whether it went: a
// socket closing under a replace or a key's end throws, and that is the
// caller's 502, never a 500.
function send(ws: WebSocket, frame: Frame, text = JSON.stringify(frame)): boolean {
	try {
		ws.send(text);
		return true;
	} catch {
		return false;
	}
}
