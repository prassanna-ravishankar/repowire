// Lane A: daemon dials, the tunnel and streams (Tenant DO in ../tenant.ts).
import type { Env } from "../env";
import { type APIKey, DEVICE_KEY_ERROR, cookieKey, headerKey, requestKey, sendsHeaderKey, validKeyShape, validate } from "../keys";
import { type Route, route } from "../route";
import { RELAY_KEY_ENDS, RELAY_KEY_HASH } from "./conn";
import { goError, goJSON } from "../wire";

// Lane A's REST views read the Tenant's live state, so they live here, ahead
// of lane B's /api/v1/* (index.ts puts these first).
export const tunnelRoutes: Route[] = [
	route("GET", "/events/stream", eventsStream),
	route("GET", "/peers/:peer/pane/stream", paneStream),
	route("GET", "/api/v1/daemons", listDaemons),
	route("GET", "/api/v1/machines", listMachines),
	route("PUT", "/api/v1/machines/home", setHome),
	// Another method on these paths is Go's plain 404 (the catch-all's answer).
	route("*", "/api/v1/daemons", notFound),
	route("*", "/api/v1/machines", notFound),
	route("*", "/api/v1/machines/home", notFound),
];

// tunnelRoots are the daemon paths a client request may reach; any other
// path is not the relay's, and not found (relayserver tunnelRoots).
const tunnelRoots = [
	"/ack", "/answer", "/ask", "/ask-many", "/asks", "/attachments",
	"/broadcast", "/circles", "/conversation", "/conversations", "/deliveries", "/events", "/health", "/hooks", "/inbox",
	"/jobs", "/kill-peer", "/machines", "/messages", "/notify", "/panes", "/peer", "/peers", "/push", "/query",
	"/questions", "/reviews", "/schedules", "/session", "/sessions",
	"/shares", "/spawn", "/traces", "/wire", "/work", "/ws",
];

function isTunnelPath(path: string): boolean {
	return tunnelRoots.some((root) => path === root || path.startsWith(root + "/"));
}

// tunnel is the fallback: a daemon dialing, or a client request tunnelled to
// one of its owner's daemons (relayserver relayWebSocket, cookieTunnel).
export async function tunnel(request: Request, env: Env, url: URL): Promise<Response> {
	if (url.pathname === "/ws/relay") {
		// A dial's key is a header key, or, when it sends none, the URL's
		// (relayserver daemonKey); never the cookie.
		const valid = await validated(env, sendsHeaderKey(request) ? headerKey(request) : legacyURLKey(url), request);
		if (valid instanceof Response) return valid;
		if (!valid || !url.searchParams.get("daemon_id")) {
			return new Response("invalid api_key or daemon_id", { status: 401 });
		}
		if (valid.device) {
			// A paired device is a client of its owner's machines, never one.
			return new Response(DEVICE_KEY_ERROR + "\n", { status: 403, headers: { "Content-Type": "text/plain; charset=utf-8", "X-Content-Type-Options": "nosniff" } });
		}
		return toTenant(env, request, valid);
	}
	if (!isTunnelPath(url.pathname)) return notFound();
	const valid = await validated(env, requestKey(request), request);
	if (valid instanceof Response) return valid;
	if (!valid) {
		// An app sent a key that does not work; a browser is sent to sign in.
		return sendsHeaderKey(request) ? goError(401, "Invalid API key") : redirectHome(request.method);
	}
	return toTenant(env, request, valid);
}

// validated is validate() with a registry outage answered 503, never as a
// refused key: a daemon or app must not drop a good key on a 401 (lane B).
async function validated(env: Env, key: string | null, request: Request): Promise<APIKey | null | Response> {
	try {
		return await validate(env, key, request);
	} catch (e) {
		console.error(`relay: key registry: ${e}`);
		return goError(503, "key registry unavailable");
	}
}

// eventsStream is GET /events/stream: the owner's event stream, by header
// key or cookie (relayserver eventsStream).
async function eventsStream(request: Request, env: Env): Promise<Response> {
	const valid = await validated(env, requestKey(request), request);
	if (valid instanceof Response) return valid;
	if (!valid) return goError(401, "Unauthorized");
	return toTenant(env, request, valid);
}

