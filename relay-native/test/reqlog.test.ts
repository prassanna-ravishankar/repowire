// One request-log line per request, the same shape as stage 1's
// (deploy/cloudflare/src/reqlog.ts, imported here): the route by its
// template only. Production has invocation logs off, because a legacy dial's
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
	it("names each request's route by its template, and never logs a key, a share id or a tunnelled path", async () => {
		const o = await owner();
		const log = capture();
		await front(`/d/${o.key}/peers?api_key=${o.key}`);
		await front("/s/sh_secretshareid/ask", { method: "POST", body: "{}" });
		await front("/peers/my-peer/messages", { headers: { Authorization: `Bearer ${o.key}` } });
		await front("/api/v1/devices", { headers: { "X-API-Key": o.key } });
		await front("/health");
		// Last: with a daemon connected, a tunnelled request above would wait for its answer.
		await front(`/ws/relay?daemon_id=desk&install=i1&api_key=${o.key}`, { headers: { Upgrade: "websocket", Connection: "Upgrade" } });
		expect(log.text()).not.toContain(o.key);
		expect(log.text()).not.toContain("sh_secretshareid");
		expect(log.text()).not.toContain("my-peer");
		expect(log.lines().map((l) => [l.class, l.route, l.method])).toEqual([
			["legacy_d", "/d/:redacted/...", "GET"],
			["share", "/s/:share_id/ask", "POST"],
			["tunnel", "/:tunneled", "GET"],
			["api", "/api/v1/devices", "GET"],
			["health", "/health", "GET"],
			["ws", "/ws/relay", "GET"],
		]);
		const dial = log.lines()[5];
		expect(dial.daemon_id).toBe("desk");
		expect(Object.keys(dial).sort()).toEqual(["class", "daemon_id", "duration_ms", "message", "method", "outcome", "route", "status", "version"]);
		expect(dial.status).toBe(101);
		expect(log.lines().every((l) => l.outcome === "ok" && typeof l.status === "number" && typeof l.duration_ms === "number" && typeof l.version === "string")).toBe(true);
	});

	it("logs a held relay's 503 too", async () => {
		const log = capture();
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
