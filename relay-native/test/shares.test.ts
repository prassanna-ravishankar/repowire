// Lane B: share links, against the Worker and D1 in workerd, with a stand-in
// Tenant that records what the share seams (lane A's shareStream and
// shareAsk) are asked for.
import { env } from "cloudflare:workers";
import { describe, expect, it } from "vitest";
import { shows } from "../src/api/shares";
import type { Env } from "../src/env";
import worker from "../src/index";

const E = env as unknown as Env;

function newKey(): string {
	return "rw_test-" + crypto.randomUUID().replaceAll("-", "");
}

type Calls = { stream: [string, string][]; ask: [string, string, string][] };

// owner is a Tenant with one daemon connected whose event stream is frames,
// sent as the given chunks (a frame may be split across them).
function withOwner(chunks: string[] = [], connected = true, status = 200): { env: Env; calls: Calls } {
	const calls: Calls = { stream: [], ask: [] };
	const stub = {
		hasTarget: async () => connected,
		daemons: async () => (connected ? [{ daemon_id: "desk" }] : []),
		shareStream: async (id: string, machine: string) => {
			calls.stream.push([id, machine]);
			const enc = new TextEncoder();
			const body = new ReadableStream<Uint8Array>({
				async start(c) {
					for (const chunk of chunks) c.enqueue(enc.encode(chunk));
					c.close();
				},
			});
			return new Response(body, { status, headers: { "Content-Type": "text/event-stream" } });
		},
		shareAsk: async (id: string, machine: string, body: string) => {
			calls.ask.push([id, machine, body]);
			return new Response('{"ok":true}', { headers: { "Content-Type": "application/json" } });
		},
	};
	return { env: { ...E, TENANT: { getByName: () => stub } as unknown as Env["TENANT"] }, calls };
}

async function call(e: Env, path: string, init: RequestInit & { key?: string } = {}): Promise<Response> {
	const headers = new Headers(init.headers);
	if (init.key) headers.set("X-API-Key", init.key);
	return worker.fetch(new Request("https://relay.test" + path, { ...init, headers }), e);
}

async function create(e: Env, owner: string, body: Record<string, unknown>): Promise<Record<string, string>> {
	const r = await call(e, "/api/v1/share", { method: "POST", key: owner, body: JSON.stringify(body) });
	expect(r.status, await r.clone().text()).toBe(200);
	return r.json();
}

