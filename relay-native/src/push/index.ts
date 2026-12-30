// Lane D's two seams with the Tenant object (lane A calls both through
// ctx.waitUntil, never on a response path):
//   handlePush: a daemon's push frame, answered with a push_result under its id.
//   observeRegistration: an app's device registration seen through the tunnel,
//     which opens a possession challenge (store.ts says why).
// A port of relayserver/server.go's pushWork and observePushRegistration.
import * as proto from "../proto.gen";
import { type Apns, apnsFrom, post } from "./apns";
import type { PushEnv } from "./env";
import { normalToken, openChallenge, owned, unbind, validDeviceToken } from "./store";

export { dropKeyBindings } from "./store";
export type { PushEnv } from "./env";

type Frame = Record<string, unknown>;
const MAX_DEVICES = 10;

// A fixed window per tenant, shared by pushes and challenges, so one key
// cannot flood APNs. It lives in the isolate, as Go's lives in the process: a
// daemon flooding pushes keeps its object awake, and an eviction only resets
// a window nobody is filling.
const PUSHES_PER_MINUTE = 30;
const windows = new Map<string, { start: number; count: number }>();

function allow(tenant: string, now = Date.now()): boolean {
	for (const [t, w] of windows) if (now - w.start >= 60_000) windows.delete(t);
	const w = windows.get(tenant) ?? { start: now, count: 0 };
	if (w.count >= PUSHES_PER_MINUTE) return false;
	w.count++;
	windows.set(tenant, w);
	return true;
}

// apnsOrError is push's config, or the push_result error a daemon gets.
function apnsOrError(env: PushEnv): Apns | string {
	const apns = apnsFrom(env);
	return apns ?? "push is not configured on this relay";
}

export async function handlePush(env: PushEnv, frame: Frame, from: { tenant: string; daemonId: string; send: (frame: Frame) => void }): Promise<void> {
	let result: { invalid?: string[]; unbound?: string[]; error?: string };
	try {
		result = await push(env, frame, from.tenant);
	} catch (e) {
		result = { error: `push failed: ${e instanceof Error ? e.message : String(e)}` };
	}
	const out: Frame = { type: proto.RelayPushResult, id: frame.id };
	if (result.invalid?.length) out.invalid_tokens = result.invalid;
	if (result.unbound?.length) out.unbound_tokens = result.unbound;
	if (result.error) out.error = result.error;
	from.send(out);
}

type Device = { token: string; environment: string };

// push delivers one frame to the devices bound to tenant. Tokens bound to
// nobody or to another tenant are not sent to: they come back unbound (the
// daemon keeps them; the app re-registers on launch). Tokens APNs reports
// dead come back invalid and are unbound.
async function push(env: PushEnv, frame: Frame, tenant: string): Promise<{ invalid?: string[]; unbound?: string[]; error?: string }> {
	const apns = apnsOrError(env);
	if (typeof apns === "string") return { error: apns };
	if (!allow(tenant)) return { error: "push rate limit exceeded" };
	const devices = parseDevices(frame.devices);
	if (!devices) return { error: "invalid push frame" };
	const mine = await owned(env.RELAY_DB, tenant, devices.map((d) => normalToken(d.token)));
	const bound = devices.filter((d) => mine.has(normalToken(d.token)));
	const unbound = devices.filter((d) => !mine.has(normalToken(d.token))).map((d) => d.token);
	if (!bound.length) return { unbound, error: "no device token is registered to this relay key; open the app to register it" };
	const payload = {
		aps: { alert: { title: str(frame.title), body: str(frame.body) }, sound: "default", "thread-id": str(frame.thread_id), category: str(frame.category) },
		repowire: frame.data ?? null,
	};
	const sent = await Promise.all(
		bound.slice(0, MAX_DEVICES).map(async (d) => {
			const host = apns.host(d.environment);
			if (!host || !validDeviceToken(d.token)) return { token: d.token, dead: true };
			return { token: d.token, ...(await post(apns, host, d.token, "alert", payload, str(frame.push_id))) };
		}),
	);
	const invalid = sent.filter((s) => s.dead).map((s) => s.token);
	await Promise.all(invalid.map((t) => unbind(env.RELAY_DB, normalToken(t), tenant)));
	const errors = sent.flatMap((s) => ("error" in s && s.error ? [s.error] : []));
	return { invalid, unbound, error: errors.join("\n") };
}

// parseDevices reads the frame's devices as Go's pushFrame decodes them:
// a missing list is empty, anything else malformed refuses the frame.
function parseDevices(raw: unknown): Device[] | null {
	if (raw == null) return [];
	if (!Array.isArray(raw)) return null;
	const out: Device[] = [];
	for (const d of raw) {
		if (typeof d !== "object" || d === null) return null;
		const { token, environment } = d as Record<string, unknown>;
		if ((token != null && typeof token !== "string") || (environment != null && typeof environment !== "string")) return null;
		out.push({ token: token ?? "", environment: environment ?? "" });
	}
	return out;
}

function str(value: unknown): string {
	return typeof value === "string" ? value : "";
}

// observesBody says whether observeRegistration reads a request's body: only
// an app's push device registration. The Tenant keeps no other tunnelled
// body once it is sent.
export function observesBody(method: string, path: string): boolean {
	return method === "POST" && path === "/push/devices";
}

// observeRegistration follows the app's device registry through the tunnel.
// An accepted POST /push/devices opens a possession challenge (it never binds
// by itself); an accepted DELETE /push/devices/{token} unbinds the token if
// this tenant holds it. Any other request is ignored, so the Tenant calls it
// after every tunnelled response.
export async function observeRegistration(env: PushEnv, req: { method: string; path: string; body: Uint8Array }, status: number, tenant: string): Promise<void> {
	if (status < 200 || status >= 300 || !tenant) return;
	if (req.method === "DELETE" && req.path.startsWith("/push/devices/")) {
		return unbind(env.RELAY_DB, normalToken(req.path.slice("/push/devices/".length)), tenant);
	}
	if (!observesBody(req.method, req.path)) return;
	let reg: { token?: unknown; environment?: unknown };
	try {
		reg = JSON.parse(new TextDecoder().decode(req.body));
	} catch {
		return;
	}
	const token = normalToken(str(reg?.token));
	if (!validDeviceToken(token)) return;
	const apns = apnsFrom(env);
	if (!apns || typeof apns === "string" || !allow(tenant)) return; // push is off, or this tenant is over its rate
	const environment = str(reg.environment) || "production";
	const host = apns.host(environment);
	if (!host) return console.warn(`relay APNs: unknown APNs environment "${environment}", not verifying a token for ${tenant}`);
	const nonce = await openChallenge(env.RELAY_DB, token, tenant);
	if (!nonce) return console.warn(`relay APNs: challenge table full, not verifying a token for ${tenant}`);
	const sent = await post(apns, host, token, "background", { aps: { "content-available": 1 }, repowire: { verify: nonce } });
	if (sent.error || sent.dead) console.warn(`relay APNs: challenge push failed: ${sent.error ?? "dead token"}`);
}
