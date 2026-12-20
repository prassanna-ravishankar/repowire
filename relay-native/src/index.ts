// The native relay's Worker: the one front door. Each lane's module owns its
// routes; this file only composes them. A surface not built yet answers 501
// naming its lane, and conformance/*.expected is the ratchet.
import { Bell } from "./api/bell";
import { commit, dirty } from "./gen/build";
import { apiRoutes } from "./api/routes";
import { dashboardRoutes } from "./dashboard/routes";
import { RegistryUnavailable } from "./keys";
import { Limiter } from "./limiter";
import { Managed } from "./managed/object";
import { mcpRoutes } from "./mcp/routes";
import { oauthRoutes } from "./oauth/routes";
import { pushRoutes } from "./push/routes";
import type { Route } from "./route";
import type { Env } from "./env";
import { Tenant } from "./tenant";
import { tunnel, tunnelRoutes } from "./tunnel/routes";
import { RELAY, goError } from "./wire";
// One request-log line per request: the route by its template only, never a
// raw path or query (invocation logs are off in production because those
// carry keys and share ids). Stage 1 (deploy/cloudflare) logs the same shape.
import { holdsCapability, logRequest } from "./reqlog";

// Only handlers and Durable Object classes may be exported from here: workerd
// takes every export as an entrypoint.
export { Bell, Limiter, Managed, Tenant };

const ROUTES: Route[] = [
	// Which build answers (#1501): the commit it was built from, and the
	// deploy's version id. Public, as the source is.
	{
		method: "GET",
		pattern: new URLPattern({ pathname: "/health" }),
		handle: async (_request, env) => Response.json({ status: "ok", commit, ...(dirty && { dirty }), version: env.CF_VERSION_METADATA?.id ?? "unknown" }),
	},
	...tunnelRoutes, // first: lane A's /api/v1/daemons and /machines precede lane B's /api/v1/*
	...apiRoutes,
	...mcpRoutes,
	...oauthRoutes,
	...pushRoutes,
	...dashboardRoutes,
];

export default {
	async fetch(request: Request, env: Env): Promise<Response> {
		const startedAt = Date.now();
		const version = env.CF_VERSION_METADATA?.id ?? "";
		let response: Response;
		try {
			response = await serve(request, env);
		} catch (error) {
			// The error itself is not logged: it may quote the request.
			logRequest(request, 500, "exception", startedAt, version);
			throw error;
		}
		logRequest(request, response.status, "ok", startedAt, version);
		return response;
	},
} satisfies ExportedHandler<Env>;

async function serve(request: Request, env: Env): Promise<Response> {
	// Held (rollback): no route runs, so no request writes D1 while it is
	// copied back. A deploy does not drop hibernated daemon sockets, so the
	// Tenant checks the hold on its own wakes too (Tenant.held).
	if (env.RELAY_HOLD === "1") {
		return mark(new Response("relay held\n", { status: 503, headers: { "Retry-After": "30" } }));
	}
	const url = new URL(request.url);
	const match = ROUTES.find((r) => (r.method === "*" || r.method === request.method || (r.method === "GET" && request.method === "HEAD")) && r.pattern.test(url));
	try {
		return mark(await (match?.handle ?? tunnel)(request, env, url));
	} catch (e) {
		// A key-registry outage is 503 on every route, never 401 (a client
		// must not drop a good key) and never an unexplained 500.
		if (!(e instanceof RegistryUnavailable)) throw e;
		if (!holdsCapability(url)) console.error(`relay: ${e.message}`); // the event would carry the URL
		return mark(goError(503, "key registry unavailable"));
	}
}

function mark(response: Response): Response {
	if (response.webSocket) return response;
	const marked = new Response(response.body, response);
	marked.headers.set("X-Repowire-Relay", RELAY);
	return marked;
}
