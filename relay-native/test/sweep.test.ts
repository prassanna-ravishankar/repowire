// The key sweep: the backstop when a key's end never reached the Tenant. Once
// a minute while keys are in use, every socket's and client stream's key is
// read again; a revoked key's uses end, a registry outage ends nothing.
import { runDurableObjectAlarm, runInDurableObject } from "cloudflare:test";
import { env } from "cloudflare:workers";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { Alarms } from "../src/alarms";
import { keyStates, secretHash } from "../src/keys";
import * as proto from "../src/proto.gen";
import { Tenant as TenantClass, type Tenant } from "../src/tenant";
import { RELAY_KEY_HASH, RELAY_KEY_RECORDED } from "../src/tunnel/conn";
import worker from "../src/index";
import { type Owner, dial, keyRow, leave, owner, waitFor } from "./daemon";

type Internals = { env: Env; alarms: Alarms; endKey(hash: string, at: number): Promise<void> };
const inside = <T>(o: Owner, fn: (t: Internals) => T | Promise<T>) => runInDurableObject(o.stub, (instance: Tenant) => fn(instance as unknown as Internals));


// dialKeyed dials a daemon under its own key hash, recorded unless told not.
async function dialKeyed(o: Owner, daemon: string, hash: string, recorded = true) {
	const r = await o.stub.fetch(`https://tenant/op/dial?daemon_id=${daemon}&install=i-${daemon}`, { headers: { Upgrade: "websocket", [RELAY_KEY_HASH]: hash, ...(recorded ? { [RELAY_KEY_RECORDED]: "1" } : {}) } });
	const ws = r.webSocket!;
	const closed = new Promise<number>((resolve) => ws.addEventListener("close", (e) => resolve(e.code)));
	ws.accept();
	return { ws, closed };
}

// sweepNow brings the armed sweep forward and runs the object's alarm.
async function sweepNow(o: Owner): Promise<void> {
	await inside(o, (t) => t.alarms.arm("sweep", "", Date.now()));
	await runDurableObjectAlarm(o.stub);
}

const armed = (o: Owner) => inside(o, (t) => t.alarms.pending());

