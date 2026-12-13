// The rollback hold (RELAY_HOLD "1") inside the Tenant: a socket accepted
// before the hold outlives the hold deploy, so every wake path checks it
// first. A held wake closes the daemons 1012 and writes nothing, D1 or this
// object's own storage.
import { runDurableObjectAlarm, runInDurableObject } from "cloudflare:test";
import { env } from "cloudflare:workers";
import { describe, expect, it } from "vitest";
import * as proto from "../src/proto.gen";
import type { Tenant } from "../src/tenant";
import { type Owner, dial, hello, owner, waitFor } from "./daemon";

type Internals = { env: import("../src/env").Env };

// hold sets the hold on the running object, as a hold deploy would on its
// next wake.
const hold = (o: Owner) =>
	runInDurableObject(o.stub, (t: Tenant) => {
		const i = t as unknown as Internals;
		i.env = { ...i.env, RELAY_HOLD: "1" };
	});

// storage is everything the object keeps: each SQLite table's rows and the
// KV entries.
const storage = (o: Owner) =>
	runInDurableObject(o.stub, (_: Tenant, state) => {
		const tables = state.storage.sql
			.exec<{ name: string }>("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE '\\_cf\\_%' ESCAPE '\\' ORDER BY name")
			.toArray()
			.map((t) => t.name);
		return JSON.stringify({
			tables: Object.fromEntries(tables.map((name) => [name, state.storage.sql.exec(`SELECT * FROM "${name}"`).toArray()])),
			kv: [...state.storage.kv.list()],
		});
	});

// d1Rows is every D1 table's rows (the keys, pairings, shares, push and
// home-seed tables).
const d1Rows = async () => {
	const tables = (await env.RELAY_DB.prepare("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE '\\_cf\\_%' ESCAPE '\\' AND name NOT LIKE 'd1_%' AND name != 'sqlite_sequence' ORDER BY name").all<{ name: string }>()).results.map((t) => t.name);
	expect(tables).toEqual(expect.arrayContaining(["push_bindings", "relay_homes_seed", "relay_keys", "relay_shares"]));
	const rows: Record<string, unknown[]> = {};
	for (const name of tables) rows[name] = (await env.RELAY_DB.prepare(`SELECT * FROM "${name}" ORDER BY 1`).all()).results;
	return JSON.stringify(rows);
};

// woken constructs a second instance on the object's own state, as a wake
// does, with the given env, and waits out its constructor.
const woken = (o: Owner, with_: Partial<Env>) =>
	runInDurableObject(o.stub, async (instance: Tenant, state) => {
		const Woken = instance.constructor as new (ctx: DurableObjectState, env: unknown) => Tenant;
		new Woken(state, { ...env, ...with_ });
		await state.blockConcurrencyWhile(async () => {});
	});

