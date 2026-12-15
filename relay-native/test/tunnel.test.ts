// The tunnel's edges: what a dial must be, what never reaches a daemon, the
// share RPCs' fixed requests, and bodies and statuses at their limits.
import { runDurableObjectAlarm, runInDurableObject } from "cloudflare:test";
import { env } from "cloudflare:workers";
import { describe, expect, it } from "vitest";
import type { Env } from "../src/env";
import worker from "../src/index";
import * as proto from "../src/proto.gen";
import frames from "./fixtures/frames.golden.json";
import { RELAY_KEY_ENDS, RELAY_KEY_HASH } from "../src/tunnel/conn";
import { secretHash } from "../src/keys";
import type { Tenant } from "../src/tenant";
import { Budget } from "../src/tunnel/budget";
import { ownerOf } from "../src/tunnel/machines";
import { type Daemon, type Owner, call, dial, hello, keyRow, owner, waitFor } from "./daemon";

const front = (path: string, init: RequestInit = {}) => worker.fetch(new Request("https://relay.test" + path, init), env as unknown as Env);

function answer(d: Daemon, request: Record<string, unknown>, status: number, body = "") {
	d.ws.send(JSON.stringify({ type: "http_response", request_id: request.request_id, status, body: btoa(body) }));
}

describe("the Tenant's entries", () => {
	// Whoever forwards a client request (shares, MCP)
	// reaches the buffered tunnel only: the client's path never picks a dial
	// or a live stream.
	it("tunnels a /ws/relay upgrade as a request to the daemon: it never dials, and the daemon stays", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		const pending = o.stub.tunnelRequest(new Request("https://relay/ws/relay?daemon_id=desk&install=evil", { headers: { Upgrade: "websocket", Connection: "Upgrade" } }));
		const request = await waitFor(desk, proto.RelayHTTPRequest);
		expect(request.path).toBe("/ws/relay");
		answer(desk, request, 404, "no");
		const r = await pending;
		expect([r.status, r.webSocket]).toEqual([404, null]);
		expect((await o.stub.daemons()).map((d) => d.daemon_id)).toEqual(["desk"]);
		expect(desk.ws.readyState).toBe(WebSocket.OPEN);
	});

	it("never tunnels a pane path (#665), for any credential or spelling: older daemons still serve the view", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		const before = desk.frames.length;
		const paths = ["/peers/x/pane", "/peers/x/pane/", "/peers/x/pane/stream", "/peers/a%20b/pane/stream?rows=5", "/peers/x/%70ane/stream", "/peers/x/pane/anything/else"];
		const creds: RequestInit[] = [
			{ headers: { "X-API-Key": o.key } },
			{ headers: { Authorization: `Bearer ${o.key}` } },
			{ headers: { Cookie: `rw_token=${o.key}` } },
			{ headers: { "X-API-Key": "rw_" + "z".repeat(40) } },
			{},
		];
		for (const path of paths) {
			for (const init of creds) {
				for (const method of ["GET", "HEAD", "POST"]) {
					const r = await front(path, { ...init, method });
					expect([path, method, r.status]).toEqual([path, method, 404]);
				}
			}
		}
		expect(await front("/peers/x/pane/stream", { headers: { "X-API-Key": o.key } }).then((r) => r.text())).toBe("404 page not found\n");
		// The controls: a peer named "pane", a segment that only starts with
		// it, and an escaped "/" (one segment at the daemon too) still tunnel.
		for (const path of ["/peers/pane", "/peers/x/panes", "/peers/x/pane%2Fstream"]) {
			const pending = call(o, path);
			const f = await waitFor(desk, proto.RelayHTTPRequest, desk.frames.length);
			expect(f.path).toBe(path);
			answer(desk, f, 200, "ok");
			expect((await pending).status).toBe(200);
		}
		const reached = desk.frames.slice(before).filter((f) => f.type === proto.RelayHTTPRequest || f.type === proto.RelayStreamRequest).map((f) => f.path);
		expect(reached).toEqual(["/peers/pane", "/peers/x/panes", "/peers/x/pane%2Fstream"]);
	});

	it("dials only at its operation URL: a client's /ws/relay sent to fetch is 404 and replaces no one", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		const r = await o.stub.fetch("https://relay/ws/relay?daemon_id=desk&install=i1", { headers: { Upgrade: "websocket", [RELAY_KEY_HASH]: "k" } });
		expect([r.status, r.webSocket]).toEqual([404, null]);
		expect(desk.ws.readyState).toBe(WebSocket.OPEN);
	});

	it("refuses at the front door a device key's dial 403 and a dial with no daemon_id 401; the owner's daemon stays", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		const device = "rw_dev" + crypto.randomUUID().replaceAll("-", "");
		await env.RELAY_DB.prepare("INSERT INTO relay_keys(key_hash,tenant_id,key_id,origin,label,created_at) VALUES(?,?,?,?,?,?)")
			.bind(await secretHash(device), o.tenant, "key_phone", "device", "phone", Date.now() * 1e6)
			.run();
		const upgrade = { Upgrade: "websocket", Connection: "Upgrade" };
		const byDevice = await front("/ws/relay?daemon_id=desk&install=i1", { headers: { ...upgrade, "X-API-Key": device } });
		const noId = await front("/ws/relay?install=i1", { headers: { ...upgrade, "X-API-Key": o.key } });
		expect([byDevice.status, noId.status]).toEqual([403, 401]);
		expect(desk.ws.readyState).toBe(WebSocket.OPEN);
		expect((await o.stub.daemons()).map((d) => d.daemon_id)).toEqual(["desk"]);
	});

	it("opens a stream only at a stream path", async () => {
		const o = await owner();
		await dial(o, "desk", "i1");
		for (const path of ["/peers", "/peers/x/pane/stream"]) {
			const r = await o.stub.streamRequest(new Request("https://relay" + path), { hash: "k", ends: 0, recorded: true });
			expect(r.status).toBe(404);
		}
	});
});

