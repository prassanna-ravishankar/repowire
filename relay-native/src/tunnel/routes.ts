// Lane A: daemon dials, the tunnel and streams (Tenant DO in ../tenant.ts).
import { requestKey, tenantOf, validKeyShape } from "../keys";
import { type Route, notBuilt, route } from "../route";
import type { Env } from "../tenant";

// Lane A's REST views read the Tenant's live state, so they live here, ahead
// of lane B's /api/v1/* (index.ts puts these first).
export const tunnelRoutes: Route[] = [
	route("GET", "/peers/:peer/pane/stream", notBuilt("A (pane stream)")),
	route("GET", "/api/v1/daemons", notBuilt("A (daemons)")),
	route("*", "/api/v1/machines", notBuilt("A (machines)")),
	route("*", "/api/v1/machines/home", notBuilt("A (machines)")),
];

// tunnel is the fallback: a daemon dialing, or any other path tunnelled to
// the caller's daemon.
export async function tunnel(request: Request, env: Env, url: URL): Promise<Response> {
	const dialing = url.pathname === "/ws/relay";
	// A key in a header never falls back to the URL (relayserver daemonKey).
	const sendsHeaderKey = request.headers.has("Authorization") || request.headers.has("X-API-Key");
	const key = requestKey(request) ?? (dialing && !sendsHeaderKey ? legacyURLKey(url) : null);
	if (dialing && (!key || !url.searchParams.get("daemon_id"))) {
		return new Response("invalid api_key or daemon_id", { status: 401 });
	}
	if (!key) {
		return Response.json({ error: "Unauthorized" }, { status: 401 });
	}
	return env.TENANT.getByName(await tenantOf(key)).fetch(request);
}

// Daemons before v0.23.6 send the key in the URL (relayserver daemonKey).
function legacyURLKey(url: URL): string | null {
	const key = url.searchParams.get("api_key");
	return key && validKeyShape(key) ? key : null;
}
