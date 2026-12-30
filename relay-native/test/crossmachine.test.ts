// Cross-machine requests at their bounds: the 16 + 64 queue, deadlines, frame
// sizes in bytes, the shared body budget, pass-through bodies, and a source
// that goes away.
import { runInDurableObject } from "cloudflare:test";
import { describe, expect, it } from "vitest";
import * as proto from "../src/proto.gen";
import type { Tenant } from "../src/tenant";
import { Budget } from "../src/tunnel/budget";
import { MACHINE_QUEUE, MACHINE_WORKERS, passBody } from "../src/tunnel/crossmachine";
import { byteLength } from "../src/wire";
import { type Daemon, type Owner, dial, owner, waitFor } from "./daemon";

type Internals = { machineDeadlineMs: number; budget: Budget; pending: Map<string, unknown>; work: Map<string, unknown> };
const inside = (o: Owner, fn: (t: Internals) => void) => runInDurableObject(o.stub, (instance: Tenant) => fn(instance as unknown as Internals));

const ask = (d: Daemon, id: string, extra: Record<string, unknown> = {}) =>
	d.ws.send(JSON.stringify({ type: "machine_request", id, machine: "beta", method: "POST", path: "/remote/x", ...extra }));

async function answered(d: Daemon, id: string, tries = 300): Promise<{ status: number; body: string }> {
	for (let i = 0; i < tries; i++) {
		const f = d.frames.find((f) => f.type === "machine_response" && f.id === id);
		if (f) return { status: f.status as number, body: f.body as string };
		await scheduler.wait(10);
	}
	throw new Error(`no machine_response ${id}`);
}

const detail = (b64: string) => atob(b64);
const remotes = (d: Daemon) => d.frames.filter((f) => f.type === proto.RelayRemoteRequest);

async function pair(): Promise<{ o: Owner; alpha: Daemon; beta: Daemon }> {
	const o = await owner();
	return { o, alpha: await dial(o, "alpha", "a"), beta: await dial(o, "beta", "b") };
}

async function until(check: () => boolean): Promise<void> {
	for (let i = 0; i < 300 && !check(); i++) await scheduler.wait(10);
	expect(check()).toBe(true);
}

describe("the queue", () => {
	it("runs 16, holds 64, refuses the next 429, and runs a waiting one when a running one ends", async () => {
		const { alpha, beta } = await pair();
		for (let i = 0; i < MACHINE_WORKERS + MACHINE_QUEUE; i++) ask(alpha, `r${i}`);
		ask(alpha, "over");
		expect(await answered(alpha, "over")).toEqual({ status: 429, body: btoa('{"detail":"overloaded, not processed"}') });
		await until(() => remotes(beta).length === MACHINE_WORKERS);
		await scheduler.wait(50);
		expect(remotes(beta).length).toBe(MACHINE_WORKERS); // the 64 wait
		const first = remotes(beta)[0];
		beta.ws.send(JSON.stringify({ type: "http_response", request_id: first.request_id, status: 200, body: btoa("one") }));
		expect(await answered(alpha, "r0")).toEqual({ status: 200, body: btoa("one") });
		await until(() => remotes(beta).length === MACHINE_WORKERS + 1); // a waiting one runs
	});

	it("starts a waiting request's deadline when it runs", async () => {
		const { o, alpha, beta } = await pair();
		await inside(o, (t) => (t.machineDeadlineMs = 300));
		for (let i = 0; i < MACHINE_WORKERS + 1; i++) ask(alpha, `r${i}`);
		await until(() => remotes(beta).length === MACHINE_WORKERS + 1); // the 17th ran once the first 16 timed out
		const late = remotes(beta)[MACHINE_WORKERS];
		const ran = Date.now();
		expect((late.deadline as number) - ran).toBeGreaterThan(150);
		expect((await answered(alpha, `r${MACHINE_WORKERS}`)).status).toBe(504);
	});
});

describe("deadline", () => {
	it("answers 504 in Go's words, and drops the machine's late answer", async () => {
		const { o, alpha, beta } = await pair();
		await inside(o, (t) => (t.machineDeadlineMs = 100));
		ask(alpha, "slow");
		const remote = await waitFor(beta, proto.RelayRemoteRequest);
		const a = await answered(alpha, "slow");
		expect([a.status, detail(a.body)]).toEqual([504, '{"detail":"machine did not respond in time"}']);
		beta.ws.send(JSON.stringify({ type: "http_response", request_id: remote.request_id, status: 200, body: btoa("late") }));
		await scheduler.wait(50);
		expect(alpha.frames.filter((f) => f.id === "slow").length).toBe(1);
	});
});

describe("sizes", () => {
	it("refuses a request whose frame passes 16 MiB in UTF-8, though not in UTF-16 units, 413", async () => {
		const { alpha } = await pair();
		const path = "/remote/" + "é".repeat(9 << 20); // 9 Mi units, 18 MiB of UTF-8
		expect(path.length).toBeLessThan(proto.RelayFrameLimit);
		ask(alpha, "big", { path });
		const a = await answered(alpha, "big");
		expect([a.status, detail(a.body)]).toEqual([413, '{"detail":"request is larger than the tunnel carries"}']);
	});

	it("answers 502 when the machine's answer would not fit the source's tunnel", async () => {
		const { alpha, beta } = await pair();
		ask(alpha, "huge");
		const remote = await waitFor(beta, proto.RelayRemoteRequest);
		beta.ws.send(JSON.stringify({ type: "http_response", request_id: remote.request_id, status: 200, body: "A".repeat(proto.RelayFrameLimit) }));
		const a = await answered(alpha, "huge");
		expect([a.status, detail(a.body)]).toEqual([502, `{"detail":"the machine's answer is larger than the tunnel carries"}`]);
	});

	it("counts bytes, not UTF-16 units", () => {
		expect(byteLength("aé€😀")).toBe(1 + 2 + 3 + 4);
	});
});