describe("dial", () => {
	it("refuses a request that is not a WebSocket handshake 426, and leaves the daemon connected", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		const r = await o.stub.fetch("https://tenant/op/dial?daemon_id=desk&install=i1", { headers: { [RELAY_KEY_HASH]: "k" } });
		expect([r.status, await r.text()]).toEqual([426, 'WebSocket protocol violation: Connection header "" does not contain Upgrade\n']);
		expect((await o.stub.daemons()).map((d) => d.daemon_id)).toEqual(["desk"]);
		const pending = o.stub.tunnelRequest(new Request("https://relay/peers"));
		answer(desk, await waitFor(desk, "http_request"), 200, "still desk");
		expect(await (await pending).text()).toBe("still desk");
	});
});

describe("what reaches a daemon", () => {
	it("never the relay's or the client's credentials, nor a forged internal header", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		const pending = front("/peers?x=1", {
			headers: {
				Cookie: `rw_token=${o.key}`,
				Authorization: "Bearer nope",
				"X-Repowire-Machine": "desk",
				"X-Relay-Share": "forged",
				[RELAY_KEY_HASH]: "forged",
				[RELAY_KEY_ENDS]: "1",
				"X-Kept": "yes",
			},
		});
		const request = await waitFor(desk, "http_request");
		const names = Object.keys(request.headers as object).map((h) => h.toLowerCase());
		for (const name of ["cookie", "authorization", "x-api-key", "x-repowire-machine", "x-relay-share", RELAY_KEY_HASH.toLowerCase(), RELAY_KEY_ENDS.toLowerCase()]) {
			expect(names, name).not.toContain(name);
		}
		expect((request.headers as Record<string, string>)["X-Kept"]).toBe("yes");
		answer(desk, request, 200);
		await pending;
	});

	it("keeps a path's escapes, and reads X-Repowire-Timeout as Number does (intentional differences, docs/operate/relay.md)", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		const pending = front("/peers/a%2Fb%3Fc", { headers: { Cookie: `rw_token=${o.key}`, "X-Repowire-Timeout": "0x10" } });
		const request = await waitFor(desk, "http_request");
		expect([request.path, request.query_string, request.timeout_ms]).toEqual(["/peers/a%2Fb%3Fc", "", 16_000]); // Go: "/peers/a/b?c" decoded, and 30000
		answer(desk, request, 200);
		await pending;
	});

	it("takes HEAD as GET on GET routes", async () => {
		const o = await owner();
		expect(await front("/events/stream", { method: "HEAD" }).then((r) => r.status)).toBe(401);
		expect((await call(o, "/api/v1/machines", { method: "HEAD" })).status).toBe(200);
	});
});

