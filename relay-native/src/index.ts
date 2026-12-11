// The native relay's Worker: the one front door. Each lane's module owns its
// routes; this file only composes them. A surface not built yet answers 501
// naming its lane, and conformance/*.expected is the ratchet.
import { apiRoutes } from "./api/routes";
import { dashboardRoutes } from "./dashboard/routes";
import { oauthRoutes } from "./oauth/routes";
import { pushRoutes } from "./push/routes";
import type { Route } from "./route";
import type { Env } from "./env";
import { Tenant } from "./tenant";
import { tunnel, tunnelRoutes } from "./tunnel/routes";

export { Tenant };

const ROUTES: Route[] = [
	{ method: "GET", pattern: new URLPattern({ pathname: "/health" }), handle: async () => Response.json({ status: "ok" }) },
	...tunnelRoutes, // first: lane A's /api/v1/daemons and /machines precede lane B's /api/v1/*
	...apiRoutes,
	...oauthRoutes,
	...pushRoutes,
	...dashboardRoutes,
];

export default {
	async fetch(request: Request, env: Env): Promise<Response> {
		const url = new URL(request.url);
		const match = ROUTES.find((r) => (r.method === "*" || r.method === request.method) && r.pattern.test(url));
		return (match?.handle ?? tunnel)(request, env, url);
	},
} satisfies ExportedHandler<Env>;
