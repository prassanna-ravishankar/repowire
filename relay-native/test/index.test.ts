// The Worker's front door: the rollback hold and the relay marker.
import { env } from "cloudflare:workers";
import { describe, expect, it } from "vitest";
import type { Env } from "../src/env";
import worker from "../src/index";
import { RELAY } from "../src/wire";

async function call(path: string, extra: Partial<Env> = {}, init?: RequestInit): Promise<Response> {
	return worker.fetch(new Request("https://relay.test" + path, init), { ...(env as unknown as Env), ...extra });
}

describe("front door", () => {
	it("marks every answer with the relay that gave it", async () => {
		const r = await call("/health");
		expect(r.status).toBe(200);
		expect(r.headers.get("X-Repowire-Relay")).toBe(RELAY);
	});

	it("answers 503 with Retry-After to everything when held, running no route", async () => {
		for (const [path, init] of [
			["/health", undefined],
			["/api/v1/daemons", { headers: { "X-API-Key": "rw_" + "x".repeat(40) } }],
			["/ws/relay?daemon_id=desk", { headers: { Upgrade: "websocket", Authorization: "Bearer rw_" + "x".repeat(40) } }],
			["/api/v1/pair", { method: "POST" }],
		] as const) {
			const r = await call(path, { RELAY_HOLD: "1" }, init);
			expect(r.status, path).toBe(503);
			expect(r.headers.get("Retry-After"), path).toBe("30");
			expect(r.headers.get("X-Repowire-Relay"), path).toBe(RELAY);
			expect(await r.text(), path).toBe("relay held\n");
		}
	});

	it("serves when RELAY_HOLD is anything but 1", async () => {
		expect((await call("/health", { RELAY_HOLD: "0" })).status).toBe(200);
	});
});

// A registry that fails every read: D1 down, or the binding misconfigured.
const fail = () => Promise.reject(new Error("D1_ERROR: storage unavailable"));
const failing = { first: fail, all: fail, run: fail, raw: fail, bind: () => failing };
const downDB = { prepare: () => failing, batch: fail, exec: fail } as unknown as D1Database;

describe("key registry outage", () => {
	const key = "rw_" + "k".repeat(40);
	const header = { "X-API-Key": key };
	const json = { ...header, "Content-Type": "application/json" };
	// Every route that takes a key, by each way it takes one. A new route
	// that takes a key belongs here: the outage must never read as a 401.
	const calls: [string, RequestInit][] = [
		["/ws/relay?daemon_id=desk", { headers: { Upgrade: "websocket", Authorization: `Bearer ${key}` } }],
		["/peers", { headers: header }],
		["/peers", { headers: { Cookie: `rw_token=${key}` } }],
		["/events/stream", { headers: header }],
		["/peers/x/pane/stream", { headers: { Cookie: `rw_token=${key}` } }], // cookie only, as Go
		["/api/v1/daemons", { headers: header }],
		["/api/v1/machines", { headers: header }],
		["/api/v1/machines/home", { method: "PUT", headers: json, body: '{"daemon_id":"desk"}' }],
		["/api/v1/keys/rotate", { method: "POST", headers: header }],
		["/api/v1/keys/revoke-previous", { method: "POST", headers: header }],
		["/api/v1/devices", { headers: header }],
		["/api/v1/devices/kid_x", { method: "DELETE", headers: header }],
		["/api/v1/pair", { method: "POST", headers: header }],
		["/push/devices/verify", { method: "POST", headers: json, body: '{"token":"aa","nonce":"n"}' }],
		["/mcp", { method: "POST", headers: { Authorization: `Bearer ${key}`, "Content-Type": "application/json", Accept: "application/json, text/event-stream" }, body: '{"jsonrpc":"2.0","id":1,"method":"tools/list"}' }],
	];

	it("answers 503 key registry unavailable on every key-taking route, never 401 or 500", async () => {
		const failures: string[] = [];
		for (const [path, init] of calls) {
			const r = await call(path, { RELAY_DB: downDB, MCP_TEST_AUTH: "1", OAUTH_ISSUER: "http://127.0.0.1:8787" } as Partial<Env>, init).catch((e) => e as Error);
			if (r instanceof Error) {
				failures.push(`${init.method ?? "GET"} ${path}: threw ${r.message}`);
				continue;
			}
			const body = await r.text();
			if (r.status !== 503 || body !== '{"detail":"key registry unavailable"}\n' || r.headers.get("X-Repowire-Relay") !== RELAY) {
				failures.push(`${init.method ?? "GET"} ${path}: ${r.status} ${body.slice(0, 80)}`);
			}
		}
		expect(failures).toEqual([]);
	});

});