describe("share RPCs", () => {
	it("stream the event stream with no query or headers, and use no key", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		const pending = o.stub.shareStream("");
		const request = await waitFor(desk, proto.RelayStreamRequest);
		expect(request).toMatchObject({ method: "GET", path: "/events/stream", headers: {}, query_string: "" });
		desk.ws.send(JSON.stringify({ type: proto.RelayStreamStart, request_id: request.request_id, status: 200, headers: {} }));
		const r = await pending;
		expect(r.headers.get("Content-Type")).toBe("text/event-stream");
		expect(await o.stub.keysInUse([""])).toEqual([]);
		await r.body?.cancel();
	});

	it("ask with a fresh POST /ask whose only header is its type", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		const pending = o.stub.shareAsk("desk", '{"from_peer":"guest","text":"hi","to_peer":"p"}');
		const request = await waitFor(desk, "http_request");
		expect(request).toMatchObject({ method: "POST", path: "/ask", query_string: "", headers: { "Content-Type": "application/json" }, timeout_ms: 30_000 });
		expect(Object.keys(request.headers as object)).toEqual(["Content-Type"]);
		expect(atob(request.body as string)).toBe('{"from_peer":"guest","text":"hi","to_peer":"p"}');
		answer(desk, request, 202, "queued");
		expect(await (await pending).text()).toBe("queued");
	});

	it("refuse a machine that is not connected as Go's target does", async () => {
		const o = await owner();
		await dial(o, "desk", "i1");
		const r = await o.stub.shareAsk("gone", "{}");
		expect([r.status, await r.text()]).toEqual([404, '{"detail":"Machine gone is not connected","error":"machine_offline","machine":"gone"}\n']);
	});
});

describe("limits", () => {
	it("refuses a body past the frame limit 413 without reading it all", async () => {
		const o = await owner();
		await dial(o, "desk", "i1");
		const body = new ReadableStream({
			pull(controller) {
				controller.enqueue(new Uint8Array(1 << 20)); // endless: only a capped read ends
			},
		});
		const r = await o.stub.tunnelRequest(new Request("https://relay/attachments", { method: "POST", body, duplex: "half" } as RequestInit));
		expect([r.status, await r.text()]).toEqual([413, `{"detail":"Request body is larger than the tunnel carries (${proto.RelayFrameLimit} bytes)"}\n`]);
	});

	it("drops a body the daemon sent with 204, 205 or 304", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		for (const status of [204, 205, 304]) {
			const pending = o.stub.tunnelRequest(new Request("https://relay/peers"));
			const request = await waitFor(desk, "http_request", desk.frames.length);
			answer(desk, request, status, "not allowed");
			const r = await pending;
			expect([r.status, await r.text()]).toEqual([status, ""]);
		}
	});

	it("closes a stream that starts in its key's overlap when the key ends, with nothing else armed", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		const ends = Date.now() + 100;
		await keyRow(o, "phone", { ends });
		const pending = o.stub.streamRequest(new Request("https://relay/events/stream"), { hash: "phone", ends, recorded: true });
		const request = await waitFor(desk, proto.RelayStreamRequest);
		desk.ws.send(JSON.stringify({ type: proto.RelayStreamStart, request_id: request.request_id, status: 200, headers: {} }));
		await pending;
		await scheduler.wait(150);
		await runDurableObjectAlarm(o.stub); // if it has not fired on its own already
		expect(await waitFor(desk, proto.RelayStreamCancel)).toMatchObject({ request_id: request.request_id });
	});
});

describe("owner after an alarm", () => {
	it("still knows its name when an alarm woke it", async () => {
		const o = await owner();
		await dial(o, "desk", "i1");
		await o.stub.endKey("other", Date.now() - 1);
		await runDurableObjectAlarm(o.stub);
		await runInDurableObject(o.stub, (_, state) => expect(ownerOf(state.id)).toBe(o.tenant));
		const listed = (await o.stub.machines()) as unknown as { machines: { owner: string }[] };
		expect(listed.machines.map((m) => m.owner)).toEqual([o.tenant]);
	});
});