describe("the rollback hold, inside the Tenant", () => {
	it("closes every daemon 1012 on a held socket's frame, answers nothing and writes nothing", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		const laptop = await dial(o, "laptop", "i2");
		await hello(desk, true); // home elected: a row the frame must not touch
		const before = [await storage(o), await d1Rows()];
		await hold(o);
		const at = desk.frames.length;
		desk.ws.send(JSON.stringify({ type: proto.RelayMachineList, id: "held" }));
		desk.ws.send(JSON.stringify({ type: proto.RelayPush, id: "p1", token: "t", payload: {} }));
		expect([await desk.closed, await laptop.closed]).toEqual([1012, 1012]);
		expect(desk.frames.slice(at)).toEqual([]); // no machine_response, no push_result
		expect([await storage(o), await d1Rows()]).toEqual(before);
	});

	it("leaves a closing socket's home untouched", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		await hello(desk, true);
		// An old last-seen, so a write in this same second would still show.
		await runInDurableObject(o.stub, (_: Tenant, state) => {
			state.storage.sql.exec("UPDATE home SET seen_at = 1");
		});
		const before = await storage(o);
		await hold(o);
		desk.ws.close(1000);
		await desk.closed;
		await scheduler.wait(50);
		expect(await storage(o)).toBe(before); // home's last-seen not written
	});

	it("runs no alarm and re-arms none", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1"); // arms the sweep
		await runInDurableObject(o.stub, async (_: Tenant, state) => {
			state.storage.sql.exec("UPDATE alarms SET at = ?", Date.now() - 1);
			await state.storage.setAlarm(Date.now() - 1);
		});
		const before = await storage(o);
		await hold(o);
		await runDurableObjectAlarm(o.stub);
		expect(await storage(o)).toBe(before); // the due rows are kept, not run
		expect(await runInDurableObject(o.stub, (_: Tenant, state) => state.storage.getAlarm())).toBeNull(); // nothing re-armed
		expect(desk.ws.readyState).toBe(WebSocket.OPEN); // an alarm is no daemon's frame
	});

	it("refuses a dial 503", async () => {
		const o = await owner();
		await hold(o);
		const r = await o.stub.fetch("https://tenant/op/dial?daemon_id=desk&install=i1", { headers: { Upgrade: "websocket" } });
		expect([r.status, await r.text()]).toEqual([503, "relay held\n"]);
	});

	it("refuses every RPC loudly, writing nothing (a request on the previous Worker version during the hold deploy)", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		await hello(desk, true);
		const before = [await storage(o), await d1Rows()];
		await hold(o);
		// Called on the instance: the object shares this isolate, so a stub's
		// rejection would also surface as unhandled.
		const answers = await runInDurableObject(o.stub, async (t: Tenant) => {
			const calls: [string, () => Promise<unknown>][] = [
				["setHome", () => t.setHome("desk")],
				["endKey", () => t.endKey("k", Date.now())],
				["tunnelRequest", () => t.tunnelRequest(new Request("https://relay/peers"))],
				["streamRequest", () => t.streamRequest(new Request("https://relay/events/stream"), { hash: "k", ends: 0 })],
				["request", () => t.request("", "GET", "/peers", "", "null")],
				["shareStream", () => t.shareStream("s", "")],
				["shareAsk", () => t.shareAsk("s", "", "{}")],
				["machines", () => t.machines()],
				["daemons", () => t.daemons()],
				["keysInUse", () => t.keysInUse(["k"])],
				["hasTarget", () => t.hasTarget("")],
			];
			const out: string[] = [];
			for (const [name, call] of calls) out.push(`${name}: ${await call().then(() => "answered", (e: Error) => e.message)}`);
			return out;
		});
		expect(answers).toEqual(["setHome", "endKey", "tunnelRequest", "streamRequest", "request", "shareStream", "shareAsk", "machines", "daemons", "keysInUse", "hasTarget"].map((n) => `${n}: relay held`));
		expect(desk.frames.filter((f) => f.type === proto.RelayHTTPRequest || f.type === proto.RelayStreamRequest)).toEqual([]);
		expect([await storage(o), await d1Rows()]).toEqual(before);
	});

	it("wakes held without seeding, creating or arming anything", async () => {
		const o = await owner();
		await o.stub.machines(); // the object exists, seeded (nothing to seed yet)
		// A seed waiting in D1, and no marker: an unheld wake would take it.
		await runInDurableObject(o.stub, (_: Tenant, state) => {
			state.storage.kv.delete("home_seeded");
			for (const { name } of state.storage.sql.exec<{ name: string }>("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE '\\_cf\\_%' ESCAPE '\\'").toArray()) state.storage.sql.exec(`DROP TABLE "${name}"`);
		});
		await env.RELAY_DB.prepare("INSERT INTO relay_homes_seed (user_id, machine, install, seen_at) VALUES (?, 'desk', 'i1', 1)").bind(o.tenant).run();
		const before = [await storage(o), await d1Rows()];
		await woken(o, { RELAY_HOLD: "1" } as Partial<Env>);
		expect([await storage(o), await d1Rows()]).toEqual(before);
		await woken(o, {}); // the same wake unheld seeds, so the check above saw a real guard
		expect(await storage(o)).toContain('"machine":"desk"');
		await env.RELAY_DB.prepare("DELETE FROM relay_homes_seed WHERE user_id = ?").bind(o.tenant).run();
	});

	it("still answers frames normally once the hold lifts", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		desk.ws.send(JSON.stringify({ type: proto.RelayMachineList, id: "free" }));
		expect((await waitFor(desk, proto.RelayMachineResponse)).id).toBe("free");
	});
});
