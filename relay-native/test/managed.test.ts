// The managed machine in a tenant's mesh (src/managed): off by default and
// invisible then; on, it is the reserved machine `managed`, listed with the
// daemons and asked through the same machine_request a daemon is, with the
// daemon's receipt, fence and epoch rules; every run is admitted against the
// tenant's budgets and charged once; nothing crosses tenants.
import { runInDurableObject } from "cloudflare:test";
import { env } from "cloudflare:workers";
import { describe, expect, it } from "vitest";
import type { Env } from "../src/env";
import type { Managed } from "../src/managed/object";
import type { Runtime } from "../src/managed/runtime";
import * as proto from "../src/proto.gen";
import type { Tenant } from "../src/tenant";
import { type Daemon, type Owner, call, dial, hello, owner, waitFor } from "./daemon";

const bindings = env as unknown as Env;
const managedOf = (o: Owner) => bindings.MANAGED!.getByName(o.tenant);
const hex32 = () => [...crypto.getRandomValues(new Uint8Array(16))].map((b) => b.toString(16).padStart(2, "0")).join("");
const askId = (at = Math.floor(Date.now() / 1000)) => `ask-${at}-${hex32()}`;
const notifyId = () => `notif-${Math.floor(Date.now() / 1000)}-${hex32()}`;
const alpha = { peer_id: "peer-alpha", display_name: "alpha-agent", circle: "research" };
const human = { peer_id: "repow-human", display_name: "human", circle: "@human" };

type Reply = { status: number; body: Record<string, unknown> };
type Internals = { pending: Map<string, unknown>; work: Map<string, unknown>; budget: { inUse: number } };
const inside = (o: Owner, fn: (t: Internals) => void) => runInDurableObject(o.stub, (t: Tenant) => fn(t as unknown as Internals));
// restart drops the Managed object's loaded behaviour, so its next call
// builds a fresh instance over the same storage: a cold start.
const restart = (o: Owner) => runInDurableObject(managedOf(o), (m: Managed) => {
	(m as unknown as { loaded?: unknown }).loaded = undefined;
});
const hanging = () => {
	let finish!: () => void;
	const gate = new Promise<void>((resolve) => (finish = resolve));
	const runtime: Runtime = { async run() { await gate; return { status: "done", reason: null, text: "late", usage: { tokensIn: 0, tokensOut: 0, costUsd: 0 } }; } };
	return { runtime, finish };
};

// request sends one machine_request from d to managed and waits for its answer.
async function request(d: Daemon, path: string, body: unknown, machine = "managed"): Promise<Reply> {
	const id = "r-" + hex32();
	const before = d.frames.length;
	d.ws.send(JSON.stringify({ type: "machine_request", id, machine, method: "POST", path, body: btoa(JSON.stringify(body)) }));
	for (let i = 0; i < 500; i++) {
		const f = d.frames.slice(before).find((f) => f.type === proto.RelayMachineResponse && f.id === id);
		if (f) return { status: f.status as number, body: f.body ? (JSON.parse(atob(f.body as string)) as Record<string, unknown>) : {} };
		await scheduler.wait(10);
	}
	throw new Error(`no answer to ${path}`);
}

// settledPushes answers every remote_request the relay sends d (the managed
// machine's settlement pushes) with 200, and collects their bodies.
function settledPushes(d: Daemon): { from: string; path: string; body: Record<string, unknown> }[] {
	const seen: { from: string; path: string; body: Record<string, unknown> }[] = [];
	d.ws.addEventListener("message", (e) => {
		const f = JSON.parse(e.data as string) as Record<string, unknown>;
		if (f.type !== proto.RelayRemoteRequest) return;
		seen.push({ from: f.from_machine as string, path: f.path as string, body: JSON.parse(atob(f.body as string)) as Record<string, unknown> });
		d.ws.send(JSON.stringify({ type: "http_response", request_id: f.request_id, status: 200, body: btoa("{}") }));
		return undefined;
	});
	return seen;
}

async function until(check: () => boolean, tries = 300): Promise<void> {
	for (let i = 0; i < tries && !check(); i++) await scheduler.wait(10);
	expect(check()).toBe(true);
}

