// One request-log line per request (src/reqlog.ts, which stage 1's
// deploy/cloudflare imports too): the route by its template only. Production has invocation logs off, because a legacy dial's
// ?api_key= and a share link's /s/{id} are bearer material, so these lines are
// the per-request record, and none may carry a key, an id or a tunnelled path.
import { env } from "cloudflare:workers";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Env } from "../src/env";
import worker from "../src/index";
import { owner } from "./daemon";

afterEach(() => vi.restoreAllMocks());

function capture() {
	const calls: unknown[][] = [];
	for (const level of ["log", "info", "warn", "error", "debug"] as const) {
		vi.spyOn(console, level).mockImplementation((...args: unknown[]) => void calls.push(args));
	}
	const text = () => calls.map((args) => args.map((a) => (typeof a === "string" ? a : JSON.stringify(a))).join(" ")).join("\n");
	const lines = () => calls.flatMap((args) => (typeof args[0] === "string" && args[0].startsWith('{"message":"request"') ? [JSON.parse(args[0])] : []));
	return { text, lines, count: () => calls.length };
}

const front = (path: string, init: RequestInit = {}) => worker.fetch(new Request("https://relay.test" + path, init), env as unknown as Env);

describe("the native relay's request log", () => {
	it("names each request's route by its template, and never logs a tunnelled path", async () => {
		const o = await owner();
		const log = capture();
		await front("/peers/my-peer/messages", { headers: { Authorization: `Bearer ${o.key}` } });
		await front("/api/v1/devices", { headers: { "X-API-Key": o.key } });
		await front("/health");
		// Last: with a daemon connected, a tunnelled request above would wait for its answer.
		await front("/ws/relay?daemon_id=desk&install=i1", { headers: { Upgrade: "websocket", Connection: "Upgrade", "X-API-Key": o.key } });
		expect(log.text()).not.toContain(o.key);
		expect(log.text()).not.toContain("my-peer");
		expect(log.lines().map((l) => [l.class, l.route, l.method])).toEqual([
			["tunnel", "/:tunneled", "GET"],
			["api", "/api/v1/devices", "GET"],
			["health", "/health", "GET"],
			["ws", "/ws/relay", "GET"],
		]);
		const dial = log.lines()[3];
		expect(dial.daemon_id).toBe("desk");
		expect(dial.status).toBe(101);
		expect(Object.keys(dial).sort()).toEqual(["class", "daemon_id", "duration_ms", "message", "method", "outcome", "route", "status", "version"]);
		expect(log.lines().every((l) => l.outcome === "ok" && typeof l.status === "number" && typeof l.duration_ms === "number" && typeof l.version === "string")).toBe(true);
	});

	it("makes no console call at all for a URL holding a capability: a share id, a /d/ key, an ?api_key=", async () => {
		const o = await owner();
		const log = capture();
		const answers = [
			await front("/s/sh_guestcapability"),
			await front("/s/sh_guestcapability/stream"),
			await front("/s/sh_guestcapability/ask", { method: "POST", body: "{}" }),
			await front("/api/v1/share/sh_guestcapability", { method: "DELETE", headers: { "X-API-Key": o.key } }),
			await front(`/d/${o.key}/peers`),
			await front(`/peers?api_key=${o.key}`),
		];
		expect(answers.every((a) => typeof a.status === "number")).toBe(true);
		expect(log.count()).toBe(0);
	});

	it("logs nothing for a share link while the share store is down, and still answers 503", async () => {
		const log = capture();
		const down = { ...(env as unknown as Env), RELAY_DB: { prepare: () => { throw new Error("D1 down sh_guestcapability"); } } as never };
		const r = await worker.fetch(new Request("https://relay.test/s/sh_guestcapability"), down);
		expect(r.status).toBe(503);
		expect(log.count()).toBe(0);
	});

	it("keeps a key-registry outage out of the logs on a share id's URL, and logs it elsewhere", async () => {
		const log = capture();
		const down = { ...(env as unknown as Env), RELAY_DB: undefined as never };
		const key = { "X-API-Key": "rw_" + "k".repeat(40) };
		const revoke = await worker.fetch(new Request("https://relay.test/api/v1/share/sh_guestcapability", { method: "DELETE", headers: key }), down);
		expect(revoke.status).toBe(503);
		expect(log.count()).toBe(0);
		const devices = await worker.fetch(new Request("https://relay.test/api/v1/devices", { headers: key }), down);
		expect(devices.status).toBe(503);
		expect(log.text()).toContain("relay: key registry unavailable"); // the control: elsewhere it is logged
	});

	it("logs a held relay's 503 too", async () => {		const log = capture();
		const held = { ...(env as unknown as Env), RELAY_HOLD: "1" };
		const r = await worker.fetch(new Request("https://relay.test/api/v1/daemons"), held);
		expect(r.status).toBe(503);
		expect(log.lines()).toMatchObject([{ class: "api", route: "/api/v1/daemons", status: 503, outcome: "ok" }]);
	});

	it("logs an exception as a 500 line, without the error, and rethrows it", async () => {
		const o = await owner();
		const log = capture();
		// A valid key, then a missing Durable Object binding: a throw no route catches.
		const broken = { ...(env as unknown as Env), TENANT: undefined as never };
		await expect(worker.fetch(new Request("https://relay.test/api/v1/daemons", { headers: { "X-API-Key": o.key } }), broken)).rejects.toThrow();
		expect(log.lines()).toMatchObject([{ class: "api", route: "/api/v1/daemons", status: 500, outcome: "exception" }]);
		// The line is the only record: the error itself may quote the request.
		expect(log.count()).toBe(1);
		expect(JSON.parse(log.text())).toMatchObject({ message: "request", outcome: "exception" });
		expect(log.text()).not.toContain(o.key);
	});
});
