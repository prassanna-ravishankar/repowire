// Helpers shared by the managed tests: ids and principals, the managed
// object of an owner, machine_request round trips, settlement pushes, and
// turning a tenant's managed machine on with a test runtime.
import { runInDurableObject } from "cloudflare:test";
import { env } from "cloudflare:workers";
import { expect } from "vitest";
import type { Env } from "../src/env";
import type { Managed } from "../src/managed/object";
import { type Runtime, echoRuntime } from "../src/managed/runtime";
import * as proto from "../src/proto.gen";
import type { Tenant } from "../src/tenant";
import { type Daemon, type Owner, dial } from "./daemon";

export const bindings = env as unknown as Env;
export const managedOf = (o: Owner) => bindings.MANAGED!.getByName(o.tenant);
export const hex32 = () => [...crypto.getRandomValues(new Uint8Array(16))].map((b) => b.toString(16).padStart(2, "0")).join("");
export const askId = (at = Math.floor(Date.now() / 1000)) => `ask-${at}-${hex32()}`;
export const notifyId = () => `notif-${Math.floor(Date.now() / 1000)}-${hex32()}`;
export const alpha = { peer_id: "peer-alpha", display_name: "alpha-agent", circle: "research" };
export const human = { peer_id: "repow-human", display_name: "human", circle: "@human" };

export type Reply = { status: number; body: Record<string, unknown> };
export type Internals = { pending: Map<string, unknown>; work: Map<string, unknown>; budget: { inUse: number } };
export const inside = (o: Owner, fn: (t: Internals) => void) => runInDurableObject(o.stub, (t: Tenant) => fn(t as unknown as Internals));
// restart drops the Managed object's loaded behaviour, so its next call
// builds a fresh instance over the same storage: a cold start.
export const restart = (o: Owner) => runInDurableObject(managedOf(o), (m: Managed) => {
	(m as unknown as { loaded?: unknown }).loaded = undefined;
});
export const hanging = () => {
	let finish!: () => void;
	const gate = new Promise<void>((resolve) => (finish = resolve));
	const runtime: Runtime = { async run() { await gate; return { status: "done", reason: null, text: "late", usage: { tokensIn: 0, tokensOut: 0, costUsd: 0, basis: "reported" } }; } };
	return { runtime, finish };
};

// request sends one machine_request from d to managed and waits for its answer.
export async function request(d: Daemon, path: string, body: unknown, machine = "managed"): Promise<Reply> {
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
export function settledPushes(d: Daemon): { from: string; path: string; body: Record<string, unknown> }[] {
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

export async function until(check: () => boolean, tries = 300): Promise<void> {
	for (let i = 0; i < tries && !check(); i++) await scheduler.wait(10);
	expect(check()).toBe(true);
}

export async function epochOf(d: Daemon): Promise<string> {
	return (await request(d, "/remote/peers", { from: alpha })).body.store_epoch as string;
}

// on turns managed on for o with one agent in alpha's circle, and dials alpha.
export async function on(o: Owner, agents: { id: string; circle?: string }[] = [{ id: "helper" }]): Promise<Daemon> {
	expect(await o.stub.managedSet(true)).toEqual({ status: 200 });
	for (const a of agents) expect((await o.stub.managedCreateAgent({ ...a, circle: a.circle ?? "research" })).status).toBe(201);
	// Echo is test-only: without a provider configured the tenant's runtime
	// refuses every run, so each test that runs one installs echo.
	await setRuntime(o, echoRuntime);
	return dial(o, "alpha", "ia");
}

export function setRuntime(o: Owner, runtime: Runtime): Promise<void> {
	return runInDurableObject(managedOf(o), async (m: Managed) => {
		(await m.impl()).runtime = runtime;
	});
}

export const priced = (costUsd: number, text = "ok"): Runtime => ({ async run() { return { status: "done", reason: null, text, usage: { tokensIn: 10, tokensOut: 5, costUsd, basis: "reported" } }; } });
