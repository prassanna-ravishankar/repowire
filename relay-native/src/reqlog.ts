// One structured log line per request, written by each Cloudflare relay
// Worker instead of Workers Logs' invocation log (off in production). The
// invocation log records each request's URL, and some URLs carry a secret: a
// legacy /d/{key}/... path or a dial's ?api_key= (a relay key), a share
// link's /s/{id}. This line names the route by its template only: a path
// segment that varies (a key, a share or pairing id, a peer, a tunneled
// daemon path) never reaches it.
//
// It lives here, with the native relay, which outlives the container relay;
// deploy/cloudflare (stage 1) imports it from here, so both log one shape.

export type RouteClass = "health" | "ws" | "legacy_d" | "mcp" | "oauth" | "api" | "share" | "push" | "tunnel" | "page" | "static";

export interface Route {
	class: RouteClass;
	template: string;
}

// The Go relay's routes (daemon-go/relayserver), as templates. Order matters:
// the first match wins.
const ROUTES: [RegExp, RouteClass, string][] = [
	[/^\/health$/, "health", "/health"],
	[/^\/ws\/relay$/, "ws", "/ws/relay"],
	[/^\/d\//, "legacy_d", "/d/:redacted/..."],
	[/^\/mcp$/, "mcp", "/mcp"],
	[/^\/\.well-known\/(oauth-authorization-server|oauth-protected-resource|oauth-protected-resource\/mcp)$/, "oauth", "/.well-known/$1"],
	[/^\/\.well-known\//, "oauth", "/.well-known/:other"],
	[/^\/oauth\/(authorize|token|register|revoke|connections)$/, "oauth", "/oauth/$1"],
	[/^\/auth(\/check)?$/, "oauth", "/auth$1"],
	[/^\/api\/v1\/(daemons|devices|machines|machines\/home|pair|pair\/claim|pair\/collect|register|share|keys\/rotate|keys\/revoke-previous)$/, "api", "/api/v1/$1"],
	[/^\/api\/v1\/devices\/[^/]+$/, "api", "/api/v1/devices/:key_id"],
	[/^\/api\/v1\/share\/[^/]+$/, "api", "/api/v1/share/:share_id"],
	[/^\/api\/v1\/pair\/[^/]+\/approve$/, "api", "/api/v1/pair/:pair_id/approve"],
	[/^\/api\/v1\/pair\/[^/]+$/, "api", "/api/v1/pair/:pair_id"],
	[/^\/api\//, "api", "/api/:other"],
	[/^\/s\/[^/]+(\/stream|\/ask)?$/, "share", "/s/:share_id$1"],
	[/^\/push\/devices\/verify$/, "push", "/push/devices/verify"],
	[/^\/events\/stream$/, "tunnel", "/events/stream"],
	[/^\/peers\/[^/]+\/pane\/stream$/, "tunnel", "/peers/:peer/pane/stream"],
	[/^\/$/, "page", "/"],
	[/^\/dashboard$/, "static", "/dashboard"],
	[/^\/_next\//, "static", "/_next/:file"],
	[/^\/brand\//, "static", "/brand/:file"],
	[/^\/favicon\.ico$/, "static", "/favicon.ico"],
];

// classify names a path's route. Anything the relay does not route itself
// goes through the tunnel to the caller's daemon: its path is the daemon's,
// so none of it is kept.
export function classify(path: string): Route {
	for (const [pattern, cls, template] of ROUTES) {
		const m = pattern.exec(path);
		if (m) {
			return { class: cls, template: template.replace(/\$(\d)/g, (_, i: string) => m[Number(i)] ?? "") };
		}
	}
	return { class: "tunnel", template: "/:tunneled" };
}

export interface RequestLog {
	message: "request";
	class: RouteClass;
	route: string;
	method: string;
	status: number;
	outcome: "ok" | "exception";
	duration_ms: number;
	version: string;
	// A dial's daemon_id: the machine's name, not a secret. The rollout
	// drill tells the rig's dials from other clients' by it.
	daemon_id?: string;
}

export function requestLog(request: Request, status: number, outcome: "ok" | "exception", startedAt: number, version: string): RequestLog {
	const url = new URL(request.url);
	const route = classify(url.pathname);
	const line: RequestLog = {
		message: "request",
		class: route.class,
		route: route.template,
		method: request.method,
		status,
		outcome,
		duration_ms: Date.now() - startedAt,
		version,
	};
	if (route.class === "ws") {
		const id = url.searchParams.get("daemon_id");
		if (id) line.daemon_id = id.slice(0, 256);
	}
	return line;
}

// holdsCapability says whether a request's URL carries a secret: a share
// link's id (/s/{id}, /api/v1/share/{id}), a legacy /d/{key}/ path, or a
// relay key in the query (?api_key=, a legacy dial). Workers Logs attaches
// the request's URL to every console event of the invocation, invocation
// logs or not, so a console call while handling such a request stores the
// secret whatever the line says (2026-12-15, a share id found by --find).
export function holdsCapability(url: URL): boolean {
	if (url.pathname.startsWith("/managed/") || url.searchParams.has("api_key")) return true;
	const { class: cls } = classify(url.pathname);
	return cls === "share" || cls === "legacy_d" || /^\/api\/v1\/share\/[^/]+$/.test(url.pathname);
}

// logRequest writes the request's line, unless its URL holds a capability:
// then nothing, since the line would carry the URL with it.
export function logRequest(request: Request, status: number, outcome: "ok" | "exception", startedAt: number, version: string): void {
	if (holdsCapability(new URL(request.url))) return;
	const line = JSON.stringify(requestLog(request, status, outcome, startedAt, version));
	if (outcome === "ok") console.log(line);
	else console.error(line);
}
