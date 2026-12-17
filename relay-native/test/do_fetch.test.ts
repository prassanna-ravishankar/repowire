/// <reference types="vite/client" />
// No Durable Object is ever fetched with a client's URL. Workers Logs files
// an object's fetch invocation under its request URL, and attaches that URL
// to every console event in it, so a client path there (a share id, a key,
// a peer path) would reach the logs. RPC invocations are filed under their
// method name: the client's request goes to the Tenant only as an RPC
// argument, and the one fetch is the dial, to a URL the Worker builds with
// the daemon's id and install alone. A new stub.fetch with a client URL
// fails here, not silently in the logs.
import { env } from "cloudflare:workers";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Env } from "../src/env";
import worker from "../src/index";
import { DIAL_OP } from "../src/tunnel/ops";
import * as proto from "../src/proto.gen";
import { type Daemon, hello, owner, waitFor } from "./daemon";

afterEach(() => vi.restoreAllMocks());

const MARK = "mk7secret";

// watched is env with every Durable Object namespace's stubs recording the
// URL of each fetch made on them.
function watched(fetched: string[]): Env {
	const base = env as unknown as Env;
	const stub = (s: object) =>
		new Proxy(s, {
			get(t, p) {
				if (p === "fetch") return (input: Request | string, init?: RequestInit) => {
					fetched.push(new Request(input, init).url);
					return (t as { fetch: typeof fetch }).fetch(input, init);
				};
				// An RPC stub's methods are remote: call through the stub, never bind.
				if (typeof p === "symbol" || p === "then") return Reflect.get(t, p);
				return (...args: unknown[]) => (t as Record<string, (...a: unknown[]) => unknown>)[p](...args);
			},
		});
	const namespace = (n: object) =>
		new Proxy(n, {
			get(t, p) {
				const v = Reflect.get(t, p);
				if (typeof v !== "function") return v;
				if (p === "getByName" || p === "get") return (...args: unknown[]) => stub(v.apply(t, args));
				return v.bind(t);
			},
		});
	return { ...base, TENANT: namespace(base.TENANT), LIMITER: namespace(base.LIMITER), BELL: namespace(base.BELL) } as Env;
}

