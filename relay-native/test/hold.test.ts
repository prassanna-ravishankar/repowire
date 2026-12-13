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

const d1Rows = async () => JSON.stringify((await env.RELAY_DB.prepare("SELECT * FROM relay_keys ORDER BY key_hash").all()).results);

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

	it("still answers frames normally once the hold lifts", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		desk.ws.send(JSON.stringify({ type: proto.RelayMachineList, id: "free" }));
		expect((await waitFor(desk, proto.RelayMachineResponse)).id).toBe("free");
	});
});
