// Lane C: remote MCP's OAuth (decision 1: Cloudflare's workers-oauth-provider).
// The protected-resource metadata is the Go relay's JSON; discovery,
// registration and the token endpoint are the library's (src/oauth/server.ts,
// loaded with the MCP module); the consent page (consent.ts) is the relay's.
import { waitUntil } from "cloudflare:workers";
import { readCapped } from "../body";
import type { Env } from "../env";
import { type Limit, allow } from "../limiter";
import { loadMcpModule } from "../mcp-server";
import { SCOPE_NAMES } from "../mcp/auth";
import { type Handler, type Route, notBuilt, route } from "../route";
import { goJSON } from "../wire";
import { consentPost } from "./consent";
import { oauthError, withOAuthHeaders } from "./http";

// Client registrations (newOAuthRegistrationLimit): 5 per client, one more a
// minute; 20 at once over all clients, 5 a second after.
const REGISTRATIONS: Limit = { name: "oauth-clients", client: { everyMs: 60_000, burst: 5 }, global: { everyMs: 200, burst: 20 } };
const REGISTRATION_LIMIT = 16 << 10; // oauthRegister's MaxBytesReader

// resource is relayserver oauthResource (RFC 9728).
const resource: Handler = async (_request, env) => {
	const issuer = env.OAUTH_ISSUER;
	if (!issuer) return notConfigured();
	// Keys in Go's map order (sorted).
	return goJSON(200, { authorization_servers: [issuer], resource: issuer + "/mcp", scopes_supported: Object.values(SCOPE_NAMES) });
};

// protocol hands an endpoint the library serves to its authorization server:
// discovery, registration (after Go's limit and body cap), the token
// endpoint, and Go's /oauth/revoke, which the library serves at the token
// endpoint (RFC 7009).
const protocol: Handler = async (request, env, url) => {
	const issuer = env.OAUTH_ISSUER;
	if (!issuer) return notConfigured();
	if (url.pathname === "/oauth/register") {
		if (!(await allow(env, request, REGISTRATIONS))) {
			const refused = oauthError(429, "temporarily_unavailable", "Too many client registrations");
			refused.headers.set("Retry-After", "60");
			return refused;
		}
		const body = await readCapped(request, REGISTRATION_LIMIT);
		if (body === null) return oauthError(400, "invalid_client_metadata", "Public clients with redirect_uris are required");
		request = new Request(request, { body: publicClient(body) });
	}
	if (url.pathname === "/oauth/revoke") request = new Request(new URL("/oauth/token", url), request);
	const module = await loadMcpModule();
	if (!module) return oauthError(503, "temporarily_unavailable", "OAuth unavailable, try again");
	return withOAuthHeaders(await module.authorizationServer(issuer).fetch(request, env, context()));
};

// publicClient makes a registration that names no token_endpoint_auth_method
// a public one ("none"), as the Go relay registers every client; RFC 7591's
// default would be a confidential client that no MCP client can use here.
function publicClient(body: string): string {
	let meta: unknown;
	try {
		meta = JSON.parse(body);
	} catch {
		return body; // the library answers its own parse error
	}
	if (!meta || typeof meta !== "object" || Array.isArray(meta) || "token_endpoint_auth_method" in meta) return body;
	return JSON.stringify({ ...meta, token_endpoint_auth_method: "none" });
}

// A relay with no issuer has no OAuth (the Go relay registers none of these
// routes without one).
function notConfigured(): Response {
	return oauthError(404, "not_found", "OAuth is not configured on this relay (OAUTH_ISSUER)");
}

// context is the ExecutionContext the library takes: its background writes
// go to the request's waitUntil.
function context(): ExecutionContext {
	return { waitUntil, passThroughOnException() {}, props: {} } as unknown as ExecutionContext;
}

export const oauthRoutes: Route[] = [
	route("GET", "/.well-known/oauth-protected-resource", resource),
	route("GET", "/.well-known/oauth-protected-resource/mcp", resource),
	route("GET", "/.well-known/oauth-authorization-server", protocol),
	route("POST", "/oauth/register", protocol),
	route("POST", "/oauth/token", protocol),
	route("POST", "/oauth/revoke", protocol),
	route("POST", "/oauth/authorize", consentPost),
	route("*", "/.well-known/*", notBuilt("C (oauth)")),
	route("*", "/oauth/*", notBuilt("C (oauth)")),
];
