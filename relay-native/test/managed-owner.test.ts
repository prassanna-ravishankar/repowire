import { runInDurableObject } from "cloudflare:test";
import { describe, expect, it } from "vitest";
import type { Env } from "../src/env";
import { pilotOwner } from "../src/managed/owner";
import { call, dial, owner, type Owner } from "./daemon";
import { alpha, askId, bindings, managedOf, request, settledPushes, until } from "./managed-helpers";

async function configure(o: Owner, allowed?: string) {
	const pilot = { ...bindings, MANAGED_ENABLED: "owner", MANAGED_OWNER: allowed };
	await runInDurableObject(o.stub, (t) => { (t as unknown as { env: Env }).env = pilot; });
	await runInDurableObject(managedOf(o), (m) => { (m as unknown as { env: Env }).env = pilot; });
}

describe("single-account Managed", () => {
	it("requires an exact internal tenant name", () => {
		for (const bad of [undefined, "", "owner", "*", "token-", "token-" + "0".repeat(65)]) {
			expect(pilotOwner(bad, bad)).toBe(false);
		}
	});
	it("keeps a second tenant out on both sides, even with a preexisting fixture switch", async () => {
		const other = await owner();
		await other.stub.managedSet(true);
		await configure(other, (await owner()).tenant);
		const d = await dial(other, "laptop", "install");
		expect((await request(d, "/remote/peers", { from: alpha })).status).toBe(404);
		expect((await other.stub.managedSet(true)).status).toBe(503);
		await runInDurableObject(managedOf(other), async m => { await expect(m.agents()).rejects.toThrow("managed unavailable"); });
		expect((await dial(other, "managed", "regular")).ws.readyState).toBe(WebSocket.OPEN);
	});
	it("fails closed with a missing secret and never shadows an existing daemon", async () => {
		const o = await owner();
		await configure(o);
		await runInDurableObject(managedOf(o), async m => { await expect(m.agents()).rejects.toThrow("managed unavailable"); });
		await dial(o,"managed","existing");
		await configure(o,o.tenant);
		const list = await (await call(o,"/api/v1/machines")).json() as {machines:{kind:string}[]};
		expect(list.machines.map(x => x.kind)).toEqual(["daemon"]);
	});
	it("routes one billable run through the owner machine, pushes and replays its receipt", async () => {
		const o = await owner();
		await configure(o, o.tenant);
		const calls: string[] = [];
		await runInDurableObject(managedOf(o), (m) => {
			const env = (m as unknown as { env: Env }).env;
			env.MANAGED_PROVIDER = "workers-ai";
			env.AI = { async run(model: string) {
				calls.push(model);
				return { choices: [{message: { content: "pong" }, finish_reason: "stop"}], usage: {prompt_tokens: 80, completion_tokens: 3} };
			}};
		});
		const d = await dial(o, "laptop", "install");
		const pushes = settledPushes(d);
		expect((await o.stub.managedCreateAgent({ id: "extra" })).status).toBe(503);
		expect((await managedOf(o).createAgent({ id: "extra" })).status).toBe(403);
		const from = { ...alpha, circle: "managed" };
		const peers = await request(d, "/remote/peers", { from });
		expect(peers.body.peers).toMatchObject([{peer_id:"scout"}]);
		expect((await request(d, "/remote/peers", { from: alpha })).body.peers).toEqual([]);
		const id = askId();
		const data = {id, from, to_peer:"scout", text:"What follows ping?", expected_epoch:peers.body.store_epoch};
		expect((await request(d, "/remote/ask", data)).status).toBe(200);
		await until(() => pushes.length === 1);
		expect(pushes[0].body).toMatchObject({id,reply:"pong"});
		const replay = await request(d, "/remote/ask", data);
		expect(replay.body).toMatchObject({state:"settled",id,reply:"pong"});
		expect(calls).toHaveLength(1);
		expect(await managedOf(o).usage("2000-01-01")).toMatchObject({runs:1,tokens_in:80,tokens_out:3,estimated_usd:0});
	});
});
