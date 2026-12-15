// The Tenant's dial contract, registry and key ends, against the object
// itself in workerd.
import { runDurableObjectAlarm, runInDurableObject } from "cloudflare:test";
import { env } from "cloudflare:workers";
import { describe, expect, it } from "vitest";
import type { Tenant } from "../src/tenant";
import { RELAY_KEY_ENDS, RELAY_KEY_HASH } from "../src/tunnel/conn";
import { keyRow } from "./daemon";

type Daemon = { ws: WebSocket; frames: Record<string, unknown>[]; closed: Promise<{ code: number; reason: string }> };

function tenant(): DurableObjectStub<Tenant> {
	return env.TENANT.getByName("token-test-" + crypto.randomUUID());
}

async function dialResponse(stub: DurableObjectStub<Tenant>, daemon: string, install: string, keyHash = "k1", ends = 0): Promise<Response> {
	const headers: Record<string, string> = { Upgrade: "websocket", [RELAY_KEY_HASH]: keyHash };
	if (ends) headers[RELAY_KEY_ENDS] = String(ends);
	return stub.fetch(`https://tenant/op/dial?daemon_id=${encodeURIComponent(daemon)}&install=${install}`, { headers });
}

async function dial(stub: DurableObjectStub<Tenant>, daemon: string, install: string, keyHash = "k1", ends = 0): Promise<Daemon> {
	const response = await dialResponse(stub, daemon, install, keyHash, ends);
	expect(response.status).toBe(101);
	const ws = response.webSocket!;
	const frames: Record<string, unknown>[] = [];
	const closed = new Promise<{ code: number; reason: string }>((resolve) => ws.addEventListener("close", (e) => resolve({ code: e.code, reason: e.reason })));
	ws.addEventListener("message", (e) => {
		frames.push(JSON.parse(e.data as string));
	});
	ws.accept();
	return { ws, frames, closed };
}

async function frame(d: Daemon, type: string): Promise<Record<string, unknown>> {
	for (let i = 0; i < 100; i++) {
		const f = d.frames.find((f) => f.type === type);
		if (f) return f;
		await scheduler.wait(10);
	}
	throw new Error(`no ${type} frame`);
}

describe("dial", () => {
	it("refuses another install holding the id with Go's exact 409", async () => {
		const stub = tenant();
		await dial(stub, "<desk>", "one");
		const r = await dialResponse(stub, "<desk>", "two");
		expect(r.status).toBe(409);
		expect(r.headers.get("Content-Type")).toBe("application/json");
		expect(await r.text()).toBe(
			'{"detail":"Another machine is connected as \\u003cdesk\\u003e; give this machine another name (its hostname)","error":"machine_id_taken","machine":"\\u003cdesk\\u003e"}\n',
		);
	});

	it("lets the same install replace its socket, which closes 4000, and lists it once", async () => {
		const stub = tenant();
		const old = await dial(stub, "desk", "one");
		await dial(stub, "desk", "one");
		await dial(stub, "beta", "");
		expect(await old.closed).toEqual({ code: 4000, reason: "Replaced by new connection" });
		const rows = await stub.daemons();
		expect(rows.map((r) => r.daemon_id)).toEqual(["beta", "desk"]);
		expect(Object.keys(rows[0])).toEqual(["connected_at", "daemon_id"]);
		expect(rows[0].connected_at).toMatch(/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d*[1-9])?Z$/);
	});

	it("takes a reply only from the connection the request went to", async () => {
		const stub = tenant();
		const desk = await dial(stub, "desk", "one");
		const other = await dial(stub, "other", "two");
		const answer = stub.tunnelRequest(new Request("https://relay/peers?machine=desk"));
		const request = await frame(desk, "http_request");
		other.ws.send(JSON.stringify({ type: "http_response", request_id: request.request_id, status: 200, body: btoa("forged") }));
		await scheduler.wait(50);
		desk.ws.send(JSON.stringify({ type: "http_response", request_id: request.request_id, status: 200, body: btoa("desk") }));
		expect(await (await answer).text()).toBe("desk");
	});

	it("fails a request in flight on the replaced socket with 502", async () => {
		const stub = tenant();
		const old = await dial(stub, "desk", "one");
		const answer = stub.tunnelRequest(new Request("https://relay/peers"));
		await frame(old, "http_request");
		await dial(stub, "desk", "one");
		const r = await answer;
		expect(r.status).toBe(502);
		expect(await r.text()).toBe('{"detail":"Daemon disconnected"}\n');
	});
});

