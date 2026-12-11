// Machines: hello, home election, GET/PUT /api/v1/machines and request
// targeting, compared byte for byte with what the Go relay writes.
import { runDurableObjectAlarm, runInDurableObject } from "cloudflare:test";
import { env } from "cloudflare:workers";
import { describe, expect, it } from "vitest";
import type { Env } from "../src/env";
import worker from "../src/index";
import { secretHash } from "../src/keys";
import type { Tenant } from "../src/tenant";
import { RELAY_KEY_HASH } from "../src/tunnel/conn";
import { HomeStore, ownerOf } from "../src/tunnel/machines";
import { encodeQuery, parseQuery } from "../src/tunnel/query";

type Daemon = { ws: WebSocket; frames: Record<string, unknown>[]; closed: Promise<number> };
type Owner = { key: string; tenant: string; stub: DurableObjectStub<Tenant> };

async function owner(): Promise<Owner> {
	const key = "rw_machines-" + crypto.randomUUID().replaceAll("-", "");
	const tenant = "token-" + (await secretHash(key));
	return { key, tenant, stub: env.TENANT.getByName(tenant) };
}

function call(o: Owner, path: string, init: RequestInit = {}): Promise<Response> {
	const headers = new Headers(init.headers);
	headers.set("X-API-Key", o.key);
	return worker.fetch(new Request("https://relay.test" + path, { ...init, headers }), env as unknown as Env);
}

async function dial(o: Owner, daemon: string, install: string): Promise<Daemon> {
	const r = await o.stub.fetch(`https://relay/ws/relay?daemon_id=${daemon}&install=${install}`, {
		headers: { Upgrade: "websocket", [RELAY_KEY_HASH]: "k" },
	});
	expect(r.status).toBe(101);
	const ws = r.webSocket!;
	const frames: Record<string, unknown>[] = [];
	const closed = new Promise<number>((resolve) => ws.addEventListener("close", (e) => resolve(e.code)));
	ws.addEventListener("message", (e) => frames.push(JSON.parse(e.data as string)));
	ws.accept();
	return { ws, frames, closed };
}

// hello sends machine_hello and waits for the ack it answers with.
async function hello(d: Daemon, inbox: boolean, extra: Record<string, unknown> = {}): Promise<Record<string, unknown>> {
	const before = d.frames.length;
	d.ws.send(JSON.stringify({ type: "machine_hello", backends: ["claude-code"], capabilities: { inbox }, ...extra }));
	return waitFor(d, "machine_hello_ack", before);
}

async function waitFor(d: Daemon, type: string, after = 0): Promise<Record<string, unknown>> {
	for (let i = 0; i < 100; i++) {
		const f = d.frames.slice(after).find((f) => f.type === type);
		if (f) return f;
		await scheduler.wait(10);
	}
	throw new Error(`no ${type} frame`);
}

async function leave(d: Daemon): Promise<void> {
	d.ws.close(1000);
	await d.closed;
	await scheduler.wait(20);
}

async function homeOf(o: Owner): Promise<string> {
	return ((await (await call(o, "/api/v1/machines")).json()) as { home_id: string }).home_id;
}

// at hides connected_at and home_seen_at, the only values a test cannot know.
const at = (text: string) => text.replace(/"(connected_at|home_seen_at)":"[^"]+"/g, '"$1":"T"');

