// G1 spike: the relay's tunnel on a hibernating Durable Object, speaking the
// Go relay's frames to an unmodified daemon. Not the native relay: no key
// store (any rw_spike- key is its own tenant), no OAuth, no pairing.
import { DurableObject } from "cloudflare:workers";

interface Env {
	TENANT: DurableObjectNamespace<Tenant>;
}

const FRAME_LIMIT = 16 << 20;
const TUNNEL_TIMEOUT_MS = 30_000;

async function tenantFor(key: string): Promise<string> {
	const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(key));
	return "token-" + [...new Uint8Array(digest)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

function keyOf(request: Request): string | null {
	const auth = request.headers.get("Authorization");
	const key = auth?.startsWith("Bearer ") ? auth.slice(7) : request.headers.get("X-API-Key");
	return key && key.startsWith("rw_spike-") ? key : null;
}

export default {
	async fetch(request: Request, env: Env): Promise<Response> {
		const url = new URL(request.url);
		if (url.pathname === "/health") {
			return Response.json({ status: "ok", nativeBase64: typeof U8.fromBase64 === "function" });
		}
		if (url.pathname === "/spike/apns") {
			// APNs speaks only HTTP/2. A JSON "reason" back means the request got there.
			const r = await fetch("https://api.push.apple.com/3/device/" + "0".repeat(64), {
				method: "POST",
				headers: { "apns-topic": "io.repowire.spike", "apns-push-type": "alert", "content-type": "application/json" },
				body: JSON.stringify({ aps: { alert: "g1" } }),
			});
			return Response.json({ status: r.status, body: await r.text(), headers: Object.fromEntries(r.headers) });
		}
		const key = keyOf(request);
		const daemonId = url.searchParams.get("daemon_id");
		if (!key || (url.pathname === "/ws/relay" && !daemonId)) {
			return new Response("invalid api_key or daemon_id", { status: 401 });
		}
		return env.TENANT.getByName(await tenantFor(key)).fetch(request);
	},
} satisfies ExportedHandler<Env>;

type Pending = { daemon: string; resolve: (frame: Record<string, unknown>) => void; stream?: ReadableStreamDefaultController<Uint8Array> };

// Native base64 (TC39) when the runtime has it: no binary-string copy.
const U8 = Uint8Array as unknown as { fromBase64?: (s: string) => Uint8Array };
function b64decode(s: string): Uint8Array {
	if (U8.fromBase64) return U8.fromBase64(s);
	const bin = atob(s);
	const out = new Uint8Array(bin.length);
	for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
	return out;
}

function b64encode(bytes: Uint8Array): string {
	const native = (bytes as unknown as { toBase64?: () => string }).toBase64;
	if (native) return native.call(bytes);
	let bin = "";
	for (let i = 0; i < bytes.length; i += 0x8000) bin += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
	return btoa(bin);
}

export class Tenant extends DurableObject<Env> {
	// In memory only: a request in flight keeps the object awake, so nothing
	// pending is lost to hibernation.
	private pending = new Map<string, Pending>();

	async fetch(request: Request): Promise<Response> {
		const url = new URL(request.url);
		if (url.pathname === "/ws/relay") {
			return this.dial(url.searchParams.get("daemon_id")!);
		}
		if (url.pathname === "/spike/wakes") {
			const wakes = (await this.ctx.storage.get<number>("wakes")) ?? 0;
			return Response.json({ wakes, sockets: this.ctx.getWebSockets().map((ws) => this.ctx.getTags(ws)) });
		}
		const daemon = url.searchParams.get("_d") ?? this.ctx.getTags(this.ctx.getWebSockets()[0] ?? ({} as WebSocket))?.[0];
		const ws = daemon ? this.ctx.getWebSockets(daemon)[0] : undefined;
		if (!ws || !daemon) {
			return Response.json({ error: "no daemon" }, { status: 503 });
		}
		url.searchParams.delete("_d");
		return url.pathname === "/events/stream" ? this.stream(ws, daemon, url) : this.tunnel(ws, daemon, url, request);
	}

	private dial(daemonId: string): Response {
		const [client, server] = Object.values(new WebSocketPair());
		for (const old of this.ctx.getWebSockets(daemonId)) {
			old.close(4000, "Replaced by new connection");
		}
		this.ctx.acceptWebSocket(server, [daemonId]);
		return new Response(null, { status: 101, webSocket: client });
	}

	private async tunnel(ws: WebSocket, daemon: string, url: URL, request: Request): Promise<Response> {
		const body = new Uint8Array(await request.arrayBuffer());
		const headers: Record<string, string> = {};
		for (const [name, value] of request.headers) {
			if (!["host", "connection", "cookie", "authorization", "x-api-key"].includes(name)) headers[name] = value;
		}
		const id = crypto.randomUUID();
		const frame: Record<string, unknown> = { type: "http_request", request_id: id, method: request.method, path: url.pathname, headers, query_string: url.search.slice(1), timeout_ms: TUNNEL_TIMEOUT_MS };
		if (body.length) frame.body = b64encode(body);
		const text = JSON.stringify(frame);
		if (text.length > FRAME_LIMIT) {
			return Response.json({ error: "Request is larger than the tunnel carries" }, { status: 413 });
		}
		const reply = new Promise<Record<string, unknown>>((resolve) => this.pending.set(id, { daemon, resolve }));
		ws.send(text);
		const timeout = scheduler.wait(TUNNEL_TIMEOUT_MS).then((): Record<string, unknown> => ({ type: "timeout" }));
		const response = await Promise.race([reply, timeout]);
		this.pending.delete(id);
		if (response.type !== "http_response") {
			return Response.json({ error: String(response.type) }, { status: response.type === "timeout" ? 504 : 502 });
		}
		const out = typeof response.body === "string" ? b64decode(response.body) : new Uint8Array();
		return new Response(out, { status: Number(response.status ?? 200), headers: (response.headers as Record<string, string>) ?? {} });
	}

	private async stream(ws: WebSocket, daemon: string, url: URL): Promise<Response> {
		const id = crypto.randomUUID();
		let entry!: Pending;
		const started = new Promise<Record<string, unknown>>((resolve) => {
			entry = { daemon, resolve };
			this.pending.set(id, entry);
		});
		const body = new ReadableStream<Uint8Array>({
			start: (controller) => {
				entry.stream = controller;
			},
			cancel: () => {
				this.pending.delete(id);
				ws.send(JSON.stringify({ type: "http_stream_cancel", request_id: id }));
			},
		});
		ws.send(JSON.stringify({ type: "http_stream_request", request_id: id, method: "GET", path: url.pathname, headers: {}, query_string: url.search.slice(1) }));
		const start = await started;
		return new Response(body, { status: Number(start.status ?? 200), headers: { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" } });
	}

	async webSocketError(ws: WebSocket, error: unknown): Promise<void> {
		console.log(`daemon ${this.ctx.getTags(ws)[0]} socket error: ${error}`);
	}

	async webSocketMessage(ws: WebSocket, message: string | ArrayBuffer): Promise<void> {
		if (this.pending.size === 0) {
			// Only a wake with nothing in flight is counted: that is the cost hibernation saves.
			await this.ctx.storage.put("wakes", ((await this.ctx.storage.get<number>("wakes")) ?? 0) + 1);
		}
		const frame = JSON.parse(typeof message === "string" ? message : new TextDecoder().decode(message)) as Record<string, unknown>;
		const entry = this.pending.get(String(frame.request_id));
		if (!entry) return;
		switch (frame.type) {
			case "http_response":
			case "http_stream_start":
				entry.resolve(frame);
				if (frame.type === "http_response") this.pending.delete(String(frame.request_id));
				break;
			case "http_stream_chunk":
				entry.stream?.enqueue(b64decode(String(frame.body ?? "")));
				break;
			case "http_stream_end":
				entry.stream?.close();
				this.pending.delete(String(frame.request_id));
				break;
		}
	}

	async webSocketClose(ws: WebSocket, code: number, reason: string): Promise<void> {
		const [daemon] = this.ctx.getTags(ws);
		console.log(`daemon ${daemon} closed: ${code} ${reason}`);
		for (const [id, entry] of this.pending) {
			if (entry.daemon === daemon) {
				entry.resolve({ type: "daemon_disconnected" });
				entry.stream?.close();
				this.pending.delete(id);
			}
		}
		ws.close(code, reason);
	}
}