describe("registry", () => {
	it("closes a socket from before the registry (no Conn) 1012 on the next lookup", async () => {
		const stub = tenant();
		await runInDurableObject(stub, (_, state) => {
			const [, server] = Object.values(new WebSocketPair());
			state.acceptWebSocket(server, ["desk"]); // as L0 accepted them
		});
		expect(await stub.daemons()).toEqual([]);
		await runInDurableObject(stub, (_, state) => {
			expect(state.getWebSockets()[0].readyState).toBe(WebSocket.CLOSING);
		});
	});
});

describe("keysInUse", () => {
	it("names the hashes with a live socket or stream", async () => {
		const stub = tenant();
		const desk = await dial(stub, "desk", "", "daemon-key");
		const answer = stub.streamRequest(new Request("https://relay/events/stream"), { hash: "phone-key", ends: 0, recorded: true });
		const request = await frame(desk, "http_stream_request");
		desk.ws.send(JSON.stringify({ type: "http_stream_start", request_id: request.request_id, status: 200, headers: {} }));
		await answer;
		expect(await stub.keysInUse(["phone-key", "daemon-key", "idle-key"])).toEqual(["phone-key", "daemon-key"]);
		desk.ws.close(1000);
		await desk.closed;
		await scheduler.wait(50);
		expect(await stub.keysInUse(["phone-key", "daemon-key"])).toEqual([]);
	});
});

describe("hasTarget", () => {
	it("is Go's target: named, else home, never past an offline home", async () => {
		const stub = tenant();
		expect(await stub.hasTarget("")).toBe(false);
		const desk = await dial(stub, "desk", "one");
		const laptop = await dial(stub, "laptop", "two");
		expect(await stub.hasTarget("")).toBe(true); // no home yet: the earliest connected
		expect(await stub.hasTarget("laptop")).toBe(true);
		expect(await stub.hasTarget("zz")).toBe(false);
		desk.ws.send(JSON.stringify({ type: "machine_hello", capabilities: { inbox: true } }));
		await frame(desk, "machine_hello_ack");
		desk.ws.close();
		await desk.closed;
		await scheduler.wait(50);
		expect(await stub.hasTarget("")).toBe(false); // home is offline
		expect(await stub.hasTarget(" laptop ")).toBe(true);
		laptop.ws.close();
	});
});