describe("the key sweep", () => {
	// D1 rows outlive a test here: each starts with no record of its keys.
	beforeEach(async () => {
		await env.RELAY_DB.prepare("DELETE FROM relay_keys WHERE key_hash IN ('k', 'phone') OR key_hash LIKE 'k-%'").run();
	});

	it("is armed a minute on by a dial", async () => {
		const o = await owner();
		const before = Date.now();
		await dial(o, "desk", "i1");
		const [sweep] = (await armed(o)).filter((a) => a.kind === "sweep");
		expect(sweep.at).toBeGreaterThanOrEqual(before + 60_000);
		expect(sweep.at).toBeLessThanOrEqual(Date.now() + 60_000);
	});

	it("is armed before a socket is accepted: a dial whose sweep cannot be armed leaves no socket", async () => {
		const o = await owner();
		await inside(o, (t) => {
			t.alarms.arm = async () => {
				throw new Error("storage unavailable");
			};
		});
		await expect(dial(o, "desk", "i1")).rejects.toThrow();
		expect(await o.stub.daemons()).toEqual([]);
	});

	it("is armed on any wake of an object holding sockets with none armed, as after a deploy", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		// As after a deploy: the socket outlives the instance, and no sweep is
		// armed. A new instance on the same state is what a wake constructs.
		await inside(o, (t) => t.alarms.cancel("sweep", ""));
		const woke = await runInDurableObject(o.stub, async (instance: Tenant, state) => {
			const Woken = instance.constructor as new (ctx: DurableObjectState, env: unknown) => Tenant;
			new Woken(state, env);
			await state.blockConcurrencyWhile(async () => {}); // its constructor's arm is done
			return state.storage.sql.exec("SELECT kind FROM alarms").toArray();
		});
		expect(woke).toEqual([{ kind: "sweep" }]);
		expect(desk.ws.readyState).toBe(WebSocket.OPEN);
	});

	it("re-arms on the first unheld wake after a held alarm spent it, its overdue sweep row kept", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		await inside(o, async (t) => {
			await t.alarms.rearm("sweep", "", Date.now() - 1);
			t.env = { ...t.env, RELAY_HOLD: "1" } as Env;
		});
		await runDurableObjectAlarm(o.stub); // held: spent, the row kept
		const held = await runInDurableObject(o.stub, async (_: Tenant, state) => [state.storage.sql.exec("SELECT kind FROM alarms").toArray(), await state.storage.getAlarm()]);
		expect(held).toEqual([[{ kind: "sweep" }], null]);
		const alarm = await runInDurableObject(o.stub, async (instance: Tenant, state) => {
			const Woken = instance.constructor as new (ctx: DurableObjectState, env: unknown) => Tenant;
			new Woken(state, env); // the hold lifted
			await state.blockConcurrencyWhile(async () => {});
			return state.storage.getAlarm();
		});
		expect(alarm).not.toBeNull();
		expect(desk.ws.readyState).toBe(WebSocket.OPEN);
	});

	it("arms nothing on a held wake, sockets or not", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		await inside(o, (t) => t.alarms.cancel("sweep", ""));
		const woke = await runInDurableObject(o.stub, async (instance: Tenant, state) => {
			const Woken = instance.constructor as new (ctx: DurableObjectState, env: unknown) => Tenant;
			new Woken(state, { ...env, RELAY_HOLD: "1" });
			await state.blockConcurrencyWhile(async () => {});
			return [state.storage.sql.exec("SELECT kind FROM alarms").toArray(), await state.storage.getAlarm()];
		});
		expect(woke).toEqual([[], null]);
		expect(desk.ws.readyState).toBe(WebSocket.OPEN);
	});

	it("arms nothing on a wake with no sockets", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		await leave(desk);
		await inside(o, (t) => t.alarms.cancel("sweep", ""));
		const woke = await runInDurableObject(o.stub, async (instance: Tenant, state) => {
			const Woken = instance.constructor as new (ctx: DurableObjectState, env: unknown) => Tenant;
			new Woken(state, env);
			await state.blockConcurrencyWhile(async () => {});
			return state.storage.sql.exec("SELECT kind FROM alarms").toArray();
		});
		expect(woke).toEqual([]);
	});

	it("is armed by a keyed stream", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		await inside(o, (t) => t.alarms.cancel("sweep", ""));
		const answer = o.stub.streamRequest(new Request("https://relay/events/stream"), { hash: "phone", ends: 0, recorded: true });
		const request = await waitFor(desk, proto.RelayStreamRequest);
		// Armed by the stream itself, before the daemon has sent a frame.
		expect((await armed(o)).some((a) => a.kind === "sweep")).toBe(true);
		desk.ws.send(JSON.stringify({ type: proto.RelayStreamStart, request_id: request.request_id, status: 200, headers: {} }));
		await answer;
	});

	it("re-arms itself a minute on after each sweep, and stays armed when its re-arm fails (run retries it)", async () => {
		const o = await owner();
		await dial(o, "desk", "i1");
		const before = Date.now();
		await sweepNow(o);
		const [next] = (await armed(o)).filter((a) => a.kind === "sweep");
		expect(next.at).toBeGreaterThanOrEqual(before + 60_000);
		expect(next.at).toBeLessThanOrEqual(Date.now() + 60_000);
		await inside(o, (t) => {
			t.alarms.rearm = async () => {
				throw new Error("storage unavailable");
			};
		});
		await sweepNow(o);
		expect((await armed(o)).some((a) => a.kind === "sweep")).toBe(true);
	});

	it("closes an idle socket 4001 once its key is revoked, with no frame from the daemon", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		await keyRow(o, "k", { revoked: true });
		await sweepNow(o);
		expect(await desk.closed).toBe(proto.RelayCloseKeyEnded);
		expect(await o.stub.daemons()).toEqual([]);
	});

	it("ends a revoked device's live stream, under the stream's key, not the daemon's", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		const answer = o.stub.streamRequest(new Request("https://relay/events/stream"), { hash: "phone", ends: 0, recorded: true });
		const request = await waitFor(desk, proto.RelayStreamRequest);
		desk.ws.send(JSON.stringify({ type: proto.RelayStreamStart, request_id: request.request_id, status: 200, headers: {} }));
		const reader = (await answer).body!.getReader();
		await keyRow(o, "phone", { revoked: true });
		await sweepNow(o);
		expect((await reader.read()).done).toBe(true);
		expect((await waitFor(desk, proto.RelayStreamCancel)).request_id).toBe(request.request_id);
		expect(desk.ws.readyState).toBe(WebSocket.OPEN); // the daemon's key is fine
	});

	it("keeps every use through a registry outage, logs no revoke, and ends it at the next sweep once the registry is back", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		await keyRow(o, "k", { revoked: true });
		const log = vi.spyOn(console, "log");
		await inside(o, (t) => {
			t.env = { ...t.env, RELAY_DB: { prepare: () => { throw new Error("D1 unavailable"); } } as unknown as D1Database };
		});
		await sweepNow(o);
		await scheduler.wait(100);
		expect(desk.ws.readyState).toBe(WebSocket.OPEN);
		expect(log.mock.calls.flat().join("\n")).not.toMatch(/revoked|ended/);
		expect((await armed(o)).some((a) => a.kind === "sweep")).toBe(true);
		log.mockRestore();
		await inside(o, (t) => {
			t.env = env as unknown as Env;
		});
		await sweepNow(o);
		expect(await desk.closed).toBe(proto.RelayCloseKeyEnded);
	});

	it("arms a key's far end and leaves its socket open meanwhile", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		// A whole second: ends * 1e6 ns is then an exact double, so the stored
		// end reads back as written (a millisecond time near now passes 2^53).
		const ends = Math.ceil((Date.now() + 3_600_000) / 1000) * 1000;
		await keyRow(o, "k", { ends });
		expect((await keyStates(env as unknown as import("../src/env").Env, ["k"])).get("k")?.ends).toBe(ends);
		await sweepNow(o);
		await scheduler.wait(100);
		expect(desk.ws.readyState).toBe(WebSocket.OPEN);
		expect(await armed(o)).toContainEqual({ kind: "endKey", key: "k", at: ends });
	});

	it("ends every revoked or expired key though one key's end fails, an expired key as a revoked one", async () => {
		const o = await owner();
		const later = await dialKeyed(o, "later", "k-later");
		const expired = await dialKeyed(o, "expired", "k-expired");
		const revoked = await dialKeyed(o, "revoked", "k-revoked");
		await keyRow(o, "k-later", { ends: Math.ceil((Date.now() + 3_600_000) / 1000) * 1000 });
		await keyRow(o, "k-expired", { ends: Math.floor((Date.now() - 5_000) / 1000) * 1000 });
		await keyRow(o, "k-revoked", { revoked: true });
		await inside(o, (t) => {
			t.endKey = async () => {
				throw new Error("storage unavailable");
			};
		});
		await sweepNow(o);
		expect([await expired.closed, await revoked.closed]).toEqual([proto.RelayCloseKeyEnded, proto.RelayCloseKeyEnded]);
		expect(later.ws.readyState).toBe(WebSocket.OPEN);
	});

	it("reads past 100 keys in use", async () => {
		const o = await owner();
		const sockets = [];
		for (let i = 0; i < 101; i++) sockets.push(await dialKeyed(o, `m${i}`, `k-many-${i}`));
		// Every key revoked, so whichever of them falls past the first 100 bound
		// values must still be read.
		for (let i = 0; i < 101; i++) await keyRow(o, `k-many-${i}`, { revoked: true });
		await sweepNow(o);
		expect(new Set(await Promise.all(sockets.map((s) => s.closed)))).toEqual(new Set([proto.RelayCloseKeyEnded]));
	});

	it("is not re-armed once no key is in use", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		await leave(desk);
		await sweepNow(o);
		expect((await armed(o)).some((a) => a.kind === "sweep")).toBe(false);
	});

	it("reads a key recorded at dial, or one with an end armed here; never a row-less key with neither", async () => {
		const o = await owner();
		const kept = await dialKeyed(o, "desk", "k-rec");
		const plain = await dial(o, "laptop", "i2", false); // key "k", no row at dial time
		const ending = await dialKeyed(o, "phone", "k-end", false); // no row at dial time either
		await o.stub.endKey("k-end", Date.now() + 3_600_000); // as its first rotation delivers
		await keyRow(o, "k-rec", { revoked: true });
		await keyRow(o, "k-end", { revoked: true });
		await sweepNow(o);
		expect([await kept.closed, await ending.closed]).toEqual([4001, 4001]);
		// "k" has no row and no end: a row for it can appear only through its
		// first rotation, which delivers its end first. Unread, it costs nothing.
		expect(plain.ws.readyState).toBe(WebSocket.OPEN);
		await sweepNow(o);
		expect((await armed(o)).some((a) => a.kind === "sweep")).toBe(false);
		await leave(plain);
	});

	it("arms nothing for a socket or stream whose key had no row, so an invented key's socket writes nothing", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1", false);
		expect(await armed(o)).toEqual([]);
		const answer = o.stub.streamRequest(new Request("https://relay/events/stream"), { hash: "phone", ends: 0, recorded: false });
		const request = await waitFor(desk, proto.RelayStreamRequest);
		expect(await armed(o)).toEqual([]);
		desk.ws.send(JSON.stringify({ type: proto.RelayStreamStart, request_id: request.request_id, status: 200, headers: {} }));
		await answer;
		expect(await runInDurableObject(o.stub, (_: Tenant, state) => state.storage.getAlarm())).toBeNull();
		await leave(desk);
	});

	it("is told by the front door which keys have a row, whatever the dial sent", async () => {
		const front = (key: string, forged: boolean) =>
			worker.fetch(
				new Request("https://relay.test/ws/relay?daemon_id=desk&install=i1", {
					headers: { Upgrade: "websocket", Authorization: `Bearer ${key}`, ...(forged ? { [RELAY_KEY_RECORDED]: "1" } : {}) },
				}),
				env as unknown as import("../src/env").Env,
			);
		// An invented key claiming a row: none is armed.
		const invented = await owner();
		const a = await front(invented.key, true);
		expect(a.status).toBe(101);
		a.webSocket!.accept();
		expect(await armed(invented)).toEqual([]);
		a.webSocket!.close(1000);
		// A key with a row: armed, though the dial said nothing.
		const recorded = await owner();
		const hash = await secretHash(recorded.key);
		await env.RELAY_DB.prepare("DELETE FROM relay_keys WHERE key_hash=?").bind(hash).run();
		await env.RELAY_DB.prepare("INSERT INTO relay_keys(key_hash,tenant_id,key_id,origin,label,created_at,revoked_at,expires_at) VALUES(?,?,?,?,?,?,?,?)")
			.bind(hash, recorded.tenant, "key_rec", "rotation", "desk", Date.now() * 1e6, null, null)
			.run();
		const b = await front(recorded.key, false);
		expect(b.status).toBe(101);
		b.webSocket!.accept();
		expect((await armed(recorded)).map((x) => x.kind)).toEqual(["sweep"]);
		b.webSocket!.close(1000);
		await env.RELAY_DB.prepare("DELETE FROM relay_keys WHERE key_hash=?").bind(hash).run();
	});

	it("is armed by a client stream through the front door when the client's key has a row", async () => {
		const o = await owner();
		const hash = await secretHash(o.key);
		await env.RELAY_DB.prepare("DELETE FROM relay_keys WHERE key_hash=?").bind(hash).run();
		await env.RELAY_DB.prepare("INSERT INTO relay_keys(key_hash,tenant_id,key_id,origin,label,created_at,revoked_at,expires_at) VALUES(?,?,?,?,?,?,?,?)")
			.bind(hash, o.tenant, "key_rec", "rotation", "phone", Date.now() * 1e6, null, null)
			.run();
		const desk = await dial(o, "desk", "i1", false); // the daemon's own key: no row, nothing armed
		expect(await armed(o)).toEqual([]);
		const answer = worker.fetch(new Request("https://relay.test/events/stream", { headers: { "X-API-Key": o.key } }), env as unknown as import("../src/env").Env);
		const request = await waitFor(desk, proto.RelayStreamRequest);
		expect((await armed(o)).map((x) => x.kind)).toEqual(["sweep"]);
		desk.ws.send(JSON.stringify({ type: proto.RelayStreamStart, request_id: request.request_id, status: 200, headers: {} }));
		await answer;
		await leave(desk);
		await env.RELAY_DB.prepare("DELETE FROM relay_keys WHERE key_hash=?").bind(hash).run();
	});
});