describe("request (an MCP tool's call)", () => {
	type Answer = Awaited<ReturnType<Tenant["request"]>>;
	const served = (a: Answer) => {
		if (!("response" in a)) throw new Error(`not served: ${JSON.stringify(a)}`);
		return a;
	};
	const refusal = async (a: Answer) => {
		if (!("refused" in a)) throw new Error(`not refused: ${JSON.stringify(a)}`);
		return [a.refused.status, await a.refused.json()];
	};
	const budgetOf = (o: Owner) => runInDurableObject(o.stub, (t: Tenant) => (t as unknown as { budget: Budget }).budget.inUse);

	it("is the fixed request Go builds: the tool's method, path as given, query and JSON, and only Content-Type", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		const pending = o.stub.request("", "POST", "/asks/a%2Fb/wait", "peer_id=x", '{"timeout_seconds":15}', 15_000);
		const f = await waitFor(desk, proto.RelayHTTPRequest);
		expect(f).toMatchObject({ method: "POST", path: "/asks/a%2Fb/wait", query_string: "peer_id=x", headers: { "Content-Type": "application/json", "X-Repowire-Timeout": "25" }, timeout_ms: 25_000 });
		expect(Object.keys(f.headers as object).sort()).toEqual(["Content-Type", "X-Repowire-Timeout"]);
		expect(atob(f.body as string)).toBe('{"timeout_seconds":15}');
		answer(desk, f, 200, '{"ok":true}');
		const a = served(await pending);
		expect([a.machine, a.response.status, await a.response.text()]).toEqual(["desk", 200, '{"ok":true}']);
		expect(await budgetOf(o)).toBe(0);
	});

	it("waits the tunnel's default when the tool asks no wait, and keeps a dot segment Go would keep", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		const pending = o.stub.request("desk", "GET", "/peers/..", "", "null");
		const f = await waitFor(desk, proto.RelayHTTPRequest);
		expect([f.path, f.headers, f.timeout_ms, atob(f.body as string)]).toEqual(["/peers/..", { "Content-Type": "application/json" }, 30_000, "null"]);
		answer(desk, f, 404, "{}");
		expect(served(await pending).response.status).toBe(404);
	});

	it("refuses a method or path that could carry more than it says, before anything is sent", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		const cases: [string, string, string][] = [
			["CONNECT", "/peers", ""],
			["get", "/peers", ""],
			["GET", "peers", ""],
			["GET", "/peers/X?admin=1#", ""],
			["GET", "/peers/a#b", ""],
			["GET", "/peers\\x", ""],
			["GET", "/peers/a\r\nX-Evil: 1", ""],
			["GET", "/peers/%zz", ""],
			["GET", "/peers", "a=1#frag"],
			["GET", "/peers", "a=1\r\nb"],
		];
		for (const [method, path, query] of cases) {
			const [status] = await refusal(await o.stub.request("", method, path, query, "null"));
			expect([method, path, query, status]).toEqual([method, path, query, 400]);
		}
		expect(desk.frames.some((f) => f.type === proto.RelayHTTPRequest)).toBe(false);
		// An escaped id is a plain path.
		const pending = o.stub.request("", "GET", "/peers/a%20b%3F", "", "null");
		answer(desk, await waitFor(desk, proto.RelayHTTPRequest), 200);
		expect(served(await pending).response.status).toBe(200);
	});

	it("is buffered whatever the path: /ws/relay never dials, a stream path never streams", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		for (const path of ["/ws/relay", "/events/stream"]) {
			const before = desk.frames.length;
			const pending = o.stub.request("", "GET", path, "daemon_id=desk&install=evil", "null");
			const f = await waitFor(desk, proto.RelayHTTPRequest, before);
			expect(f.path).toBe(path);
			answer(desk, f, 200, "buffered");
			const { response } = served(await pending);
			expect([response.status, response.webSocket, await response.text()]).toEqual([200, null, "buffered"]);
		}
		expect(desk.frames.some((f) => f.type === proto.RelayStreamRequest)).toBe(false);
		expect(desk.ws.readyState).toBe(WebSocket.OPEN);
		expect((await o.stub.daemons()).map((d) => d.daemon_id)).toEqual(["desk"]);
	});

	it("picks the machine as Go's mcpMachine: named, else home, else the only one online; several and no home are the caller's to name", async () => {
		const o = await owner();
		const zed = await dial(o, "zed", "i1");
		const one = o.stub.request("", "GET", "/peers", "", "null");
		answer(zed, await waitFor(zed, proto.RelayHTTPRequest), 200);
		expect(served(await one).machine).toBe("zed");
		const alpha = await dial(o, "alpha", "i2");
		expect(await o.stub.request("", "GET", "/peers", "", "null")).toEqual({ machineRequired: ["alpha", "zed"] });
		const named = o.stub.request("alpha", "GET", "/peers", "", "null");
		answer(alpha, await waitFor(alpha, proto.RelayHTTPRequest), 200);
		expect(served(await named).machine).toBe("alpha");
		expect(await refusal(await o.stub.request("laptop", "GET", "/peers", "", "null"))).toEqual([404, { detail: "Machine laptop is not connected", error: "machine_offline", machine: "laptop" }]);
		await hello(zed, true); // zed becomes home
		const home = o.stub.request("", "GET", "/peers", "", "null");
		answer(zed, await waitFor(zed, proto.RelayHTTPRequest, zed.frames.length - 1), 200);
		expect(served(await home).machine).toBe("zed");
	});

	it("holds the body budget only while it waits: released on an answer, a timeout and a lost daemon", async () => {
		const o = await owner();
		let desk = await dial(o, "desk", "i1");
		await runInDurableObject(o.stub, (t: Tenant) => {
			(t as unknown as { tunnelTimeoutMs: number }).tunnelTimeoutMs = 100;
		});
		const timedOut = served(await o.stub.request("", "POST", "/notify", "", '{"text":"x"}'));
		expect([timedOut.response.status, await budgetOf(o)]).toEqual([504, 0]);
		const lost = o.stub.request("", "POST", "/notify", "", '{"text":"y"}');
		await waitFor(desk, proto.RelayHTTPRequest, 1);
		desk.ws.close(1000);
		expect([served(await lost).response.status, await budgetOf(o)]).toEqual([502, 0]);
		desk = await dial(o, "desk", "i1");
		await runInDurableObject(o.stub, (t: Tenant) => {
			(t as unknown as { budget: Budget }).budget = new Budget(100);
		});
		const over = served(await o.stub.request("", "POST", "/notify", "", JSON.stringify({ text: "x".repeat(200) })));
		expect([over.response.status, await budgetOf(o)]).toEqual([429, 0]);
	});
});