describe("machine_request", () => {
	const ask = (d: Daemon, frame: Record<string, unknown>) => d.ws.send(JSON.stringify({ type: "machine_request", method: "POST", ...frame }));
	const answered = async (d: Daemon, id: string) => {
		for (let i = 0; i < 200; i++) {
			const f = d.frames.find((f) => f.type === "machine_response" && f.id === id);
			if (f) return { status: f.status, body: atob(f.body as string) };
			await scheduler.wait(10);
		}
		throw new Error(`no machine_response ${id}`);
	};

	it("re-issues to the named machine and answers the source", async () => {
		const stub = tenant();
		const alpha = await dial(stub, "alpha", "a");
		const beta = await dial(stub, "beta", "b");
		ask(alpha, { id: "m1", machine: "beta", path: "/remote/ping", body: btoa("hi") });
		const remote = await frame(beta, "remote_request");
		expect(remote).toMatchObject({ from_machine: "alpha", method: "POST", path: "/remote/ping", body: btoa("hi") });
		expect(String(remote.request_id)).toMatch(/^mreq_/);
		alpha.ws.send(JSON.stringify({ type: "http_response", request_id: remote.request_id, status: 200, body: btoa("forged") }));
		// A round trip on alpha's socket after the forgery: its frames are
		// handled in order, so the forgery has been seen (and dropped) before
		// beta answers.
		alpha.ws.send(JSON.stringify({ type: "machine_list", id: "barrier" }));
		await answered(alpha, "barrier");
		expect(alpha.frames.some((f) => f.type === "machine_response" && f.id === "m1")).toBe(false);
		beta.ws.send(JSON.stringify({ type: "http_response", request_id: remote.request_id, status: 201, body: btoa("pong") }));
		expect(await answered(alpha, "m1")).toEqual({ status: 201, body: "pong" });
	});

	it("refuses what Go refuses, in Go's words", async () => {
		const stub = tenant();
		const alpha = await dial(stub, "alpha", "a");
		await dial(stub, "beta", "b");
		ask(alpha, { id: "self", machine: "alpha", path: "/remote/x" });
		ask(alpha, { id: "path", machine: "beta", path: "/remote/../peers" });
		ask(alpha, { id: "gone", machine: "zz", path: "/remote/x" });
		expect(await answered(alpha, "self")).toEqual({ status: 400, body: '{"detail":"machine must name another machine"}' });
		expect(await answered(alpha, "path")).toEqual({ status: 403, body: '{"detail":"only /remote/ paths cross machines"}' });
		expect(await answered(alpha, "gone")).toEqual({ status: 404, body: '{"detail":"machine offline"}' });
	});

	it("refuses a duplicate id in flight with 409, and fails 502 when the target goes", async () => {
		const stub = tenant();
		const alpha = await dial(stub, "alpha", "a");
		const beta = await dial(stub, "beta", "b");
		ask(alpha, { id: "dup", machine: "beta", path: "/remote/slow" });
		await frame(beta, "remote_request");
		ask(alpha, { id: "dup", machine: "beta", path: "/remote/slow" });
		expect(await answered(alpha, "dup")).toEqual({ status: 409, body: '{"detail":"request id already in flight"}' });
		alpha.frames.length = 0;
		beta.ws.close(1000);
		expect(await answered(alpha, "dup")).toEqual({ status: 502, body: '{"detail":"machine disconnected"}' });
	});

	it("lists the other machines and describes every one", async () => {
		const stub = tenant();
		const alpha = await dial(stub, "alpha", "a");
		await dial(stub, "beta", "b");
		alpha.ws.send(JSON.stringify({ type: "machine_list", id: "l1" }));
		const listed = await answered(alpha, "l1");
		expect(listed.status).toBe(200);
		const body = JSON.parse(listed.body);
		expect(Object.keys(body)).toEqual(["machines", "descriptors", "home_id"]);
		expect(body.machines).toEqual(["beta"]);
		expect(body.descriptors.map((d: { id: string }) => d.id)).toEqual(["alpha", "beta"]);
	});
});