// A key with no row (a plain key) gets one only by its first rotation. Its
// sockets from before were dialled unrecorded, so that rotation delivers
// their end to the Tenant before it succeeds, or is refused and undone; the
// end's row then puts the key in the sweep (Tenant.swept).
describe("a plain key's first rotation", () => {
	const E = env as unknown as import("../src/env").Env;
	let ip = 0;
	const post = (path: string, key: string, body?: unknown) =>
		worker.fetch(
			new Request("https://relay.test" + path, { method: "POST", headers: { Authorization: `Bearer ${key}`, "CF-Connecting-IP": `198.51.100.${(ip = (ip % 200) + 1)}` }, body: body === undefined ? undefined : JSON.stringify(body) }),
			E,
		);
	const rotate = (key: string, overlap: number) => post("/api/v1/keys/rotate", key, { keep_shares: true, overlap_seconds: overlap });
	const dialWith = async (key: string, daemon: string) => {
		const r = await worker.fetch(new Request(`https://relay.test/ws/relay?daemon_id=${daemon}&install=i-${daemon}`, { headers: { Upgrade: "websocket", Authorization: `Bearer ${key}` } }), E);
		expect(r.status).toBe(101);
		const ws = r.webSocket!;
		const closed = new Promise<number>((resolve) => ws.addEventListener("close", (e) => resolve(e.code)));
		ws.accept();
		return { ws, closed };
	};
	const rows = async (o: Owner) => (await env.RELAY_DB.prepare("SELECT key_hash FROM relay_keys WHERE tenant_id=?").bind(o.tenant).all()).results.length;
	// tenantEnd makes the Tenant's endKey fail, as an unreachable object
	// looks to the Worker ("lost": it arms first, as one whose answer was
	// lost). It returns the restore.
	const tenantEnd = (how: "unreachable" | "lost") => {
		const proto = TenantClass.prototype as unknown as { endKey(hash: string, at: number): Promise<void> };
		const orig = proto.endKey;
		proto.endKey = async function (this: Tenant, hash: string, at: number) {
			if (how === "lost") await orig.call(this, hash, at);
			throw new Error(`tenant ${how}`);
		};
		return () => {
			proto.endKey = orig;
		};
	};

	it("delivers the end, so the socket from before it closes 4001 at the end and the key is swept until then", async () => {
		const o = await owner();
		const before = await dialWith(o.key, "desk");
		expect(await armed(o)).toEqual([]); // unrecorded: no sweep, no write
		const r = await rotate(o.key, 1);
		expect(r.status, await r.clone().text()).toBe(200);
		expect((await r.json()) as object).not.toHaveProperty("end_error");
		expect((await armed(o)).map((a) => a.kind).sort()).toEqual(["endKey", "sweep"]);
		await scheduler.wait(1100);
		await runDurableObjectAlarm(o.stub);
		expect(await before.closed).toBe(4001);
		await sweepNow(o); // the sweep finds nothing in use, and stops
		expect(await armed(o)).toEqual([]);
	});

	it("is refused 503 and undone when its end cannot reach the tenant: no row, the old key still works, its socket stays", async () => {
		const o = await owner();
		const before = await dialWith(o.key, "desk");
		const restore = tenantEnd("unreachable");
		const r = await rotate(o.key, 1).finally(restore);
		expect([r.status, await r.text()]).toEqual([503, '{"detail":"key registry unavailable; the key was not rotated"}\n']);
		expect(await rows(o)).toBe(0);
		expect((await worker.fetch(new Request("https://relay.test/api/v1/daemons", { headers: { Authorization: `Bearer ${o.key}` } }), E)).status).toBe(200);
		expect(before.ws.readyState).toBe(WebSocket.OPEN);
	});

	it("cuts nothing when an end armed by a try reported failed comes due after the undo", async () => {
		const o = await owner();
		const before = await dialWith(o.key, "desk");
		const restore = tenantEnd("lost");
		expect((await rotate(o.key, 1).finally(restore)).status).toBe(503);
		expect((await armed(o)).map((a) => a.kind)).toContain("endKey"); // armed, though reported failed
		await scheduler.wait(1100);
		await runDurableObjectAlarm(o.stub);
		await scheduler.wait(50);
		expect(before.ws.readyState).toBe(WebSocket.OPEN); // the registry says the key never ended
		expect((await armed(o)).map((a) => a.kind)).not.toContain("endKey");
	});

	it("stands with the successor and an honest end_error when the undo fails too", async () => {
		const o = await owner();
		await dialWith(o.key, "desk");
		const restore = tenantEnd("unreachable");
		const real = E.RELAY_DB.batch.bind(E.RELAY_DB);
		let batches = 0;
		const spy = vi.spyOn(E.RELAY_DB, "batch").mockImplementation(async (statements) => {
			if (++batches === 2) throw new Error("D1 down"); // the undo; the rotation's own write was the first
			return real(statements);
		});
		try {
			const r = await rotate(o.key, 1);
			const body = (await r.json()) as { api_key?: string; end_error?: string };
			expect(r.status).toBe(200);
			expect(body.api_key).toMatch(/^rw_/);
			expect(body.end_error).toBe("the key was rotated, but connections using the old key may stay connected until they reconnect: restart the daemons that use it");
		} finally {
			spy.mockRestore();
			restore();
		}
	});

	it("leaves a failed revoke-previous to the sweep, for sockets from before the rotation and during its overlap alike", async () => {
		const o = await owner();
		const before = await dialWith(o.key, "desk");
		const r = await rotate(o.key, 3600);
		expect(r.status).toBe(200);
		const next = ((await r.json()) as { api_key: string }).api_key;
		const during = await dialWith(o.key, "laptop"); // the old key, in its overlap: recorded
		const restore = tenantEnd("unreachable");
		const revoked = await post("/api/v1/keys/revoke-previous", next);
		expect(((await revoked.json()) as { end_error?: string }).end_error).toMatch(/cut within a minute/);
		await scheduler.wait(50); // its background retries fail too
		restore();
		await sweepNow(o);
		expect([await before.closed, await during.closed]).toEqual([4001, 4001]);
	});

	it("leaves a failed revoke-previous to the sweep when only a socket from before the rotation uses the key", async () => {
		const o = await owner();
		const before = await dialWith(o.key, "desk");
		const r = await rotate(o.key, 3600);
		const next = ((await r.json()) as { api_key: string }).api_key;
		const restore = tenantEnd("unreachable");
		const revoked = await post("/api/v1/keys/revoke-previous", next);
		expect(((await revoked.json()) as { end_error?: string }).end_error).toMatch(/cut within a minute/);
		await scheduler.wait(50);
		restore();
		await sweepNow(o); // read through the rotation's end row alone
		expect(await before.closed).toBe(4001);
	});

	it("drops a key out of the sweep once its end row is gone", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1", false); // unrecorded "k"
		await o.stub.endKey("k", Date.now() + 3_600_000);
		expect((await armed(o)).map((a) => a.kind).sort()).toEqual(["endKey", "sweep"]);
		await inside(o, (t) => t.alarms.cancel("endKey", "k"));
		await sweepNow(o);
		expect(await armed(o)).toEqual([]); // nothing swept is left: no re-arm, no read
		await leave(desk);
	});
});
