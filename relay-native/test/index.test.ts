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

	it("reports the commit it was built from (#1501)", async () => {
		const body = await (await call("/health")).json<{ status: string; commit: string; version: string }>();
		expect(body.status).toBe("ok");
		expect(body.commit).toMatch(/^([0-9a-f]{40}|unknown)$/);
		expect(body.version).not.toBe("");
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
