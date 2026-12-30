// Lane C: remote MCP's OAuth (decision 1: Cloudflare's workers-oauth-provider).
// The protected-resource metadata is the Go relay's JSON; discovery,
// registration and the token endpoint are the library's (src/oauth/server.ts,
// loaded with the MCP module); the consent page (consent.ts) is the relay's.
import { waitUntil } from "cloudflare:workers";
import { KEY_ROTATED } from "../api/keys";
import { readCapped } from "../body";
import type { Env } from "../env";
import { cookieKey, validate } from "../keys";
import { type Limit, allow } from "../limiter";
import { loadMcpModule } from "../mcp-server";
import { SCOPE_NAMES } from "../mcp/auth";
import { type Handler, type Route, notBuilt, route } from "../route";
import { goJSON } from "../wire";
import { oauthError, withOAuthHeaders } from "./http";

// Client registrations: 10 per client network, one more every 5 s, where Go's
// newOAuthRegistrationLimit allows 5, then one a minute (relay.md); 20 at once
// over all clients, 5 a second after, as Go. Hosted connectors call out from a
// shared egress pool (claude.ai's documented connector ranges are shared by
// every customer: platform.claude.com/docs/en/api/ip-addresses), so one
// address can carry many users. The burst stays under the relay-wide one, so
// one address still cannot spend every slot; that bucket is the storage bound.
const REGISTRATIONS: Limit = { name: "oauth-clients", client: { everyMs: 5_000, burst: 10 }, global: { everyMs: 200, burst: 20 } };
const REGISTRATION_LIMIT = 16 << 10; // oauthRegister's MaxBytesReader
const FORM_LIMIT = 16 << 10; // parseOAuthForm's MaxBytesReader

// resource is relayserver oauthResource (RFC 9728).
const resource: Handler = async (_request, env) => {
	const issuer = env.OAUTH_ISSUER;
	if (!issuer) return notConfigured();
	// Keys in Go's map order (sorted).
	return goJSON(200, { authorization_servers: [issuer], resource: issuer + "/mcp", scopes_supported: Object.values(SCOPE_NAMES) });
};

// protocol hands an endpoint the library serves to its authorization server:
// discovery, registration (after Go's limit and body cap), the token
// endpoint, and Go's /oauth/revoke, which the relay answers itself
// (revokedByToken; also RFC 7009's form at the token endpoint).
const protocol: Handler = async (request, env, url) => {
	const issuer = env.OAUTH_ISSUER;
	if (!issuer) return notConfigured();
	if (url.pathname === "/oauth/register") {
		if (!(await allow(env, request, REGISTRATIONS))) {
			const refused = oauthError(429, "temporarily_unavailable", "Too many client registrations");
			refused.headers.set("Retry-After", "5");
			return refused;
		}
		const body = await readCapped(request, REGISTRATION_LIMIT);
		if (body === null) return oauthError(400, "invalid_client_metadata", "Public clients with redirect_uris are required");
		request = new Request(request, { body: publicClient(body) });
	}
	// A refresh is checked against the tokens already exchanged (Go's replay
	// rule; src/oauth/server.ts refreshReplayed) before the library sees it.
	// A revocation by any live token of a grant ends the whole grant, as Go's
	// does (revokedByToken); the library alone would end one access token.
	let refresh = "";
	let revoke: { token: string; client: string } | null = null;
	if (url.pathname === "/oauth/token" || url.pathname === "/oauth/revoke") {
		const body = await readCapped(request, FORM_LIMIT);
		if (body === null) return oauthError(400, "invalid_request", "Invalid form");
		request = new Request(new URL("/oauth/token", url), { method: "POST", headers: request.headers, body });
		const form = new URLSearchParams(body);
		if (form.get("grant_type") === "refresh_token") refresh = form.get("refresh_token") ?? "";
		if (url.pathname === "/oauth/revoke" || (!form.has("grant_type") && form.has("token"))) revoke = { token: form.get("token") ?? "", client: form.get("client_id") ?? "" };
	}
	const module = await loadMcpModule();
	if (!module) return oauthError(503, "temporarily_unavailable", "OAuth unavailable, try again");
	try {
		if (refresh && (await module.refreshReplayed(env, issuer, refresh))) return replayed();
		// Go's oauthRevoke: 200 whatever the token (unknown, invalid, another
		// client's, already revoked, none at all), as RFC 7009 has it.
		if (revoke) {
			if (revoke.token) await module.revokedByToken(env, issuer, revoke.token, revoke.client);
			return withOAuthHeaders(new Response(null, { status: 200 }));
		}
		const response = await module.authorizationServer(issuer).fetch(request, env, context());
		if (url.pathname === "/.well-known/oauth-authorization-server" && response.ok) return withOAuthHeaders(await publicOnly(response));
		// Two exchanges of one token raced: the second is the replay.
		if (refresh && response.status === 200 && !(await module.refreshUsed(env, refresh))) {
			await module.refreshReplayed(env, issuer, refresh);
			return replayed();
		}
		return withOAuthHeaders(response);
	} catch (err) {
		console.error("oauth: storage unavailable:", err);
		return oauthError(503, "temporarily_unavailable", "OAuth storage unavailable");
	}
};

