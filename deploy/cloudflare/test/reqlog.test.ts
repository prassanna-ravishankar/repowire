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

function env(relay: (r: Request) => Promise<Response>) {
	return {
		RELAY: { getByName: () => ({ fetch: relay }) },
		ASSETS: { fetch: async () => new Response("asset") },
		CF_VERSION_METADATA: { id: "v-test", tag: "", timestamp: "" },
		EDGE_SECRET: "s".repeat(32),
	} as never;
}

afterEach(() => vi.restoreAllMocks());

describe("the Worker's request log", () => {
	it("never logs a legacy /d/ key, on success or on a relay failure", async () => {
		const log = capture();
		const ok = await worker.fetch(new Request(`https://relay.test/d/${KEY}/peers/x?api_key=${KEY}`), env(async () => new Response("hi")));
		expect(ok.status).toBe(200);
		await expect(worker.fetch(new Request(`https://relay.test/d/${KEY}/x`), env(async () => Promise.reject(new Error(`boom ${KEY}`))))).rejects.toThrow();
		expect(log.text()).not.toContain(KEY);
		expect(log.text()).not.toContain("fakekey");
		expect(log.lines()).toEqual([
			{ message: "request", class: "legacy_d", route: "/d/:redacted/...", method: "GET", status: 200, outcome: "ok", duration_ms: expect.any(Number), version: "v-test" },
			{ message: "request", class: "legacy_d", route: "/d/:redacted/...", method: "GET", status: 500, outcome: "exception", duration_ms: expect.any(Number), version: "v-test" },
		]);
	});

	it("keeps a dial's daemon_id and nothing else of its query", async () => {
		const log = capture();
		await worker.fetch(new Request(`https://relay.test/ws/relay?daemon_id=alpha&install=i1&api_key=${KEY}`), env(async () => new Response(null, { status: 401 })));
		expect(log.text()).not.toContain(KEY);
		expect(log.lines()).toMatchObject([{ class: "ws", route: "/ws/relay", daemon_id: "alpha", status: 401 }]);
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
