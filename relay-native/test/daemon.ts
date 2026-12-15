// Test helpers: an owner (a key and its Tenant), daemons dialled into it,
// and calls through the Worker's front door.
import { env } from "cloudflare:workers";
import { expect } from "vitest";
import type { Env } from "../src/env";
import worker from "../src/index";
import { secretHash } from "../src/keys";
import type { Tenant } from "../src/tenant";
import { RELAY_KEY_HASH, RELAY_KEY_RECORDED } from "../src/tunnel/conn";

export type Daemon = { ws: WebSocket; frames: Record<string, unknown>[]; closed: Promise<number> };
export type Owner = { key: string; tenant: string; stub: DurableObjectStub<Tenant> };

export async function owner(): Promise<Owner> {
	const key = "rw_machines-" + crypto.randomUUID().replaceAll("-", "");
	const tenant = "token-" + (await secretHash(key));
	return { key, tenant, stub: env.TENANT.getByName(tenant) };
}

export function call(o: Owner, path: string, init: RequestInit = {}): Promise<Response> {
	const headers = new Headers(init.headers);
	headers.set("X-API-Key", o.key);
	return worker.fetch(new Request("https://relay.test" + path, { ...init, headers }), env as unknown as Env);
}

// dial connects a daemon with key "k", a recorded key (one with a registry
// row) unless recorded is false.
export async function dial(o: Owner, daemon: string, install: string, recorded = true): Promise<Daemon> {
	const r = await o.stub.fetch(`https://tenant/op/dial?daemon_id=${daemon}&install=${install}`, {
		headers: { Upgrade: "websocket", [RELAY_KEY_HASH]: "k", ...(recorded ? { [RELAY_KEY_RECORDED]: "1" } : {}) },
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
export async function hello(d: Daemon, inbox: boolean, extra: Record<string, unknown> = {}): Promise<Record<string, unknown>> {
	const before = d.frames.length;
	d.ws.send(JSON.stringify({ type: "machine_hello", backends: ["claude-code"], capabilities: { inbox }, ...extra }));
	return waitFor(d, "machine_hello_ack", before);
}

export async function waitFor(d: Daemon, type: string, after = 0): Promise<Record<string, unknown>> {
	for (let i = 0; i < 100; i++) {
		const f = d.frames.slice(after).find((f) => f.type === type);
		if (f) return f;
		await scheduler.wait(10);
	}
	throw new Error(`no ${type} frame`);
}

export async function leave(d: Daemon): Promise<void> {
	d.ws.close(1000);
	await d.closed;
	await scheduler.wait(20);
}


// keyRow records a key in the registry under o's tenant, revoked or with an
// end (epoch ms) if given: the Tenant reads it when a key's end comes due
// and in its sweep (the test daemons dial with hash "k").
export async function keyRow(o: { tenant: string }, hash: string, { revoked = false, ends = null as number | null } = {}): Promise<void> {
	await env.RELAY_DB.prepare("DELETE FROM relay_keys WHERE key_hash=?").bind(hash).run();
	await env.RELAY_DB.prepare("INSERT INTO relay_keys(key_hash,tenant_id,key_id,origin,label,created_at,revoked_at,expires_at) VALUES(?,?,?,?,?,?,?,?)")
		.bind(hash, o.tenant, "key_" + crypto.randomUUID(), "rotation", "desk", Date.now() * 1e6, revoked ? Date.now() * 1e6 : null, ends === null ? null : ends * 1e6)
		.run();
}