describe("shares", () => {
	it("are created, listed, viewed and revoked by their owner only", async () => {
		const { env: e } = withOwner();
		const owner = newKey();
		const s = await create(e, owner, { peer_name: "<alice>", permissions: "rw", ttl_secs: 300 });
		expect(s.share_id).toMatch(/^sh_[A-Za-z0-9_-]{16}$/);
		const listed = (await (await call(e, "/api/v1/share", { key: owner })).json()) as { share_id: string }[];
		expect(listed.map((x) => x.share_id)).toEqual([s.share_id]);
		const page = await call(e, `/s/${s.share_id}`);
		expect(page.status).toBe(200);
		const html = await page.text();
		expect(html).toContain("@&lt;alice&gt;");
		expect(html).not.toContain("<alice>");
		const stranger = await call(e, `/api/v1/share/${s.share_id}`, { method: "DELETE", key: newKey() });
		expect(stranger.status).toBe(403);
		expect(await (await call(e, `/api/v1/share/${s.share_id}`, { method: "DELETE", key: owner })).json()).toEqual({ ok: true, share_id: s.share_id });
		expect((await call(e, `/s/${s.share_id}`)).status).toBe(404);
	});

	it("are capped, as Go's are not: 30 days at most, and 100 live a tenant", async () => {
		const { env: e } = withOwner();
		const owner = newKey();
		const post = (ttl?: number) => call(e, "/api/v1/share", { method: "POST", key: owner, body: JSON.stringify({ peer_name: "alice", ttl_secs: ttl }) });
		expect((await post(30 * 86400)).status).toBe(200);
		const over = await post(30 * 86400 + 1);
		expect([over.status, await over.text()]).toEqual([400, '{"detail":"ttl_secs must be at most 2592000 (30 days)"}\n']);
		// 99 more live links fill the tenant's 100; the next is refused.
		const tenant = "token-" + (await (await import("../src/keys")).secretHash(owner));
		const now = Date.now() * 1e6;
		await E.RELAY_DB.batch(
			Array.from({ length: 99 }, (_, i) =>
				E.RELAY_DB.prepare("INSERT INTO relay_shares(share_id,user_id,peer_name,peer_id,machine,permissions,created_at,expires_at) VALUES(?,?,'alice','','','ro',?,?)").bind(`sh_cap${i}`, tenant, now, now + 3.6e12),
			),
		);
		const full = await post();
		expect([full.status, await full.text()]).toEqual([429, '{"detail":"too many live share links (100); revoke some first"}\n']);
		// An expired link holds no slot.
		await E.RELAY_DB.prepare("UPDATE relay_shares SET expires_at=? WHERE share_id='sh_cap0'").bind(now - 1).run();
		expect((await post()).status).toBe(200);
		expect((await post()).status).toBe(429);
	});

	it("need a connected daemon to be created, and a body Go would decode", async () => {
		const owner = newKey();
		expect((await call(withOwner([], false).env, "/api/v1/share", { method: "POST", key: owner, body: '{"peer_name":"a"}' })).status).toBe(502);
		const { env: e } = withOwner();
		for (const body of ['{"peer_name":" "}', '{"peer_name":"a","permissions":"admin"}', '{"peer_name":"a","ttl_secs":0}', '{"peer_name":"a","ttl_secs":1.5}', "[]"]) {
			expect((await call(e, "/api/v1/share", { method: "POST", key: owner, body })).status, body).toBe(400);
		}
	});

	it("send an ask from guest as Go's bytes, through shareAsk with the share's machine", async () => {
		const { env: e, calls } = withOwner();
		const owner = newKey();
		const rw = await create(e, owner, { peer_name: "alice", machine: "laptop", permissions: "rw" });
		const r = await call(e, `/s/${rw.share_id}/ask?machine=elsewhere`, { method: "POST", body: JSON.stringify({ text: " hi <b>\u2028x " }) });
		expect(r.status).toBe(200);
		expect(calls.ask).toEqual([[rw.share_id, "laptop", '{"from_peer":"guest","text":"hi \\u003cb\\u003e\\u2028x","to_peer":"alice"}']]);
		const ro = await create(e, owner, { peer_name: "alice" });
		expect((await call(e, `/s/${ro.share_id}/ask`, { method: "POST", body: '{"text":"hi"}' })).status).toBe(403);
		expect((await call(e, `/s/${rw.share_id}/ask`, { method: "POST", body: '{"text":"  "}' })).status).toBe(400);
	});

	it("stream only the shared peer's events, whole frames, and comments", async () => {
		const frames = [
			'data: {"type":"peer_online","peer":"alice"}\n\n',
			': keepalive\n\n',
			'data: {"type":"peer_online","peer":"bob"}\n\n',
			'data: {"type":"inbox_item","peer":"alice"}\n\n',
			'data: {"type":"chat","from_peer":"alice","text":"x"}\n\n',
		].join("");
		// Split mid-frame, to prove frames are reassembled before filtering.
		const { env: e, calls } = withOwner([frames.slice(0, 30), frames.slice(30, 100), frames.slice(100)]);
		const s = await create(e, newKey(), { peer_name: "alice" });
		const r = await call(e, `/s/${s.share_id}/stream?machine=elsewhere`);
		expect(r.status).toBe(200);
		expect(await r.text()).toBe('data: {"type":"peer_online","peer":"alice"}\n\n: keepalive\n\ndata: {"type":"chat","from_peer":"alice","text":"x"}\n\n');
		expect(calls.stream).toEqual([[s.share_id, ""]]);
	});

	it("filter a daemon's stream whatever its status, as Go's streamTunnel does", async () => {
		const { env: e } = withOwner(['data: {"type":"peer_online","peer":"bob"}\n\ndata: {"type":"x","peer":"alice"}\n\n'], true, 500);
		const s = await create(e, newKey(), { peer_name: "alice" });
		const r = await call(e, `/s/${s.share_id}/stream`);
		expect([r.status, await r.text()]).toEqual([500, 'data: {"type":"x","peer":"alice"}\n\n']);
	});

	it("answer Go's 503 when the owner's machine leaves between the check and the call", async () => {
		const { env: e } = withOwner();
		const owner = newKey();
		const s = await create(e, owner, { peer_name: "alice", permissions: "rw" });
		// The Tenant: online for the check, then gone, refusing as A's does.
		let checks = 0;
		const stub = {
			hasTarget: async () => ++checks === 1,
			shareStream: async () => new Response('{"detail":"No daemon connected"}\n', { status: 502 }),
			shareAsk: async () => new Response('{"detail":"No daemon connected"}\n', { status: 502 }),
		};
		const raced = { ...E, TENANT: { getByName: () => stub } as unknown as Env["TENANT"] };
		const stream = await call(raced, `/s/${s.share_id}/stream`);
		expect([stream.status, await stream.text()]).toEqual([503, '{"detail":"Session owner not connected"}\n']);
		checks = 0;
		const ask = await call(raced, `/s/${s.share_id}/ask`, { method: "POST", body: '{"text":"hi"}' });
		expect([ask.status, await ask.text()]).toEqual([503, '{"detail":"Session owner not connected"}\n']);
	});

	it("end a stream with share_expired once the share is gone", async () => {
		const { env: e } = withOwner(['data: {"type":"peer_online","peer":"alice"}\n\n']);
		const owner = newKey();
		const s = await create(e, owner, { peer_name: "alice" });
		const r = await call(e, `/s/${s.share_id}/stream`);
		await call(e, `/api/v1/share/${s.share_id}`, { method: "DELETE", key: owner });
		expect(await r.text()).toBe('data: {"type":"share_expired"}\n\n');
	});

	it("are refused once expired, with Go's texts", async () => {
		const { env: e } = withOwner();
		const s = await create(e, newKey(), { peer_name: "alice", permissions: "rw" });
		await E.RELAY_DB.prepare("UPDATE relay_shares SET expires_at=? WHERE share_id=?").bind((Date.now() - 1000) * 1e6, s.share_id).run();
		const page = await call(e, `/s/${s.share_id}`);
		expect([page.status, await page.text()]).toEqual([404, "Share link not found or expired.\n"]);
		expect(await (await call(e, `/s/${s.share_id}/ask`, { method: "POST", body: '{"text":"hi"}' })).json()).toEqual({ detail: "Share not found or expired" });
	});

	it("match by peer_id when the share has one, so a rename keeps the stream", () => {
		const s = { peer_id: "p1", peer_name: "alice" };
		expect(shows(s, { type: "peer_online", peer_id: "p1", peer: "renamed" })).toBe(true);
		expect(shows(s, { type: "peer_online", peer: "alice" })).toBe(false);
		expect(shows({ peer_id: "", peer_name: "alice" }, { type: "runtime_activity", peer: "alice" })).toBe(false);
	});
});
