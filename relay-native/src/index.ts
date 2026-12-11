// The native relay's Worker: the one front door. It authenticates, then hands
// a request to the Durable Object or D1 that owns it. Every Go relay surface
// is listed; one not built yet answers 501 naming the lane that builds it, so
// a gap is loud (conformance.expected is the ratchet).
import { requestKey, tenantOf, validKeyShape } from "./keys";
import { type Env, Tenant } from "./tenant";

export { Tenant };

type Route = [method: string, pattern: URLPattern, lane: string | null];

// lane null: the Worker routes it today.
const ROUTES: Route[] = [
	["GET", "/health", null],
	["*", "/ws/relay", null],
	// Lane B: keys, pairing, devices, shares, machines' REST views.
	["*", "/api/v1/*", "B (keys, pairing, shares)"],
	["*", "/s/*", "B (shares)"],
	["*", "/d/*", "B (legacy token tunnel)"],
	// Lane C: OAuth and MCP, after Prass's library-or-port decision.
	["*", "/.well-known/*", "C (oauth)"],
	["*", "/oauth/*", "C (oauth)"],
	["*", "/mcp", "C (mcp)"],
	// Lane D: push.
	["*", "/push/*", "D (push)"],
	// Lane F: dashboard sign-in and assets.
	["*", "/auth", "F (dashboard)"],
	["*", "/auth/check", "F (dashboard)"],
	["*", "/dashboard", "F (dashboard)"],
	["*", "/_next/*", "F (dashboard)"],
	["*", "/brand/*", "F (dashboard)"],
	["*", "/favicon.ico", "F (dashboard)"],
	["*", "/peers/:peer/pane/stream", "A (pane stream)"],
].map(([method, path, lane]) => [method as string, new URLPattern({ pathname: path as string }), lane as string | null]);

export default {
	async fetch(request: Request, env: Env): Promise<Response> {
		const url = new URL(request.url);
		const route = ROUTES.find(([method, pattern]) => (method === "*" || method === request.method) && pattern.test(url));
		if (route && route[2] !== null) {
			return Response.json({ error: "not_implemented", lane: route[2] }, { status: 501 });
		}
		if (url.pathname === "/health") {
			return Response.json({ status: "ok" });
		}
		// A daemon dialing, or a client's request tunnelled to its daemon.
		// A key in a header never falls back to the URL (relayserver daemonKey).
		const sendsHeaderKey = request.headers.has("Authorization") || request.headers.has("X-API-Key");
		const key = requestKey(request) ?? (url.pathname === "/ws/relay" && !sendsHeaderKey ? legacyURLKey(url) : null);
		if (!key) {
			return url.pathname === "/ws/relay" ? new Response("invalid api_key or daemon_id", { status: 401 }) : Response.json({ error: "Unauthorized" }, { status: 401 });
		}
		if (url.pathname === "/ws/relay" && !url.searchParams.get("daemon_id")) {
			return new Response("invalid api_key or daemon_id", { status: 401 });
		}
		return env.TENANT.getByName(await tenantOf(key)).fetch(request);
	},
} satisfies ExportedHandler<Env>;

// Daemons before v0.23.6 send the key in the URL (relayserver daemonKey).
function legacyURLKey(url: URL): string | null {
	const key = url.searchParams.get("api_key");
	return key && validKeyShape(key) ? key : null;
}