async function epochOf(d: Daemon): Promise<string> {
	return (await request(d, "/remote/peers", { from: alpha })).body.store_epoch as string;
}

// on turns managed on for o with one agent in alpha's circle, and dials alpha.
async function on(o: Owner, agents: { id: string; circle?: string }[] = [{ id: "helper" }]): Promise<Daemon> {
	expect(await o.stub.managedSet(true)).toEqual({ status: 200 });
	for (const a of agents) expect((await o.stub.managedCreateAgent({ ...a, circle: a.circle ?? "research" })).status).toBe(201);
	return dial(o, "alpha", "ia");
}

function setRuntime(o: Owner, runtime: Runtime): Promise<void> {
	return runInDurableObject(managedOf(o), async (m: Managed) => {
		(await m.impl()).runtime = runtime;
	});
}

const priced = (costUsd: number, text = "ok"): Runtime => ({ async run() { return { status: "done", reason: null, text, usage: { tokensIn: 10, tokensOut: 5, costUsd } }; } });

describe("off by default", () => {
	it("is not listed, cannot be asked, and leaves the name managed to any daemon", async () => {
		const o = await owner();
		const a = await dial(o, "alpha", "ia");
		const m = await dial(o, "managed", "im"); // a daemon may be named managed while it is off
		await hello(m, true);
		const before = a.frames.length;
		a.ws.send(JSON.stringify({ type: "machine_list", id: "l1" }));
		const list = JSON.parse(atob((await waitFor(a, "machine_response", before)).body as string)) as { machines: string[]; descriptors: { kind: string }[] };
		expect(list.machines).toEqual(["managed"]);
		expect(list.descriptors.map((d) => d.kind)).toEqual(["daemon", "daemon"]);
		expect(((await (await call(o, "/api/v1/machines")).json()) as { machines: { id: string; kind: string }[] }).machines.map((m) => m.kind)).toEqual(["daemon", "daemon"]);
		// The fixture RPC refuses while a daemon holds the name.
		expect(await o.stub.managedSet(true)).toEqual({ status: 409, detail: "a machine is connected as managed; rename it first" });
		expect((await o.stub.managedCreateAgent({ id: "helper" })).status).toBe(503);
	});

	it("answers machine offline for managed when off, as for any absent machine", async () => {
		const o = await owner();
		const a = await dial(o, "alpha", "ia");
		expect(await request(a, "/remote/peers", { from: alpha })).toEqual({ status: 404, body: { detail: "machine offline" } });
	});

	it("is off on a relay without MANAGED_ENABLED, whatever the tenant says", async () => {
		const o = await owner();
		await on(o);
		await runInDurableObject(o.stub, (t: Tenant) => {
			(t as unknown as { env: Env }).env = { ...bindings, MANAGED_ENABLED: undefined };
		});
		const a = await dial(o, "alpha", "ia");
		expect(await request(a, "/remote/peers", { from: alpha })).toEqual({ status: 404, body: { detail: "machine offline" } });
		const m = await dial(o, "managed", "im");
		expect(m.ws.readyState).toBe(WebSocket.OPEN);
	});
});

