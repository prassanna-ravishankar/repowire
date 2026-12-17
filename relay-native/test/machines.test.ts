// Machines: hello, home election, GET/PUT /api/v1/machines and request
// targeting, compared byte for byte with what the Go relay writes.
import { runDurableObjectAlarm, runInDurableObject } from "cloudflare:test";
import { env } from "cloudflare:workers";
import { describe, expect, it } from "vitest";
import type { Env } from "../src/env";
import worker from "../src/index";
import { HomeStore, ownerOf } from "../src/tunnel/machines";
import { encodeQuery, parseQuery } from "../src/tunnel/query";
import { type Owner, call, dial, hello, keyRow, leave, owner, waitFor } from "./daemon";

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

describe("a home that cannot be settled", () => {
	it("is Go's hello_ack error, byte for byte, and the machine stays connected", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		await runInDurableObject(o.stub, (t) => {
			(t as unknown as { homes: { settle: () => never } }).homes.settle = () => {
				throw new Error("SQLITE_FULL");
			};
		});
		const ack = await hello(desk, true);
		// Go's onMachineHello when settleHome fails: a map, so keys sorted.
		expect(JSON.stringify(ack)).toBe('{"error":"home unavailable","home":false,"home_id":"","id":"desk","type":"machine_hello_ack"}');
		expect(desk.ws.readyState).toBe(WebSocket.OPEN);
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

// #1582: home is its id and its install, so a machine that only shares
// home's name (a second Mac also called desk, or desk reinstalled, which has
// a new install) never takes home or its requests. The reinstalled machine
// takes home back from itself, over HTTP, while its dial is refused.
describe("a machine that only shares home's name", () => {
	const put = (o: Owner, body: Record<string, string>) =>
		call(o, "/api/v1/machines/home", { method: "PUT", body: JSON.stringify(body), headers: { "Content-Type": "application/json" } });
	// front dials as a daemon does: through the Worker, with the key.
	const front = (o: Owner, daemon: string, install: string) =>
		worker.fetch(
			new Request(`https://relay.test/ws/relay?daemon_id=${daemon}&install=${install}`, { headers: { Upgrade: "websocket", Connection: "Upgrade", Authorization: `Bearer ${o.key}` } }),
			env as unknown as Env,
		);
	const taken =
		'{"detail":"desk is home for another install of repowire. If this is that machine reinstalled, make it home again: repowire machines home desk. If it is another machine, give it another name (daemon.machine_name in ~/.repowire/config.yaml).","error":"machine_id_taken","home_id":"desk","machine":"desk"}\n';

	async function homeOffline(): Promise<Owner> {
		const o = await owner();
		const desk = await dial(o, "desk", "install-old");
		await hello(desk, true);
		await leave(desk);
		return o;
	}

	it("is refused at the dial while home is offline, naming the command that takes home back; home and its requests stay", async () => {
		const o = await homeOffline();
		const r = await front(o, "desk", "install-new");
		expect([r.status, r.webSocket, await r.text()]).toEqual([409, null, taken]);
		expect(await o.stub.daemons()).toEqual([]);
		const stored = await runInDurableObject(o.stub, (_, state) => new HomeStore(state.storage.sql).get());
		expect(stored).toMatchObject({ machine: "desk", install: "install-old" });
		await dial(o, "laptop", "install-l"); // another machine online: requests for home still go nowhere
		const r2 = await o.stub.tunnelRequest(new Request("https://relay/peers"));
		expect([r2.status, ((await r2.json()) as { error: string }).error]).toEqual([503, "home_offline"]); // never the newcomer
	});

	it("lets a dial that names no install through, as before (a daemon too old to send one)", async () => {
		const o = await homeOffline();
		const old = await dial(o, "desk", "");
		expect(await hello(old, true)).toMatchObject({ home: true, home_id: "desk" });
	});

	it("reinstall end to end: refused, PUT from itself with its install, then dials in as home; the old install is refused", async () => {
		const o = await homeOffline();
		expect((await front(o, "desk", "install-new")).status).toBe(409);
		const r = await put(o, { id: "desk", install: "install-new" });
		expect([r.status, await r.text()]).toEqual([200, '{"home_id":"desk","ok":true}\n']);
		const back = await front(o, "desk", "install-new");
		expect(back.status).toBe(101);
		const ws = back.webSocket!;
		const frames: Record<string, unknown>[] = [];
		ws.addEventListener("message", (e) => frames.push(JSON.parse(e.data as string)));
		ws.accept();
		const d = { ws, frames, closed: new Promise<number>((resolve) => ws.addEventListener("close", (e) => resolve(e.code))) };
		expect(await hello(d, true)).toEqual({ type: "machine_hello_ack", id: "desk", home: true, home_id: "desk" });
		expect(await homeOf(o)).toBe("desk");
		await leave(d);
		const stale = await front(o, "desk", "install-old");
		expect([stale.status, (await stale.text()).replace(/\s+$/, "")]).toEqual([409, taken.trim()]);
	});

	it("PUT with an install: 409 while another install is connected under the id, 404 for an offline id that is not home", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "install-old");
		await hello(desk, true);
		const r = await put(o, { id: "desk", install: "install-new" });
		expect([r.status, await r.text()]).toEqual([
			409,
			'{"detail":"Another machine is connected as desk; give this machine another name (its hostname)","error":"machine_id_taken","machine":"desk"}\n',
		]);
		const gone = await put(o, { id: "laptop", install: "install-x" });
		expect([gone.status, await gone.text()]).toEqual([404, '{"detail":"Machine laptop is not connected","error":"machine_offline","machine":"laptop"}\n']);
		const same = await put(o, { id: "desk", install: "install-old" });
		expect(same.status).toBe(200); // its own install: the move it always was
		expect(await runInDurableObject(o.stub, (_, state) => new HomeStore(state.storage.sql).get())).toMatchObject({ machine: "desk", install: "install-old" });
	});

	it("never moves home by a hello from another install under home's id (a socket older than the refusal)", async () => {
		const o = await owner();
		await runInDurableObject(o.stub, (_, state) => new HomeStore(state.storage.sql).put({ machine: "desk", install: "install-old", seenAt: 1 }));
		const other = await runInDurableObject(o.stub, (_, state) => new HomeStore(state.storage.sql).settle({ id: "c", daemon: "desk", install: "install-new", connectedAt: 0, keyHash: "k", recorded: true }, true));
		expect(other).toEqual({ home: "desk", moved: false });
		expect(await runInDurableObject(o.stub, (_, state) => new HomeStore(state.storage.sql).get())).toEqual({ machine: "desk", install: "install-old", seenAt: 1 });
	});
});

describe("Go's reading of a request", () => {
	it("matches PUT's id field case-insensitively, the last match winning, and refuses a non-string match", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		await hello(desk, true);
		const put = (body: string) => call(o, "/api/v1/machines/home", { method: "PUT", body });
		const answers = [];
		for (const body of ['{"ID":"desk"}', '{"id":"nope","Id":"desk"}', '{"Id":"desk","iD":7}']) answers.push((await put(body)).status);
		expect(answers).toEqual([200, 200, 400]);
	});

	it("takes the first X-Repowire-Machine when it is sent twice", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		await hello(desk, true);
		const laptop = await dial(o, "laptop", "i2");
		await hello(laptop, true);
		const headers = new Headers();
		headers.append("X-Repowire-Machine", "laptop");
		headers.append("X-Repowire-Machine", "desk");
		const pending = call(o, "/peers", { headers });
		const request = await waitFor(laptop, "http_request");
		laptop.ws.send(JSON.stringify({ type: "http_response", request_id: request.request_id, status: 200, body: "" }));
		expect((await pending).status).toBe(200);
	});

	it("refuses 400, accepting no socket, a dial whose id cannot be kept on its socket (16 KiB)", async () => {
		const o = await owner();
		const r = await o.stub.fetch(`https://tenant/op/dial?daemon_id=${"d".repeat(17_000)}&install=i1`, { headers: { Upgrade: "websocket" } });
		expect([r.status, await r.text()]).toEqual([400, '{"detail":"daemon_id or install is too long"}\n']);
		expect(await runInDurableObject(o.stub, (_, state) => state.getWebSockets().length)).toBe(0);
	});
});

