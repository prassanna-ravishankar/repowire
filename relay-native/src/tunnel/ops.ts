// The Tenant's entries (../tenant.ts) and the only ways to them. A route
// picks one after the checks its kind needs (routes.ts); a client's path and
// query are data to an entry, never what picks it, so no caller that
// forwards a client request (lane B's /d/ tunnel, shares, MCP) can reach a
// dial or a live stream.
import type { Env } from "../env";
import type { APIKey } from "../keys";
import { RELAY_KEY_ENDS, RELAY_KEY_HASH, RELAY_KEY_RECORDED } from "./conn";

// DIAL_OP is the one URL Tenant.fetch answers: a daemon's dial. A WebSocket
// cannot cross RPC (workerd: DataCloneError), so dial is a fetch, to a URL
// only dialTenant builds.
export const DIAL_OP = "https://tenant/op/dial";

// The key a stream uses: its hash, when it stops working (epoch ms; 0 for a
// key not in a rotation overlap), and whether it has a registry row (the
// only keys that can change without the Tenant hearing: Tenant.swept).
export type KeyUse = { hash: string; ends: number; recorded: boolean };

// dialTenant is a daemon's dial, once its key is one that may dial: the
// daemon's id and install from its URL, and the key's hash and end in
// headers set over any the daemon sent.
export function dialTenant(env: Env, request: Request, valid: APIKey): Promise<Response> {
	const from = new URL(request.url);
	const op = new URL(DIAL_OP);
	op.searchParams.set("daemon_id", from.searchParams.get("daemon_id") ?? "");
	op.searchParams.set("install", from.searchParams.get("install") ?? "");
	const headers = new Headers(request.headers);
	headers.set(RELAY_KEY_HASH, valid.hash);
	if (valid.ends) headers.set(RELAY_KEY_ENDS, String(valid.ends));
	else headers.delete(RELAY_KEY_ENDS);
	if (valid.keyId) headers.set(RELAY_KEY_RECORDED, "1");
	else headers.delete(RELAY_KEY_RECORDED);
	return env.TENANT.getByName(valid.tenant).fetch(new Request(op, { method: request.method, headers }));
}

// streamTenant is a client's event or pane stream.
export function streamTenant(env: Env, request: Request, valid: APIKey): Promise<Response> {
	return env.TENANT.getByName(valid.tenant).streamRequest(clientRequest(request), { hash: valid.hash, ends: valid.ends ?? 0, recorded: valid.keyId !== "" });
}

// toTenant is any other client request, buffered through the tunnel to the
// machine it names, whatever its path.
export function toTenant(env: Env, request: Request, valid: APIKey): Promise<Response> {
	return env.TENANT.getByName(valid.tenant).tunnelRequest(clientRequest(request));
}

// clientRequest drops a client's X-Relay-Share, which never means anything
// (shares use the share RPCs).
function clientRequest(request: Request): Request {
	const headers = new Headers(request.headers);
	headers.delete("X-Relay-Share");
	return new Request(request, { headers });
}