describe("on", () => {
	it("reserves the name managed and lists the machine with the daemons", async () => {
		const o = await owner();
		const a = await on(o);
		const r = await o.stub.fetch("https://tenant/op/dial?daemon_id=managed&install=im", { headers: { Upgrade: "websocket", "X-Repowire-Relay-Key-Hash": "k" } });
		expect(r.status).toBe(409);
		expect(await r.json()).toMatchObject({ error: proto.RelayMachineTaken, machine: "managed" });
		const before = a.frames.length;
		a.ws.send(JSON.stringify({ type: "machine_list", id: "l1" }));
		const list = JSON.parse(atob((await waitFor(a, "machine_response", before)).body as string)) as { machines: string[]; descriptors: Record<string, unknown>[] };
		expect(list.machines).toEqual(["managed"]);
		expect(list.descriptors[1]).toMatchObject({ id: "managed", owner: o.tenant, kind: "managed", backends: ["managed"], capabilities: {}, home: false });
		const rows = ((await (await call(o, "/api/v1/machines")).json()) as { machines: { id: string }[] }).machines;
		expect(rows.map((m) => m.id)).toEqual(["alpha", "managed"]);
		expect(await request(a, "/remote/peers", { from: alpha }, "beta")).toEqual({ status: 404, body: { detail: "machine offline" } }); // a daemon offline, as ever
		// Off again: the name is free and the machine gone.
		expect(await o.stub.managedSet(false)).toEqual({ status: 200 });
		const m = await dial(o, "managed", "im");
		expect(m.ws.readyState).toBe(WebSocket.OPEN);
	});

	it("lists the agents a principal may reach: its circle, or every one for the human", async () => {
		const o = await owner();
		const a = await on(o, [{ id: "helper" }, { id: "other", circle: "ops" }]);
		expect((await request(a, "/remote/peers", { from: alpha })).body).toMatchObject({
			peers: [{ peer_id: "helper", display_name: "helper", circle: "research", status: "online", backend: "managed" }],
		});
		expect(((await request(a, "/remote/peers", { from: human })).body.peers as unknown[]).length).toBe(2);
		expect(((await request(a, "/remote/peers", { from: alpha, name: "nobody" })).body.peers as unknown[]).length).toBe(0);
		expect(await request(a, "/remote/peers", { from: { ...alpha, circle: "default" } })).toMatchObject({ status: 403 });
		expect(await request(a, "/remote/peers", { from: alpha }, "alpha")).toMatchObject({ status: 400 }); // itself, as ever
	});
});