describe("targeting", () => {
	it("prefers the header over ?machine=, and neither reaches the daemon", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		await hello(desk, true);
		const laptop = await dial(o, "laptop", "i2");
		const answer = o.stub.tunnelRequest(new Request("https://relay/peers?z=1&machine=desk&a=2", { headers: { "X-Repowire-Machine": "laptop" } }));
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
		const r = await o.stub.tunnelRequest(new Request("https://relay/peers?machine=%3Cnope%3E"));
		expect([r.status, await r.text()]).toEqual([404, '{"detail":"Machine \\u003cnope\\u003e is not connected","error":"machine_offline","machine":"\\u003cnope\\u003e"}\n']);
	});

	it("never sends a request for an offline home to another machine: 503 home_offline", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		await hello(desk, true);
		await leave(desk);
		await dial(o, "laptop", "i2");
		const r = await o.stub.tunnelRequest(new Request("https://relay/peers"));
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
		const answer = o.stub.tunnelRequest(new Request("https://relay/peers?b=a*b&a=1"));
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
		await keyRow(o, "k", { revoked: true });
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

describe("cutover seed", () => {
	it("takes the Go relay's home on first wake and deletes the seed row", async () => {
		const o = await owner();
		await env.RELAY_DB.prepare("INSERT INTO relay_homes_seed (user_id, machine, install, seen_at) VALUES (?, 'moved', 'i9', 1700000000)").bind(o.tenant).run();
		const r = await call(o, "/api/v1/machines");
		expect(await r.text()).toBe('{"machines":[],"home_id":"moved","home_seen_at":"2023-11-14T22:13:20Z"}\n');
		expect(await env.RELAY_DB.prepare("SELECT 1 FROM relay_homes_seed WHERE user_id = ?").bind(o.tenant).first()).toBeNull();
		const laptop = await dial(o, "laptop", "i2");
		expect((await hello(laptop, true)).home_id).toBe("moved"); // never re-elected over the seed
	});

	it("is in before the first event is handled: a dial and hello that would elect themselves find the seed", async () => {
		const o = await owner();
		await env.RELAY_DB.prepare("INSERT INTO relay_homes_seed (user_id, machine, install, seen_at) VALUES (?, 'moved', 'i9', 1700000000)").bind(o.tenant).run();
		// The object's first event is this dial. (It does not by itself prove
		// the seed blocks: a dial's own work gives an unblocked seed time to
		// land. The test above, whose first event is a read, fails if the seed
		// runs outside blockConcurrencyWhile.)
		const laptop = await dial(o, "laptop", "i2");
		expect((await hello(laptop, true)).home_id).toBe("moved");
		expect(await env.RELAY_DB.prepare("SELECT 1 FROM relay_homes_seed WHERE user_id = ?").bind(o.tenant).first()).toBeNull();
	});
});