describe("home election", () => {
	it("never elects a machine without an inbox; the first with one becomes home", async () => {
		const o = await owner();
		const cli = await dial(o, "cli", "i0");
		expect(await hello(cli, false)).toEqual({ type: "machine_hello_ack", id: "cli", home: false, home_id: "" });
		const desk = await dial(o, "desk", "i1");
		expect(await hello(desk, true)).toEqual({ type: "machine_hello_ack", id: "desk", home: true, home_id: "desk" });
		expect((await waitFor(cli, "machine_hello_ack", 1)).home_id).toBe("desk"); // a move is announced to every machine
	});

	it("keeps home on a machine that reconnects, though another with an inbox said hello meanwhile", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		await hello(desk, true);
		await leave(desk);
		const laptop = await dial(o, "laptop", "i2");
		expect((await hello(laptop, true)).home_id).toBe("desk");
		const back = await dial(o, "desk", "i1");
		expect(await hello(back, true)).toMatchObject({ home: true, home_id: "desk" });
		expect(await homeOf(o)).toBe("desk");
	});

	it("lets a renamed host (same install, new id) take its home over", async () => {
		const o = await owner();
		const old = await dial(o, "desk", "install-1");
		await hello(old, true);
		await leave(old);
		const renamed = await dial(o, "desk-2", "install-1");
		expect(await hello(renamed, true)).toMatchObject({ home: true, home_id: "desk-2" });
	});

	it("keeps home across a restart of the object (stored, not in memory)", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		await hello(desk, true);
		await runInDurableObject(o.stub, (_, state) => {
			expect(new HomeStore(state.storage.sql).get()).toMatchObject({ machine: "desk", install: "i1" });
		});
	});
});

describe("GET /api/v1/machines", () => {
	it("lists each machine in Go's field order, owner and home marked", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		await hello(desk, true, { version: "0.24.1", schema: 3, capabilities: { inbox: true, spawn: true, off: false } });
		await dial(o, "box", "i2"); // too old to say hello
		const r = await call(o, "/api/v1/machines");
		expect(r.status).toBe(200);
		expect(r.headers.get("Content-Type")).toBe("application/json");
		expect(at(await r.text())).toBe(
			`{"machines":[` +
				`{"id":"box","owner":"${o.tenant}","kind":"daemon","backends":[],"capabilities":{},"home":false,"connected_at":"T"},` +
				`{"id":"desk","owner":"${o.tenant}","kind":"daemon","backends":["claude-code"],"capabilities":{"inbox":true,"spawn":true},"version":"0.24.1","schema":3,"home":true,"connected_at":"T"}` +
				`],"home_id":"desk","home_seen_at":"T"}\n`,
		);
	});
});

describe("PUT /api/v1/machines/home", () => {
	const put = (o: Owner, body: string) => call(o, "/api/v1/machines/home", { method: "PUT", body, headers: { "Content-Type": "application/json" } });

	it("moves home to an online machine with an inbox and tells every machine", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		await hello(desk, true);
		const laptop = await dial(o, "laptop", "i2");
		const seen = laptop.frames.length;
		await hello(laptop, true);
		const r = await put(o, '{"id":"laptop"}');
		expect([r.status, await r.text()]).toEqual([200, '{"home_id":"laptop","ok":true}\n']);
		expect(await waitFor(laptop, "machine_hello_ack", seen + 1)).toMatchObject({ home: true, home_id: "laptop" });
		expect(await homeOf(o)).toBe("laptop");
	});

	it("refuses in Go's words: 400 with no id, 404 offline, 409 no inbox", async () => {
		const o = await owner();
		const cli = await dial(o, "cli", "i0");
		await hello(cli, false);
		const answers = [];
		for (const body of ['{"id":"  "}', "not json", '{"id":"gone"}', '{"id":"cli"}']) {
			const r = await put(o, body);
			answers.push([r.status, await r.text()]);
		}
		expect(answers).toEqual([
			[400, '{"detail":"id is required"}\n'],
			[400, '{"detail":"id is required"}\n'],
			[404, '{"detail":"Machine gone is not connected","error":"machine_offline","machine":"gone"}\n'],
			[409, '{"detail":"Machine cli has no inbox, so it cannot be home"}\n'],
		]);
	});
});