describe("an ask", () => {
	it("is received open, runs, settles with the reply, is pushed to the source and read back", async () => {
		const o = await owner();
		const a = await on(o);
		const pushes = settledPushes(a);
		const epoch = await epochOf(a);
		const id = askId();
		const r = await request(a, "/remote/ask", { id, from: alpha, to_peer: "helper", text: "hello", expected_epoch: epoch });
		expect(r.status).toBe(200);
		expect(r.body).toMatchObject({ id, state: "open", responder: "helper", store_epoch: epoch });
		await until(() => pushes.length === 1);
		expect(pushes[0]).toMatchObject({ from: "managed", path: "/remote/settled", body: { id, close_reason: "ack_with_msg", store_epoch: epoch } });
		const reply = pushes[0].body.reply as string;
		expect(reply).toContain('<peer-message from="@alpha-agent@alpha" type="ask" correlation-id="' + id + '">');
		expect(reply).toContain("hello");
		const read = await request(a, "/remote/asks/" + id, { from: alpha, wait: 0 });
		expect(read.body).toMatchObject({ id, state: "settled", close_reason: "ack_with_msg", reply, responder: "helper" });
		expect(await managedOf(o).usage("2000-01-01")).toEqual({ runs: 1, tokens_in: 0, tokens_out: 0, cost_usd: 0 });
	});

	it("waits for the run on a read, within the relay's deadline", async () => {
		const o = await owner();
		const a = await on(o);
		let finish!: () => void;
		const gate = new Promise<void>((resolve) => (finish = resolve));
		await setRuntime(o, { async run() { await gate; return { status: "done", reason: null, text: "late", usage: { tokensIn: 0, tokensOut: 0, costUsd: 0 } }; } });
		const id = askId();
		await request(a, "/remote/ask", { id, from: alpha, to_peer: "helper", text: "x", expected_epoch: await epochOf(a) });
		await runInDurableObject(o.stub, (t: Tenant) => {
			(t as unknown as { machineDeadlineMs: number }).machineDeadlineMs = 1000;
		});
		const started = Date.now();
		const read = await request(a, "/remote/asks/" + id, { from: alpha, wait: 20 });
		expect(read.body).toMatchObject({ state: "open" });
		expect(Date.now() - started).toBeLessThan(2000);
		finish();
		await until(() => false, 0).catch(() => {});
		for (let i = 0; i < 100; i++) {
			const r = await request(a, "/remote/asks/" + id, { from: alpha, wait: 0 });
			if (r.body.state === "settled") {
				expect(r.body).toMatchObject({ close_reason: "ack_with_msg", reply: "late" });
				return;
			}
			await scheduler.wait(10);
		}
		throw new Error("never settled");
	});

	it("applies the daemon's id, epoch and origin rules", async () => {
		const o = await owner();
		const a = await on(o);
		const beta = await dial(o, "beta", "ib");
		const epoch = await epochOf(a);
		const ask = (body: Record<string, unknown>) => request(a, "/remote/ask", { from: alpha, to_peer: "helper", text: "t", expected_epoch: epoch, ...body });
		expect(await ask({ id: "nope" })).toEqual({ status: 400, body: { detail: "malformed id" } });
		expect(await ask({ id: askId(Math.floor(Date.now() / 1000) - 7 * 86400) })).toEqual({ status: 400, body: { detail: "stale id" } });
		expect(await ask({ id: askId(), expected_epoch: "other" })).toEqual({ status: 409, body: { error: "epoch_changed", store_epoch: epoch } });
		expect(await ask({ id: askId(), to_peer: "nobody" })).toMatchObject({ status: 404 });
		expect(await ask({ id: askId(), from: { ...alpha, circle: "ops" } })).toMatchObject({ status: 404 }); // helper is in research
		expect(await ask({ id: askId(), text: "x".repeat(64001) })).toMatchObject({ status: 413 });
		const id = askId();
		expect((await ask({ id })).body).toMatchObject({ state: "open" });
		// Another machine, or another peer, reading it: not this origin's.
		expect(await request(beta, "/remote/asks/" + id, { from: alpha })).toEqual({ status: 403, body: { detail: "not this origin's request" } });
		expect(await request(a, "/remote/asks/" + id, { from: { ...alpha, peer_id: "p2" } })).toMatchObject({ status: 403 });
		// A read of an id that never arrived fences it: a later create of it never runs.
		const early = askId();
		expect((await request(a, "/remote/asks/" + early, { from: alpha })).body).toMatchObject({ state: "settled", close_reason: "not_delivered" });
		expect((await ask({ id: early })).body).toMatchObject({ state: "settled", close_reason: "not_delivered" });
		expect(await request(a, "/remote/asks/" + askId(Math.floor(Date.now() / 1000) - 7 * 86400), { from: alpha })).toEqual({ status: 410, body: { error: "expired", store_epoch: epoch } });
		expect(await request(a, "/remote/settled", { id })).toMatchObject({ status: 404 });
		expect(await request(a, "/remote/nothing", {})).toEqual({ status: 404, body: { detail: "Not found" } });
	});

	it("runs once for a repeated create, charges once, and refuses the id for another request", async () => {
		const o = await owner();
		const a = await on(o);
		await setRuntime(o, priced(0.25));
		const epoch = await epochOf(a);
		const id = askId();
		const body = { id, from: alpha, to_peer: "helper", text: "same", expected_epoch: epoch };
		const answers = await Promise.all([1, 2, 3].map(() => request(a, "/remote/ask", body)));
		for (const r of answers) expect(r.body).toMatchObject({ id, responder: "helper" });
		await until(() => false, 0).catch(() => {});
		for (let i = 0; i < 100 && (await request(a, "/remote/asks/" + id, { from: alpha, wait: 1 })).body.state !== "settled"; i++);
		expect(await request(a, "/remote/ask", body)).toMatchObject({ body: { state: "settled", close_reason: "ack_with_msg", reply: "ok" } });
		expect(await request(a, "/remote/ask", { ...body, text: "different" })).toEqual({ status: 409, body: { detail: "request id already used for a different request" } });
		expect(await managedOf(o).usage("2000-01-01")).toEqual({ runs: 1, tokens_in: 10, tokens_out: 5, cost_usd: 0.25 });
	});

	it("settles unanswered with the error when the runtime fails, never silently", async () => {
		const o = await owner();
		const a = await on(o);
		await setRuntime(o, { async run() { throw new Error("boom"); } });
		const id = askId();
		await request(a, "/remote/ask", { id, from: alpha, to_peer: "helper", text: "t", expected_epoch: await epochOf(a) });
		const read = await request(a, "/remote/asks/" + id, { from: alpha, wait: 5 });
		expect(read.body).toMatchObject({ state: "settled", close_reason: "error: boom" });
	});
});