describe("Durable Object fetches", () => {
	it("are only ever the dial, to the Worker's own URL with the daemon's id and install, whatever the client sent", async () => {
		const o = await owner();
		const fetched: string[] = [];
		const e = watched(fetched);
		const key = { "X-API-Key": o.key };
		const at = (path: string, init: RequestInit = {}) => worker.fetch(new Request("https://relay.test" + path, init), e);
		// No daemon connected yet, so tunnelled requests answer at once.
		await at(`/peers/${MARK}/messages?q=${MARK}`, { headers: key });
		await at(`/events/stream?peer=${MARK}`, { headers: key });
		await at(`/api/v1/machines?x=${MARK}`, { headers: key });
		await at(`/api/v1/devices?x=${MARK}`, { headers: key });
		await at(`/s/sh_${MARK}`);
		await at(`/s/sh_${MARK}/stream`);
		await at(`/s/sh_${MARK}/ask`, { method: "POST", body: "{}" });
		await at(`/api/v1/share/sh_${MARK}`, { method: "DELETE", headers: key });
		await at(`/d/${o.key}/peers/${MARK}`);
		await at(`/peers?api_key=${o.key}&x=${MARK}`);
		// A path-like daemon id stays a query value, encoded, never a path.
		await at(`/ws/relay?daemon_id=desk%2F..%2Fx&install=i0`, { headers: { ...key, Upgrade: "websocket", Connection: "Upgrade" } }).then((r) => r.webSocket?.accept());
		// The dial, with extra query and a key in its URL; then the same
		// entries again with the daemon connected, answering each.
		const dial = await at(`/ws/relay?daemon_id=desk&install=i1&extra=${MARK}&api_key=${o.key}`, { headers: { ...key, Upgrade: "websocket", Connection: "Upgrade" } });
		expect(dial.status).toBe(101);
		const ws = dial.webSocket!;
		const d: Daemon = { ws, frames: [], closed: new Promise((resolve) => ws.addEventListener("close", (e) => resolve(e.code))) };
		ws.addEventListener("message", (m) => d.frames.push(JSON.parse(m.data as string)));
		ws.accept();
		await hello(d, true);
		const answered = async (pending: Promise<Response>) => {
			const f = await waitFor(d, "http_request", d.frames.length);
			ws.send(JSON.stringify({ type: "http_response", request_id: f.request_id, status: 200, body: btoa("ok") }));
			return (await pending).status;
		};
		const streamed = async (pending: Promise<Response>) => {
			const f = await waitFor(d, proto.RelayStreamRequest, d.frames.length);
			ws.send(JSON.stringify({ type: proto.RelayStreamStart, request_id: f.request_id, status: 200, headers: {} }));
			const r = await pending;
			await r.body?.cancel();
			return r.status;
		};
		expect(await answered(at(`/peers/${MARK}/messages?q=${MARK}`, { headers: key }))).toBe(200);
		expect(await streamed(at(`/events/stream?peer=${MARK}`, { headers: key }))).toBe(200);
		const made = await at("/api/v1/share", { method: "POST", headers: { ...key, "Content-Type": "application/json" }, body: JSON.stringify({ peer_name: MARK, permissions: "rw" }) });
		expect(made.status).toBe(200);
		const { share_id } = (await made.json()) as { share_id: string };
		expect(await streamed(at(`/s/${share_id}/stream`))).toBe(200);
		expect(await answered(at(`/s/${share_id}/ask`, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ text: MARK }) }))).toBe(200);
		ws.close(1000);
		expect(fetched.length).toBe(2); // the control: both dials were seen
		expect(new URL(fetched[0]).searchParams.get("daemon_id")).toBe("desk/../x");
		expect(fetched[0]).toContain("daemon_id=desk%2F..%2Fx");
		for (const u of fetched) {
			const url = new URL(u);
			expect(url.origin + url.pathname).toBe(DIAL_OP);
			expect([...url.searchParams.keys()].sort()).toEqual(["daemon_id", "install"]);
		}
		expect(fetched.join("\n")).not.toContain(MARK);
		expect(fetched.join("\n")).not.toContain(o.key);
	});
});

// The source guard: the test above drives some entries; this covers every
// one. Each .fetch( in src must be one of these: the OAuth provider and the
// MCP SDK's 2026-07-28 handler (both in-Worker handlers), static assets, and
// the dial. A new one fails here,
// for a look at whether its receiver is a Durable Object and its URL the
// client's.
const ALLOWED_FETCHES = [
	["oauth/routes.ts", "module.authorizationServer(issuer).fetch(request, env, context())"],
	["mcp/routes.ts", "{ legacy: \"reject\" }).fetch(request, { parsedBody })"],
	["dashboard/routes.ts", "env.ASSETS.fetch(new Request(url, request))"],
	["tunnel/ops.ts", "env.TENANT.getByName(valid.tenant).fetch(new Request(op, { method: request.method, headers }))"],
];

describe("the source", () => {
	it("calls .fetch( only on the OAuth provider, the MCP handler, the assets and the dial", () => {
		const sources = import.meta.glob("../src/**/*.ts", { query: "?raw", import: "default", eager: true }) as Record<string, string>;
		expect(Object.keys(sources).length).toBeGreaterThan(20); // the control: the glob found the tree
		const found: string[][] = [];
		for (const [path, text] of Object.entries(sources)) {
			for (const line of text.split("\n")) {
				const code = line.replace(/\/\/.*$/, "");
				if (!code.includes(".fetch(")) continue;
				found.push([path.replace("../src/", ""), code.trim()]);
			}
		}
		const unexpected = found.filter(([path, code]) => !ALLOWED_FETCHES.some(([p, call]) => path === p && code.includes(call)));
		expect(unexpected).toEqual([]);
		expect(found.length).toBe(ALLOWED_FETCHES.length);
	});
});