describe("endKey", () => {
	it("ends the key's event streams and cancels them at the daemon", async () => {
		const stub = tenant();
		const desk = await dial(stub, "desk", "", "daemon-key");
		const answer = stub.streamRequest(new Request("https://relay/events/stream"), { hash: "phone-key", ends: 0, recorded: true });
		const request = await frame(desk, "http_stream_request");
		desk.ws.send(JSON.stringify({ type: "http_stream_start", request_id: request.request_id, status: 200, headers: {} }));
		const body = (await answer).text();
		await keyRow({ tenant: "t" }, "phone-key", { revoked: true }); // the alarm cuts only what the registry has ended
		await stub.endKey("phone-key", Date.now() - 1);
		await runDurableObjectAlarm(stub);
		expect(await body).toBe("");
		expect((await frame(desk, "http_stream_cancel")).request_id).toBe(request.request_id);
		expect((await stub.daemons()).map((r) => r.daemon_id)).toEqual(["desk"]); // the daemon's own key lives on
		desk.ws.close();
	});

	it("closes every key due in one alarm with 4001", async () => {
		const stub = tenant();
		const a = await dial(stub, "a", "", "k1");
		const b = await dial(stub, "b", "", "k2");
		const c = await dial(stub, "c", "", "k3");
		await keyRow({ tenant: "t" }, "k1", { revoked: true });
		await keyRow({ tenant: "t" }, "k2", { ends: Date.now() - 1000 });
		await stub.endKey("k1", Date.now() - 1);
		await stub.endKey("k2", Date.now() - 1);
		expect(await runDurableObjectAlarm(stub)).toBe(true);
		expect(await a.closed).toEqual({ code: 4001, reason: "relay key expired or revoked" });
		expect(await b.closed).toEqual({ code: 4001, reason: "relay key expired or revoked" });
		expect((await stub.daemons()).map((r) => r.daemon_id)).toEqual(["c"]);
		// No key end is left to fire. The sweep the ends armed (their keys were
		// in use) runs once more, finds c's key unrecorded with no end, and stops.
		await runInDurableObject(stub, async (_, state) => {
			expect(state.storage.sql.exec("SELECT kind FROM alarms").toArray()).toEqual([{ kind: "sweep" }]);
			state.storage.sql.exec("UPDATE alarms SET at = ?", Date.now() - 1);
		});
		await runDurableObjectAlarm(stub);
		await runInDurableObject(stub, async (_, state) => {
			expect(state.storage.sql.exec("SELECT kind FROM alarms").toArray()).toEqual([]);
		});
		c.ws.close();
	});

	it("never pushes a key's end back, and arms the earliest", async () => {
		const stub = tenant();
		const soon = Date.now() + 60_000;
		await stub.endKey("k1", soon);
		await stub.endKey("k1", soon + 3_600_000);
		await stub.endKey("k2", soon + 120_000);
		await runInDurableObject(stub, async (_, state) => {
			expect(state.storage.sql.exec("SELECT at FROM alarms WHERE kind = 'endKey' AND key = 'k1'").one().at).toBe(soon);
			expect(await state.storage.getAlarm()).toBe(soon);
		});
	});

	it("leaves a key's replacement alone when the replaced socket's key ends", async () => {
		const stub = tenant();
		const old = await dial(stub, "desk", "one", "k1");
		const now = await dial(stub, "desk", "one", "k2");
		expect((await old.closed).code).toBe(4000);
		await stub.endKey("k1", Date.now() - 1);
		await runDurableObjectAlarm(stub);
		expect((await stub.daemons()).map((r) => r.daemon_id)).toEqual(["desk"]);
		now.ws.close();
	});

	it("arms a key's end at dial when the key is in its overlap", async () => {
		const stub = tenant();
		const ends = Date.now() + 30_000;
		const d = await dial(stub, "desk", "", "k1", ends);
		await runInDurableObject(stub, async (_, state) => {
			expect(await state.storage.getAlarm()).toBe(ends);
		});
		d.ws.close();
	});
});

// An invented key is a tenant (any well-formed key is, as in Go), so every
// route that wakes one must leave nothing stored for a tenant that never had
// a daemon: storage kept per invented key would grow without bound.
describe("a tenant that never had a daemon", () => {
	it("stores nothing, whichever route woke it", async () => {
		const { default: worker } = await import("../src/index");
		const { secretHash } = await import("../src/keys");
		const key = "rw_stored-" + crypto.randomUUID().replaceAll("-", "");
		const E = env as unknown as import("../src/env").Env;
		const get = (path: string, headers: Record<string, string> = { Authorization: `Bearer ${key}` }) => worker.fetch(new Request("https://relay.test" + path, { headers }), E);
		const answers = [
			(await get("/api/v1/daemons")).status,
			(await get("/api/v1/machines")).status,
			(await get("/peers")).status,
			(await get(`/d/${key}/peers`, {})).status,
			(await worker.fetch(new Request("https://relay.test/api/v1/machines/home", { method: "PUT", headers: { Authorization: `Bearer ${key}` }, body: '{"id":"desk"}' }), E)).status,
		];
		expect(answers).toEqual([200, 200, 502, 502, 404]); // Go's, for a tenant with no daemon
		const stub = env.TENANT.getByName("token-" + (await secretHash(key)));
		const stored = await runInDurableObject(stub, (_o, state) => ({
			tables: state.storage.sql.exec<{ name: string }>("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE '\\_cf\\_%' ESCAPE '\\' AND name NOT LIKE 'sqlite\\_%' ESCAPE '\\'").toArray().map((r) => r.name),
			kv: [...state.storage.kv.list()].length,
		}));
		expect(stored).toEqual({ tables: [], kv: 0 });
	});
});
