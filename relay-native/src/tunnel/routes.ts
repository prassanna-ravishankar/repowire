// Lane A: daemon dials, the tunnel and streams (Tenant DO in ../tenant.ts).
import type { Env } from "../env";
import { type APIKey, headerKey, requestKey, sendsHeaderKey, validKeyShape, validate } from "../keys";
import { type Route, notBuilt, route } from "../route";
import { RELAY_KEY_ENDS, RELAY_KEY_HASH } from "./conn";
import { goError, goJSON } from "../wire";

// Lane A's REST views read the Tenant's live state, so they live here, ahead
// of lane B's /api/v1/* (index.ts puts these first).
export const tunnelRoutes: Route[] = [
	route("GET", "/peers/:peer/pane/stream", notBuilt("A (pane stream)")),
	route("GET", "/api/v1/daemons", listDaemons),
	route("*", "/api/v1/machines", notBuilt("A (machines)")),
	route("*", "/api/v1/machines/home", notBuilt("A (machines)")),
];

// tunnel is the fallback: a daemon dialing, or a client request tunnelled to
// its owner's daemon (relayserver relayWebSocket, cookieTunnel).
export async function tunnel(request: Request, env: Env, url: URL): Promise<Response> {
	if (url.pathname === "/ws/relay") {
		// A dial's key is a header key, or, when it sends none, the URL's
		// (relayserver daemonKey); never the cookie.
		const valid = await validate(env, sendsHeaderKey(request) ? headerKey(request) : legacyURLKey(url));
		if (!valid || !url.searchParams.get("daemon_id")) {
			return new Response("invalid api_key or daemon_id", { status: 401 });
		}
		// Lane B: a device key is refused here with 403.
		return toTenant(env, request, valid);
	}
	const valid = await validate(env, requestKey(request));
	if (!valid) {
		// An app sent a key that does not work; a browser is sent to sign in.
		return sendsHeaderKey(request) ? goError(401, "Invalid API key") : redirectHome(request.method);
	}
	return toTenant(env, request, valid);
}

// toTenant hands a request to its key's Tenant: the tenant validate() chose,
// and the key by its hash and by when it stops working, in headers the
// Worker sets over any a caller sent (the Tenant drops them before a daemon
// sees the request).
async function toTenant(env: Env, request: Request, valid: APIKey): Promise<Response> {
	const headers = new Headers(request.headers);
	headers.set(RELAY_KEY_HASH, valid.hash);
	const ends = (valid as APIKey & { ends?: number | null }).ends; // lane B fills it
	if (ends) headers.set(RELAY_KEY_ENDS, String(ends));
	else headers.delete(RELAY_KEY_ENDS);
	return env.TENANT.getByName(valid.tenant).fetch(new Request(request, { headers }));
}

// listDaemons is GET /api/v1/daemons: a header key only, as in Go.
async function listDaemons(request: Request, env: Env): Promise<Response> {
	const valid = await validate(env, headerKey(request));
	if (!valid) return goError(401, "Invalid API key");
	return goJSON(200, await env.TENANT.getByName(valid.tenant).daemons());
}

// redirectHome is Go's http.Redirect to "/" with 302: a GET or HEAD gets
// its small HTML body and type, other methods neither.
function redirectHome(method: string): Response {
	if (method !== "GET" && method !== "HEAD") return new Response(null, { status: 302, headers: { Location: "/" } });
	return new Response(method === "GET" ? '<a href="/">Found</a>.\n\n' : null, { status: 302, headers: { Location: "/", "Content-Type": "text/html; charset=utf-8" } });
}

// Daemons before v0.23.6 send the key in the URL (relayserver daemonKey).
function legacyURLKey(url: URL): string | null {
	const key = url.searchParams.get("api_key");
	return key && validKeyShape(key) ? key : null;
}