// publicOnly advertises what the relay registers: public clients only
// (token_endpoint_auth_methods "none", as Go's metadata has it), where the
// library lists its confidential methods too.
async function publicOnly(response: Response): Promise<Response> {
	const meta = (await response.json()) as Record<string, unknown>;
	meta.token_endpoint_auth_methods_supported = ["none"];
	// Go's revocation endpoint (the relay serves it, never the library).
	meta.revocation_endpoint = String(meta.issuer) + "/oauth/revoke";
	meta.revocation_endpoint_auth_methods_supported = ["none"];
	const headers = new Headers(response.headers);
	headers.delete("Content-Length");
	return Response.json(meta, { status: response.status, headers });
}

// replayed is the Go relay's answer to a reused refresh token.
function replayed(): Response {
	return oauthError(400, "invalid_grant", "Refresh token was already used; reconnect");
}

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

// page serves the consent or Connected apps page from the lazy module,
// lending it the main module's key checks (src/oauth/consent.ts KeyChecks).
const KEYS = { validate, cookieKey, keyRotated: KEY_ROTATED };
function page(name: "consentGet" | "consentPost" | "connectionsGet" | "connectionsPost"): Handler {
	return async (request, env, url) => {
		const module = await loadMcpModule();
		if (!module) return oauthError(503, "temporarily_unavailable", "OAuth unavailable, try again");
		return module[name](request, env, url, KEYS);
	};
}

export const oauthRoutes: Route[] = [
	route("GET", "/.well-known/oauth-protected-resource", resource),
	route("GET", "/.well-known/oauth-protected-resource/mcp", resource),
	route("GET", "/.well-known/oauth-authorization-server", protocol),
	route("POST", "/oauth/register", protocol),
	route("POST", "/oauth/token", protocol),
	route("POST", "/oauth/revoke", protocol),
	route("GET", "/oauth/authorize", page("consentGet")),
	route("POST", "/oauth/authorize", page("consentPost")),
	route("GET", "/oauth/connections", page("connectionsGet")),
	route("POST", "/oauth/connections", page("connectionsPost")),
	route("GET", "/.well-known/openai-apps-challenge", async (_, env) => {
		const token = env.OPENAI_APPS_CHALLENGE;
		const valid = token && !/\s/.test(token);
		return new Response(valid ? token : null, {
			status: valid ? 200 : 404,
			headers: { "Content-Type": "text/plain; charset=utf-8", "Cache-Control": "no-store" },
		});
	}),
	route("*", "/.well-known/*", notBuilt("C (oauth)")),
	route("*", "/oauth/*", notBuilt("C (oauth)")),
];
