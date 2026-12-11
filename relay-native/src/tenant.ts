// Tenant: one Durable Object per tenant, holding every daemon socket of that
// tenant with the Hibernation API, so an idle tunnel costs nothing and a
// deploy does not drop it (G1). Every routing decision is within one tenant.
//
// L0 carries the tunnel G1 proved: dial and replace, tunnelled requests and
// streams. Lane A adds the rest of the dial contract (409 and 4009 for a
// taken id, 1012 on restart, key-end 4001), machine_* frames and homes.
import { DurableObject } from "cloudflare:workers";
import { decodeBody, encodeBody } from "./codec";
import * as proto from "./proto.gen";

export interface Env {
	TENANT: DurableObjectNamespace<Tenant>;
	RELAY_DB: D1Database;
}

// The Go relay's default tunnel deadline (relayserver tunnelDeadline).
const TUNNEL_TIMEOUT_MS = 30_000;
// Headers that never reach a daemon: hop-by-hop, the caller's credentials,
// and the Go relay's edge secret, which it drops at its door in every mode.
const DROPPED_HEADERS = new Set(["host", "connection", "transfer-encoding", "cookie", "authorization", "x-api-key", "x-repowire-edge-secret"]);

// canonicalHeader spells a name as Go's textproto.CanonicalMIMEHeaderKey
// does, which is how the Go relay sends them: the runtime lowercases names,
// and a daemon or client may look one up by its canonical spelling.
function canonicalHeader(name: string): string {
	if (!/^[A-Za-z0-9-]+$/.test(name)) return name; // Go leaves such a name as it is
	return name.toLowerCase().replace(/(^|-)([a-z])/g, (_, dash: string, c: string) => dash + c.toUpperCase());
}

type Frame = Record<string, unknown>;
type Pending = { daemon: string; resolve: (frame: Frame) => void; stream?: ReadableStreamDefaultController<Uint8Array> };

export class Tenant extends DurableObject<Env> {
	// In memory only: a request in flight keeps the object awake, so nothing
	// pending is lost to hibernation.
	private pending = new Map<string, Pending>();

	async fetch(request: Request): Promise<Response> {
		const url = new URL(request.url);
		if (url.pathname === "/ws/relay") {
			return this.dial(url.searchParams.get("daemon_id") ?? "");
		}
		const socket = this.target(url);
		if (!socket) {
			return Response.json({ error: "No daemon connected" }, { status: 503 });
		}
		return url.pathname === "/events/stream" ? this.stream(socket, url) : this.tunnel(socket, url, request);
	}

	private dial(daemonId: string): Response {
		const [client, server] = Object.values(new WebSocketPair());
		for (const old of this.ctx.getWebSockets(daemonId)) {
			old.close(proto.RelayCloseReplaced, "Replaced by new connection");
		}
		this.ctx.acceptWebSocket(server, [daemonId]);
		return new Response(null, { status: 101, webSocket: client });
	}

	// target is the daemon a request goes to: ?machine= names one; otherwise
	// the first connected (lane A: the tenant's home).
	private target(url: URL): { ws: WebSocket; daemon: string } | null {
		const named = url.searchParams.get("machine");
		const ws = named ? this.ctx.getWebSockets(named)[0] : this.ctx.getWebSockets()[0];
		return ws ? { ws, daemon: this.ctx.getTags(ws)[0] } : null;
	}

	private async tunnel(to: { ws: WebSocket; daemon: string }, url: URL, request: Request): Promise<Response> {
		const body = new Uint8Array(await request.arrayBuffer());
		const headers: Record<string, string> = {};
		for (const [name, value] of request.headers) {
			if (!DROPPED_HEADERS.has(name)) headers[canonicalHeader(name)] = value;
		}
		const id = crypto.randomUUID();
		const frame: Frame = { type: proto.RelayHTTPRequest, request_id: id, method: request.method, path: url.pathname, headers, query_string: url.search.slice(1), timeout_ms: TUNNEL_TIMEOUT_MS };
		if (body.length) frame.body = encodeBody(body);
		const text = JSON.stringify(frame);
		if (text.length > proto.RelayFrameLimit) {
			return Response.json({ error: `Request is larger than the tunnel carries (${proto.RelayFrameLimit}-byte frames once encoded); send less, such as a smaller attachment` }, { status: 413 });
		}
		const reply = new Promise<Frame>((resolve) => this.pending.set(id, { daemon: to.daemon, resolve }));
		to.ws.send(text);
		const response = await Promise.race([reply, scheduler.wait(TUNNEL_TIMEOUT_MS).then((): Frame => ({ type: "timeout" }))]);
		this.pending.delete(id);
		if (response.type === "timeout") {
			return Response.json({ error: "Daemon did not respond in time" }, { status: 504 });
		}
		if (response.type !== proto.RelayHTTPResponse) {
			return Response.json({ error: "Daemon disconnected" }, { status: 502 });
		}
		return new Response(decodeBody(response.body as string | undefined), { status: Number(response.status ?? 200), headers: (response.headers as Record<string, string>) ?? {} });
	}

	private async stream(to: { ws: WebSocket; daemon: string }, url: URL): Promise<Response> {
		const id = crypto.randomUUID();
		const entry: Pending = { daemon: to.daemon, resolve: () => {} };
		const started = new Promise<Frame>((resolve) => {
			entry.resolve = resolve;
		});
		this.pending.set(id, entry);
		const body = new ReadableStream<Uint8Array>({
			start: (controller) => {
				entry.stream = controller;
			},
			cancel: () => {
				this.pending.delete(id);
				to.ws.send(JSON.stringify({ type: proto.RelayStreamCancel, request_id: id }));
			},
		});
		to.ws.send(JSON.stringify({ type: proto.RelayStreamRequest, request_id: id, method: "GET", path: url.pathname, headers: {}, query_string: url.search.slice(1) }));
		const start = await started;
		if (start.type !== proto.RelayStreamStart) {
			return Response.json({ error: "Daemon stream failed" }, { status: 502 });
		}
		const status = Number(start.status ?? 200);
		const headers = new Headers((start.headers as Record<string, string>) ?? {});
		if (status === 200) headers.set("Content-Type", "text/event-stream");
		headers.set("Cache-Control", "no-cache");
		return new Response(body, { status, headers });
	}

	async webSocketMessage(_ws: WebSocket, message: string | ArrayBuffer): Promise<void> {
		const frame = JSON.parse(typeof message === "string" ? message : new TextDecoder().decode(message)) as Frame;
		const id = String(frame.request_id);
		const entry = this.pending.get(id);
		if (!entry) return; // lane A: machine_*, push, pong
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
		const [daemon] = this.ctx.getTags(ws);
		for (const [id, entry] of this.pending) {
			if (entry.daemon !== daemon) continue;
			this.pending.delete(id);
			entry.resolve({ type: "daemon_disconnected" });
			entry.stream?.close();
		}
		ws.close(code, reason);
	}
}