describe("targeting", () => {
	it("prefers the header over ?machine=, and neither reaches the daemon", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		await hello(desk, true);
		const laptop = await dial(o, "laptop", "i2");
		const answer = o.stub.fetch("https://relay/peers?z=1&machine=desk&a=2", { headers: { "X-Repowire-Machine": "laptop" } });
		const request = await waitFor(laptop, "http_request");
		expect(request.query_string).toBe("a=2&z=1");
		expect(Object.keys(request.headers as object).map((h) => h.toLowerCase())).not.toContain("x-repowire-machine");
		expect(desk.frames.some((f) => f.type === "http_request")).toBe(false);
		laptop.ws.send(JSON.stringify({ type: "http_response", request_id: request.request_id, status: 200, body: btoa("laptop") }));
		expect(await (await answer).text()).toBe("laptop");
	});

	it("answers an unknown machine 404 machine_offline, byte for byte", async () => {
		const o = await owner();
		await dial(o, "desk", "i1");
		const r = await o.stub.fetch("https://relay/peers?machine=%3Cnope%3E");
		expect([r.status, await r.text()]).toEqual([404, '{"detail":"Machine \\u003cnope\\u003e is not connected","error":"machine_offline","machine":"\\u003cnope\\u003e"}\n']);
	});

	it("never sends a request for an offline home to another machine: 503 home_offline", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		await hello(desk, true);
		await leave(desk);
		await dial(o, "laptop", "i2");
		const r = await o.stub.fetch("https://relay/peers");
		expect(r.status).toBe(503);
		const text = (await r.text()).replace(/last seen [^)]+\)/, "last seen T)");
		expect(at(text)).toBe(
			'{"detail":"Home machine desk is offline (last seen T). Name one of the online machines, or move home (repowire machines home MACHINE_ID).",' +
				'"error":"home_offline","home_id":"desk","home_seen_at":"T","machines":["laptop"]}\n',
		);
	});
});

describe("query rewrite", () => {
	const rewrite = (raw: string) => {
		const q = parseQuery(raw);
		q.delete("machine");
		return encodeQuery(q);
	};

	it("is Go's Values.Encode: sorted keys, values in order, QueryEscape", () => {
		expect(rewrite("z=1&machine=desk&a=2&a=1&k")).toBe("a=2&a=1&k=&z=1");
		expect(rewrite("q=a*b~c&s=x+y%20z&e=%3C%2f")).toBe("e=%3C%2F&q=a%2Ab~c&s=x+y+z");
	});

	it("drops what Go's ParseQuery drops: a pair with ; or a bad escape, empty pairs", () => {
		expect(rewrite("a=1;b=2&c=%zz&%=1&&d=4&machine=x")).toBe("d=4");
	});

	it("leaves a query naming no machine untouched end to end", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		const answer = o.stub.fetch("https://relay/peers?b=a*b&a=1");
		const request = await waitFor(desk, "http_request");
		expect(request.query_string).toBe("b=a*b&a=1");
		desk.ws.send(JSON.stringify({ type: "http_response", request_id: request.request_id, status: 204 }));
		await answer;
	});
});

describe("owner", () => {
	it("is the object's name, and an object reached without one refuses to list", async () => {
		const o = await owner();
		await runInDurableObject(o.stub, (_, state) => expect(ownerOf(state.id)).toBe(o.tenant));
		expect(() => ownerOf({ ...env.TENANT.newUniqueId(), name: undefined } as DurableObjectId)).toThrow("Tenant addressed without a name");
	});
});

describe("disconnects", () => {
	it("notes when home left, even when its key ended (4001)", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		await hello(desk, true);
		await runInDurableObject(o.stub, (_, state) => {
			const homes = new HomeStore(state.storage.sql);
			homes.put({ ...homes.get(), seenAt: 1 });
		});
		await o.stub.endKey("k", Date.now() - 1);
		await runDurableObjectAlarm(o.stub);
		expect(await desk.closed).toBe(4001);
		await runInDurableObject(o.stub, (_, state) => {
			expect(new HomeStore(state.storage.sql).get().seenAt).toBeGreaterThan(1);
		});
	});

	it("writes frames as Go does, HTML characters escaped", async () => {
		const o = await owner();
		const d = await dial(o, "a%3Cb", "i1");
		const raw: string[] = [];
		d.ws.addEventListener("message", (e) => raw.push(e.data as string));
		await hello(d, true);
		expect(raw.find((t) => t.includes("machine_hello_ack"))).toContain('"id":"a\\u003cb"');
	});
});