describe("frames on the wire", () => {
	// The Go relay's frames, captured from it (daemon-go/relayserver
	// frames_golden_test.go): every frame there is a map, so json.Marshal
	// sorts its keys, nested maps' too, and the daemon sees the same bytes
	// from either relay.
	const golden = Object.fromEntries((frames as { name: string; raw: string }[]).map((c) => [c.name, c.raw]));

	it("match the Go relay's bytes: keys sorted, headers included", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		const raw: string[] = [];
		desk.ws.addEventListener("message", (e) => raw.push(e.data as string));
		await hello(desk, true);
		expect(raw.find((t) => t.includes("machine_hello_ack"))).toBe(golden["machine_hello_ack, home elected"]);
		const headers = { "X-Zeta": "z", Accept: "a", "Content-Type": "text/plain;charset=UTF-8", "User-Agent": "golden", "Accept-Encoding": "identity", "Content-Length": "2" };
		const pending = o.stub.tunnelRequest(new Request("https://relay/peers?b=2", { method: "POST", headers, body: "hi" }));
		const f = await waitFor(desk, proto.RelayHTTPRequest);
		const text = raw.find((t) => t.includes('"http_request"'))!;
		expect(text.replace(String(f.request_id), "REQ")).toBe(golden["http_request with a body and unordered headers"]);
		answer(desk, f, 200);
		await pending;
	});
});
