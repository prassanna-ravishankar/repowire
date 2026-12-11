// Lane B: /d/{token}/{path...}, old clients' key-in-path tunnel, through the
// Worker into a real Tenant with a daemon dialled in. The route reaches only
// the buffered tunnel: no key, a device's included, can dial or open a live
// stream through it.
import { env } from "cloudflare:workers";
import { describe, expect, it } from "vitest";
import type { Env } from "../src/env";
import worker from "../src/index";
import * as proto from "../src/proto.gen";
import { type Daemon, dial, owner, waitFor } from "./daemon";

const front = (path: string, init: RequestInit = {}) => worker.fetch(new Request("https://relay.test" + path, init), env as unknown as Env);

function answer(d: Daemon, request: Record<string, unknown>, status: number, body = "") {
	d.ws.send(JSON.stringify({ type: "http_response", request_id: request.request_id, status, body: btoa(body) }));
}

// deviceOf records a paired device's key in the owner's tenant.
async function deviceOf(tenant: string): Promise<string> {
	const key = "rw_dev" + crypto.randomUUID().replaceAll("-", "");
	const { secretHash } = await import("../src/keys");
	await env.RELAY_DB.prepare("INSERT INTO relay_keys(key_hash,tenant_id,key_id,origin,label,created_at) VALUES(?,?,?,?,?,?)")
		.bind(await secretHash(key), tenant, "key_" + crypto.randomUUID(), "device", "phone", Date.now() * 1e6)
		.run();
	return key;
}

describe("legacy /d/{token}/ tunnel", () => {
	it("tunnels the rest of the path, its query and body to the key's daemon", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		const pending = front(`/d/${o.key}/peers/a%2Fb?x=1`, { method: "POST", body: "hi" });
		const request = await waitFor(desk, proto.RelayHTTPRequest);
		expect([request.method, request.path, request.query_string, atob(request.body as string)]).toEqual(["POST", "/peers/a%2Fb", "x=1", "hi"]);
		answer(desk, request, 200, "from the daemon");
		const r = await pending;
		expect([r.status, await r.text()]).toEqual([200, "from the daemon"]);
	});

	it("never dials for a device key: the owner's daemon stays connected", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		const device = await deviceOf(o.tenant);
		const pending = front(`/d/${device}/ws/relay?daemon_id=desk&install=evil`, { headers: { Upgrade: "websocket", Connection: "Upgrade" } });
		const request = await waitFor(desk, proto.RelayHTTPRequest);
		expect(request.path).toBe("/ws/relay");
		answer(desk, request, 404, "no");
		const r = await pending;
		expect([r.status, r.webSocket]).toEqual([404, null]);
		expect((await o.stub.daemons()).map((d) => d.daemon_id)).toEqual(["desk"]);
		expect(desk.ws.readyState).toBe(WebSocket.OPEN);
	});

	it("buffers a pane stream path: one request, never a live stream", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		const pending = front(`/d/${o.key}/peers/x/pane/stream`);
		const request = await waitFor(desk, proto.RelayHTTPRequest);
		expect(request.path).toBe("/peers/x/pane/stream");
		expect(desk.frames.some((f) => f.type === proto.RelayStreamRequest)).toBe(false);
		answer(desk, request, 200, "snapshot");
		expect(await (await pending).text()).toBe("snapshot");
	});

	it("refuses a bad key with Go's 401, and a path without a slash after it is 404", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		const bad = await front("/d/rw_short/peers");
		expect([bad.status, await bad.text()]).toEqual([401, '{"detail":"Invalid API key"}\n']);
		expect((await front("/d/rw_" + "x".repeat(40))).status).toBe(404);
		expect(desk.frames.some((f) => f.type === proto.RelayHTTPRequest)).toBe(false);
	});
});