describe("bodies", () => {
	it("pass through as base64, untouched, both ways", async () => {
		const { alpha, beta } = await pair();
		const sent = btoa("x".repeat(1000));
		ask(alpha, "echo", { body: sent });
		const remote = await waitFor(beta, proto.RelayRemoteRequest);
		expect(remote.body).toBe(sent);
		const back = "aGVs\nbG8=";
		beta.ws.send(JSON.stringify({ type: "http_response", request_id: remote.request_id, status: 200, body: back }));
		expect((await answered(alpha, "echo")).body).toBe(back);
	});

	it("are sent empty when they are not base64 Go would decode", () => {
		expect(passBody("aGVsbG8=")).toBe("aGVsbG8=");
		expect(passBody("aGVsbG8")).toBe("");
		expect(passBody("aGV$bG8=")).toBe("");
	});
});

describe("the body budget", () => {
	it("refuses a cross-machine request and a tunnel request past it 429, and holds nothing after", async () => {
		const { o, alpha, beta } = await pair();
		await inside(o, (t) => (t.budget = new Budget(1000)));
		ask(alpha, "fits", { body: btoa("x".repeat(300)) });
		const remote = await waitFor(beta, proto.RelayRemoteRequest);
		ask(alpha, "over", { body: btoa("x".repeat(600)) });
		const a = await answered(alpha, "over");
		expect([a.status, detail(a.body)]).toEqual([429, '{"detail":"The relay is carrying too much for this account right now; try again shortly"}']);
		const r = await o.stub.tunnelRequest(new Request("https://relay/peers?machine=beta", { method: "POST", body: "y".repeat(600) }));
		expect(r.status).toBe(429);
		beta.ws.send(JSON.stringify({ type: "http_response", request_id: remote.request_id, status: 200, body: "" }));
		await answered(alpha, "fits");
		await inside(o, (t) => expect(t.budget.inUse).toBe(0));
	});

	it("holds a waiting request's body from admission, refuses one that does not fit before it waits, and frees both when the source goes (#1507)", async () => {
		const { o, alpha, beta } = await pair();
		await inside(o, (t) => (t.budget = new Budget(1000)));
		for (let i = 0; i < MACHINE_WORKERS; i++) ask(alpha, `r${i}`);
		await until(() => remotes(beta).length === MACHINE_WORKERS);
		const body = btoa("x".repeat(300)); // 400 bytes held
		ask(alpha, "waits", { body });
		await scheduler.wait(50);
		await inside(o, (t) => expect(t.budget.inUse).toBe(byteLength(body)));
		ask(alpha, "over", { body: btoa("x".repeat(600)) }); // the queue has room; the budget does not
		const a = await answered(alpha, "over");
		expect([a.status, detail(a.body)]).toEqual([429, '{"detail":"The relay is carrying too much for this account right now; try again shortly"}']);
		alpha.ws.close(1000);
		await alpha.closed;
		await scheduler.wait(50);
		await inside(o, (t) => expect(t.budget.inUse).toBe(0));
	});

	it("holds a running request's body until its answer is passed on, then nothing", async () => {
		const { o, alpha, beta } = await pair();
		const body = btoa("y".repeat(3000));
		ask(alpha, "runs", { body });
		const remote = await waitFor(beta, proto.RelayRemoteRequest);
		expect(remote.body).toBe(body);
		await inside(o, (t) => expect(t.budget.inUse).toBe(byteLength(body)));
		beta.ws.send(JSON.stringify({ type: "http_response", request_id: remote.request_id, status: 200, body }));
		expect(await answered(alpha, "runs")).toEqual({ status: 200, body });
		await inside(o, (t) => expect(t.budget.inUse).toBe(0));
	});

	it("is a budget: reserve what fits, release what was held", () => {
		const b = new Budget(10);
		expect([b.reserve(6), b.reserve(5), b.reserve(4)]).toEqual([true, false, true]);
		b.release(6);
		expect(b.inUse).toBe(4);
		expect(b.reserve(11)).toBe(false);
	});
});

describe("a source that goes away", () => {
	it("ends its running requests and drops its waiting ones; a machine's later answer finds nothing", async () => {
		const { o, alpha, beta } = await pair();
		for (let i = 0; i < MACHINE_WORKERS + 2; i++) ask(alpha, `r${i}`);
		await until(() => remotes(beta).length === MACHINE_WORKERS);
		alpha.ws.close(1000);
		await alpha.closed;
		await scheduler.wait(50);
		await inside(o, (t) => {
			expect(t.pending.size).toBe(0);
			expect(t.work.size).toBe(0);
			expect(t.budget.inUse).toBe(0);
		});
		const remote = remotes(beta)[0];
		beta.ws.send(JSON.stringify({ type: "http_response", request_id: remote.request_id, status: 200, body: "" }));
		await scheduler.wait(50);
		expect(remotes(beta).length).toBe(MACHINE_WORKERS); // the waiting two never ran
	});
});