describe("a notify", () => {
	it("is delivered, runs, and pushes nothing back", async () => {
		const o = await owner();
		const a = await on(o);
		const pushes = settledPushes(a);
		const id = notifyId();
		const r = await request(a, "/remote/notify", { id, from: alpha, to_peer: "helper", text: "fyi", expected_epoch: await epochOf(a) });
		expect(r.body).toMatchObject({ id, state: "delivered" });
		await until(() => false, 0).catch(() => {});
		for (let i = 0; i < 100 && (await managedOf(o).usage("2000-01-01")).runs < 1; i++) await scheduler.wait(10);
		expect((await managedOf(o).usage("2000-01-01")).runs).toBe(1);
		await scheduler.wait(50);
		expect(pushes.length).toBe(0);
	});
});

describe("spend", () => {
	it("refuses a run past the agent's daily budget, charged nothing for the refusal", async () => {
		const o = await owner();
		const a = await on(o);
		await setRuntime(o, priced(0.5));
		const epoch = await epochOf(a);
		const ask = async () => {
			const id = askId();
			await request(a, "/remote/ask", { id, from: alpha, to_peer: "helper", text: "t", expected_epoch: epoch });
			return (await request(a, "/remote/asks/" + id, { from: alpha, wait: 5 })).body;
		};
		expect(await ask()).toMatchObject({ close_reason: "ack_with_msg" });
		expect(await ask()).toMatchObject({ close_reason: "ack_with_msg" });
		expect(await ask()).toMatchObject({ state: "settled", close_reason: "budget_exceeded: agent spent $1.00 of $1.00; resets 00:00 UTC" });
		expect(await managedOf(o).usage("2000-01-01")).toMatchObject({ runs: 2, cost_usd: 1 });
	});

	it("admits a burst one at a time: never more runs in flight than allowed, and the reserve holds", async () => {
		const o = await owner();
		const a = await on(o, [{ id: "h1" }, { id: "h2" }, { id: "h3" }, { id: "h4" }, { id: "h5" }, { id: "h6" }]);
		let finish!: () => void;
		const gate = new Promise<void>((resolve) => (finish = resolve));
		let inFlight = 0;
		let peak = 0;
		await setRuntime(o, {
			async run() {
				peak = Math.max(peak, ++inFlight);
				await gate;
				inFlight--;
				return { status: "done", reason: null, text: "ok", usage: { tokensIn: 0, tokensOut: 0, costUsd: 0 } };
			},
		});
		const epoch = await epochOf(a);
		const ids = ["h1", "h2", "h3", "h4", "h5", "h6"].map((agent) => ({ agent, id: askId() }));
		const answers = await Promise.all(ids.map(({ agent, id }) => request(a, "/remote/ask", { id, from: alpha, to_peer: agent, text: "t", expected_epoch: epoch })));
		const states = answers.map((r) => r.body.state);
		expect(states.filter((s) => s === "open").length).toBe(4);
		expect(answers.filter((r) => r.body.state === "settled").map((r) => r.body.close_reason)).toEqual(["busy: 4 runs in flight, the most allowed", "busy: 4 runs in flight, the most allowed"]);
		expect(peak).toBeLessThanOrEqual(4);
		finish();
	});

	it("keeps each tenant's agents and ledger to itself", async () => {
		const o1 = await owner();
		const o2 = await owner();
		const a1 = await on(o1, [{ id: "helper" }]);
		const a2 = await on(o2, [{ id: "mine" }]);
		expect((await request(a2, "/remote/peers", { from: human })).body).toMatchObject({ peers: [{ peer_id: "mine" }] });
		expect(await request(a2, "/remote/ask", { id: askId(), from: alpha, to_peer: "helper", text: "t", expected_epoch: await epochOf(a2) })).toMatchObject({ status: 404 });
		const id = askId();
		await request(a1, "/remote/ask", { id, from: alpha, to_peer: "helper", text: "t", expected_epoch: await epochOf(a1) });
		expect(await request(a2, "/remote/asks/" + id, { from: alpha })).toMatchObject({ body: { close_reason: "not_delivered" } }); // fenced there, unknown
		await request(a1, "/remote/asks/" + id, { from: alpha, wait: 5 });
		expect((await managedOf(o1).usage("2000-01-01")).runs).toBe(1);
		expect((await managedOf(o2).usage("2000-01-01")).runs).toBe(0);
	});
});