// paneStream is GET /peers/:peer/pane/stream: a peer's read-only pane view,
// for its owner's dashboard only (relayserver paneStream). The peer goes on
// as one escaped segment. Go answers a peer of "." or ".." (%2e) 404 Peer
// not found; here the runtime resolves dot segments before the Worker sees
// the URL, so such a request never matches this route: it is an ordinary
// tunnelled request for the path it resolves to, under the same cookie.
async function paneStream(request: Request, env: Env, url: URL): Promise<Response> {
	const valid = await validated(env, cookieKey(request), request);
	if (valid instanceof Response) return valid;
	if (!valid) return goError(401, "Unauthorized");
	let peer: string;
	try {
		peer = decodeURIComponent(url.pathname.split("/")[2]);
	} catch {
		return new Response("400 Bad Request", { status: 400 });
	}
	const target = new URL(url);
	target.pathname = `/peers/${goPathEscape(peer)}/pane/stream`;
	return toTenant(env, new Request(target, request), valid);
}

// toTenant hands a request to its key's Tenant (lane B's /d/ legacy tunnel
// calls it too): the tenant validate() chose, with the key by its hash and by
// when it stops working, in headers the Worker sets over any a caller sent (the Tenant drops them before a daemon
// toTenant hands a request to its key's Tenant: the tenant validate() chose,
// and the key by its hash and by when it stops working, in headers the
// Worker sets over any a caller sent (the Tenant drops them before a daemon
// sees the request).
export async function toTenant(env: Env, request: Request, valid: APIKey): Promise<Response> {
	const headers = new Headers(request.headers);
	headers.set(RELAY_KEY_HASH, valid.hash);
	headers.delete("X-Relay-Share"); // a client's never means anything (shares use the share RPCs)
	const ends = valid.ends;
	if (ends) headers.set(RELAY_KEY_ENDS, String(ends));
	else headers.delete(RELAY_KEY_ENDS);
	return env.TENANT.getByName(valid.tenant).fetch(new Request(request, { headers }));
}

// listDaemons is GET /api/v1/daemons: a header key only, as in Go.
async function listDaemons(request: Request, env: Env): Promise<Response> {
	const valid = await validated(env, headerKey(request), request);
	if (valid instanceof Response) return valid;
	if (!valid) return goError(401, "Invalid API key");
	return goJSON(200, await env.TENANT.getByName(valid.tenant).daemons());
}

// redirectHome is Go's http.Redirect to "/" with 302: a GET or HEAD gets
// its small HTML body and type, other methods neither.
function redirectHome(method: string): Response {
	if (method !== "GET" && method !== "HEAD") return new Response(null, { status: 302, headers: { Location: "/" } });
	return new Response(method === "GET" ? '<a href="/">Found</a>.\n\n' : null, { status: 302, headers: { Location: "/", "Content-Type": "text/html; charset=utf-8" } });
}

// listMachines is GET /api/v1/machines: the owner's online machines, home
// marked (relayserver listMachines).
async function listMachines(request: Request, env: Env): Promise<Response> {
	const valid = await validated(env, requestKey(request), request);
	if (valid instanceof Response) return valid;
	if (!valid) return goError(401, "Invalid API key");
	return goJSON(200, await env.TENANT.getByName(valid.tenant).machines());
}

// setHome is PUT /api/v1/machines/home {"id"} (relayserver setHomeMachine).
async function setHome(request: Request, env: Env): Promise<Response> {
	const valid = await validated(env, requestKey(request), request);
	if (valid instanceof Response) return valid;
	if (!valid) return goError(401, "Invalid API key");
	const id = await request
		.json<{ id?: unknown }>()
		.then((body) => (typeof body?.id === "string" ? body.id : ""))
		.catch(() => "");
	if (!id.trim()) return goError(400, "id is required");
	const answer = await env.TENANT.getByName(valid.tenant).setHome(id);
	return goJSON(answer.status, answer.body);
}

// goPathEscape is Go's url.PathEscape: a path segment, "/" escaped too.
function goPathEscape(segment: string): string {
	return encodeURIComponent(segment)
		.replace(/[!'()*]/g, (c) => "%" + c.charCodeAt(0).toString(16).toUpperCase())
		.replace(/%(24|26|2B|2C|3A|3B|3D|40)/g, (_, hex: string) => String.fromCharCode(parseInt(hex, 16)));
}

// notFound is Go's http.NotFound.
async function notFound(): Promise<Response> {
	return new Response("404 page not found\n", { status: 404, headers: { "Content-Type": "text/plain; charset=utf-8", "X-Content-Type-Options": "nosniff" } });
}

// Daemons before v0.23.6 send the key in the URL (relayserver daemonKey).
function legacyURLKey(url: URL): string | null {
	const key = url.searchParams.get("api_key");
	return key && validKeyShape(key) ? key : null;
}
