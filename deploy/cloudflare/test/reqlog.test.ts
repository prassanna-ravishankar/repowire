import { inspect } from "node:util";
import { afterEach, describe, expect, it, vi } from "vitest";
import worker from "../src/index";
import { classify } from "../../../relay-native/src/reqlog";

const KEY = "rw_fakekey0123456789abcdefghij";

// Every console call the Worker makes, as text.
function capture(): { text: () => string; lines: () => Record<string, unknown>[] } {
	const calls: unknown[][] = [];
	for (const level of ["log", "info", "warn", "error", "debug"] as const) {
		vi.spyOn(console, level).mockImplementation((...args: unknown[]) => void calls.push(args));
	}
	// As a console renders them: an Error with its message and stack.
	const text = () => calls.map((args) => args.map((a) => (typeof a === "string" ? a : inspect(a))).join(" ")).join("\n");
	const lines = () => calls.flatMap((args) => (typeof args[0] === "string" && args[0].startsWith("{") ? [JSON.parse(args[0])] : []));
	return { text, lines };
}

// env's Relay stub records the requests the Worker hands the Relay object.
function env(relay: (r: Request) => Promise<Response>, seen: Request[] = []) {
	return {
		RELAY: { getByName: () => ({ fetch: (r: Request) => (seen.push(r), relay(r)) }) },
		ASSETS: { fetch: async () => new Response("asset") },
		CF_VERSION_METADATA: { id: "v-test", tag: "", timestamp: "" },
		EDGE_SECRET: "s".repeat(32),
	} as never;
}

afterEach(() => vi.restoreAllMocks());

describe("the Worker's request log", () => {
	it("makes no console call for a URL holding a capability, on success or a relay failure", async () => {
		const log = capture();
		const paths = [`/d/${KEY}/peers/x?api_key=${KEY}`, "/s/sh_guestcapability", "/s/sh_guestcapability/stream", "/s/sh_guestcapability/ask", "/api/v1/share/sh_guestcapability", `/peers?api_key=${KEY}`];
		for (const path of paths) {
			expect((await worker.fetch(new Request("https://relay.test" + path), env(async () => new Response("hi")))).status).toBe(200);
		}
		expect((await worker.fetch(new Request("https://relay.test/s/sh_guestcapability"), env(async () => Promise.reject(new Error("boom"))))).status).toBe(500);
		await worker.fetch(new Request(`https://relay.test/ws/relay?daemon_id=alpha&api_key=${KEY}`, { headers: { Upgrade: "websocket" } }), env(async () => new Response(null, { status: 401 })));
		expect(log.text()).toBe("");
	});

	it("answers a relay failure on a capability URL with a 500 rather than throwing, and still throws elsewhere", async () => {
		const log = capture();
		for (const path of ["/s/sh_guestcapability/ask", `/d/${KEY}/peers`, `/peers?api_key=${KEY}`]) {
			const r = await worker.fetch(new Request("https://relay.test" + path), env(async () => Promise.reject(new Error("boom"))));
			expect(r.status).toBe(500);
			expect(await r.text()).not.toContain("sh_guestcapability");
		}
		await expect(worker.fetch(new Request("https://relay.test/peers/x"), env(async () => Promise.reject(new Error("boom"))))).rejects.toThrow("boom");
		expect(log.text()).not.toContain("sh_guestcapability");
		expect(log.text()).not.toContain(KEY);
	});

	it("hands the Relay object the route's template as its URL, and the real path and query only in the internal header", async () => {
		const seen: Request[] = [];
		const cases: [string, string][] = [
			["/s/sh_guestcapability/ask?x=1", "https://relay.test/s/:share_id/ask"],
			[`/d/${KEY}/peers`, "https://relay.test/d/:redacted/..."],
			["/peers/my-peer/messages?since=5", "https://relay.test/:tunneled"],
			[`/ws/relay?daemon_id=alpha&api_key=${KEY}`, "https://relay.test/ws/relay"],
		];
		for (const [path] of cases) {
			await worker.fetch(new Request("https://relay.test" + path, { headers: { "X-Repowire-Edge-Path": "/evil?api_key=chosen" } }), env(async () => new Response("ok"), seen));
		}
		expect(seen.map((r) => r.url)).toEqual(cases.map(([, url]) => url));
		// The client's own copy of the header is replaced, never passed on.
		expect(seen.map((r) => r.headers.get("X-Repowire-Edge-Path"))).toEqual(cases.map(([path]) => path));
	});

	it("logs a dial without a key in its URL, keeping its daemon_id and nothing else of its query", async () => {
		const log = capture();
		await worker.fetch(new Request("https://relay.test/ws/relay?daemon_id=alpha&install=i1", { headers: { Upgrade: "websocket", "X-API-Key": KEY } }), env(async () => new Response(null, { status: 401 })));
		expect(log.text()).not.toContain(KEY);
		expect(log.lines()).toMatchObject([{ class: "ws", route: "/ws/relay", daemon_id: "alpha", status: 401 }]);
		expect("install" in log.lines()[0]).toBe(false);
	});

	it("logs other routes by template, and a relay failure as an exception line", async () => {
		const log = capture();
		await worker.fetch(new Request("https://relay.test/peers/my-peer/messages"), env(async () => new Response("ok")));
		await expect(worker.fetch(new Request("https://relay.test/api/v1/devices"), env(async () => Promise.reject(new Error(`boom ${KEY}`))))).rejects.toThrow();
		expect(log.text()).not.toContain("my-peer");
		expect(log.text()).not.toContain(KEY);
		expect(log.lines()).toEqual([
			{ message: "request", class: "tunnel", route: "/:tunneled", method: "GET", status: 200, outcome: "ok", duration_ms: expect.any(Number), version: "v-test" },
			{ message: "request", class: "api", route: "/api/v1/devices", method: "GET", status: 500, outcome: "exception", duration_ms: expect.any(Number), version: "v-test" },
		]);
	});

	it("names each Go relay route by its template, and keeps no tunneled path", () => {
		const cases: [string, string, string][] = [
			["/health", "health", "/health"],
			["/api/v1/devices/key_abc", "api", "/api/v1/devices/:key_id"],
			["/api/v1/pair/p1/approve", "api", "/api/v1/pair/:pair_id/approve"],
			["/api/v1/machines/home", "api", "/api/v1/machines/home"],
			["/s/sh_secretish/ask", "share", "/s/:share_id/ask"],
			["/oauth/token", "oauth", "/oauth/token"],
			["/.well-known/oauth-protected-resource/mcp", "oauth", "/.well-known/oauth-protected-resource/mcp"],
			["/auth/check", "oauth", "/auth/check"],
			["/peers/my-peer/pane/stream", "tunnel", "/peers/:peer/pane/stream"],
			["/peers/my-peer/messages", "tunnel", "/:tunneled"],
			["/_next/static/chunk-abc.js", "static", "/_next/:file"],
			["/", "page", "/"],
		];
		expect(cases.map(([p]) => classify(p))).toEqual(cases.map(([, c, t]) => ({ class: c, template: t })));
	});

	it("leaves the drain and hold lines the rollout drill reads unchanged", async () => {
		const { readFile } = await import("node:fs/promises");
		const source = await readFile(new URL("../src/index.ts", import.meta.url), "utf8");
		expect(source).toContain('console.log("relay launch changed: draining the running relay")');
		expect(source).toContain('console.log("relay held: draining the running relay")');
	});
});