describe("the source going away", () => {
	it("ends its wait and frees its hold at once; the run it admitted goes on", async () => {
		const o = await owner();
		const a = await on(o);
		const { runtime, finish } = hanging();
		await setRuntime(o, runtime);
		const id = askId();
		await request(a, "/remote/ask", { id, from: alpha, to_peer: "helper", text: "x", expected_epoch: await epochOf(a) });
		a.ws.send(JSON.stringify({ type: "machine_request", id: "r-wait", machine: "managed", method: "POST", path: "/remote/asks/" + id, body: btoa(JSON.stringify({ from: alpha, wait: 20 })) }));
		await scheduler.wait(100);
		await inside(o, (t) => {
			expect(t.pending.size).toBe(1);
			expect(t.budget.inUse).toBeGreaterThan(0);
		});
		a.ws.close(1000);
		await a.closed;
		await until(() => false, 0).catch(() => {});
		for (let i = 0; i < 100; i++) {
			let done = false;
			await inside(o, (t) => (done = t.pending.size === 0 && t.work.size === 0 && t.budget.inUse === 0));
			if (done) break;
			await scheduler.wait(10);
		}
		await inside(o, (t) => {
			expect(t.pending.size).toBe(0);
			expect(t.work.size).toBe(0);
			expect(t.budget.inUse).toBe(0);
		});
		finish();
		const back = await dial(o, "alpha", "ia");
		const read = await request(back, "/remote/asks/" + id, { from: alpha, wait: 5 });
		expect(read.body).toMatchObject({ state: "settled", close_reason: "ack_with_msg", reply: "late" });
	});
});

describe("a cold start", () => {
	it("ends the runs an earlier instance left working, frees their slots, charges nothing, and a retry reads the result", async () => {
		const o = await owner();
		const a = await on(o, [{ id: "h1" }, { id: "h2" }, { id: "h3" }, { id: "h4" }, { id: "h5" }]);
		const pushes = settledPushes(a);
		const { runtime } = hanging();
		await setRuntime(o, runtime);
		const epoch = await epochOf(a);
		const old = ["h1", "h2", "h3", "h4"].map((agent) => ({ agent, id: askId() }));
		for (const { agent, id } of old) expect((await request(a, "/remote/ask", { id, from: alpha, to_peer: agent, text: "t", expected_epoch: epoch })).body).toMatchObject({ state: "open" });
		const fifth = askId();
		expect((await request(a, "/remote/ask", { id: fifth, from: alpha, to_peer: "h5", text: "t", expected_epoch: epoch })).body).toMatchObject({ close_reason: "busy: 4 runs in flight, the most allowed" });
		await restart(o);
		// The next request wakes a fresh instance (echo runtime again), which
		// has ended the four and owes their settlements to alpha.
		const retry = await request(a, "/remote/ask", { id: old[0].id, from: alpha, to_peer: "h1", text: "t", expected_epoch: epoch });
		expect(retry.body).toMatchObject({ state: "settled", close_reason: "interrupted" });
		await until(() => pushes.length === 4);
		expect(pushes.map((p) => p.body.close_reason)).toEqual(["interrupted", "interrupted", "interrupted", "interrupted"]);
		expect(new Set(pushes.map((p) => p.body.id))).toEqual(new Set(old.map((x) => x.id)));
		for (const { id } of old) expect((await request(a, "/remote/asks/" + id, { from: alpha })).body).toMatchObject({ state: "settled", close_reason: "interrupted" });
		// Slots are free: four new asks run to the end on the fresh instance.
		const fresh = ["h1", "h2", "h3", "h4"].map((agent) => ({ agent, id: askId() }));
		for (const { agent, id } of fresh) expect((await request(a, "/remote/ask", { id, from: alpha, to_peer: agent, text: "t", expected_epoch: epoch })).body).toMatchObject({ state: "open" });
		for (const { id } of fresh) expect((await request(a, "/remote/asks/" + id, { from: alpha, wait: 5 })).body).toMatchObject({ state: "settled", close_reason: "ack_with_msg" });
		// Charged: the four that ran, and nothing for the four interrupted.
		expect((await managedOf(o).usage("2000-01-01")).runs).toBe(4);
	});

	it("settles a record left dispatching as not delivered: it never ran", async () => {
		const o = await owner();
		const a = await on(o);
		const id = askId();
		const created = Math.floor(Date.now() / 1000);
		await runInDurableObject(managedOf(o), async (m: Managed) => {
			await m.impl();
			(m as unknown as { ctx: DurableObjectState }).ctx.storage.sql.exec(
				"INSERT INTO remote_inbound (id, kind, from_machine, from_peer, from_name, from_circle, to_agent, text, created_at, state) VALUES (?, 'ask', 'alpha', ?, ?, 'research', 'helper', 't', ?, 'dispatching')",
				id,
				alpha.peer_id,
				alpha.display_name,
				created,
			);
		});
		await restart(o);
		expect((await request(a, "/remote/asks/" + id, { from: alpha })).body).toMatchObject({ state: "settled", close_reason: "not_delivered" });
		expect((await managedOf(o).usage("2000-01-01")).runs).toBe(0);
	});
});

describe("the managed wait's timer", () => {
	it("is cleared by the answer, and a late answer after the deadline is dropped", async () => {
		const o = await owner();
		const a = await on(o);
		// Every timer the Tenant sets while it answers, and every one it clears.
		const timers = { set: 0, cleared: 0 };
		await runInDurableObject(o.stub, () => {
			const setT = globalThis.setTimeout;
			const clearT = globalThis.clearTimeout;
			globalThis.setTimeout = ((fn: () => void, ms?: number) => {
				timers.set++;
				return setT(fn, ms);
			}) as typeof setTimeout;
			globalThis.clearTimeout = ((t: Parameters<typeof clearTimeout>[0]) => {
				if (t !== undefined && t !== null) timers.cleared++;
				return clearT(t);
			}) as typeof clearTimeout;
		});
		const r = await request(a, "/remote/peers", { from: alpha });
		expect(r.status).toBe(200);
		expect(timers.set).toBeGreaterThan(0);
		expect(timers.cleared).toBe(timers.set); // the deadline timer did not outlive the answer
		await inside(o, (t) => expect(t.pending.size).toBe(0));
		// An answer after the deadline: 504 first, and when it comes it finds
		// no entry and is dropped. A call that fails at once: 502, no entry
		// left, no timer left.
		type Stubbed = { managedStub: () => unknown; machineDeadlineMs: number };
		await runInDurableObject(o.stub, (t: Tenant) => {
			const stubbed = t as unknown as Stubbed;
			stubbed.machineDeadlineMs = 200;
			stubbed.managedStub = () => ({
				remote: () => new Promise((resolve) => setTimeout(() => resolve({ status: 200, body: new Uint8Array() }), 500)),
			});
		});
		timers.set = timers.cleared = 0;
		expect(await request(a, "/remote/peers", { from: alpha })).toEqual({ status: 504, body: { detail: "machine did not respond in time" } });
		await inside(o, (t) => expect(t.pending.size).toBe(0));
		await scheduler.wait(600); // the late answer lands on no entry
		await inside(o, (t) => expect(t.pending.size).toBe(0));
		await runInDurableObject(o.stub, (t: Tenant) => {
			(t as unknown as Stubbed).managedStub = () => {
				throw new Error("no binding");
			};
		});
		timers.set = timers.cleared = 0;
		expect(await request(a, "/remote/peers", { from: alpha })).toEqual({ status: 502, body: { detail: "managed machine failed" } });
		expect(timers.cleared).toBe(timers.set);
		await inside(o, (t) => expect(t.pending.size).toBe(0));
		await runInDurableObject(o.stub, (t: Tenant) => {
			delete (t as unknown as Partial<Stubbed>).managedStub;
		});
		expect((await request(a, "/remote/peers", { from: alpha })).status).toBe(200);
	});
});
