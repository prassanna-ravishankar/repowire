// Remote MCP's sign-in (decision 1: Cloudflare's workers-oauth-provider). The
// library's authorization server owns discovery, registration, the token
// endpoint (exchange, refresh, revocation) and its store (OAUTH_KV); this
// relay owns the consent page and /mcp, which checks its bearer here. Part of
// the separately loaded MCP module (build-mcp.mjs), never Worker startup.
import { GrantType, OAuthAuthorizationServer } from "@cloudflare/workers-oauth-provider";
import type { Env } from "../env";
import { type McpAuth, type McpScope, SCOPE_NAMES, unauthorized } from "../mcp/auth";

// The Go relay's lifetimes (relayserver accessLifetime, grantLifetime): a
// grant lasts 30 days from consent, however often it is refreshed.
const ACCESS_SECONDS = 15 * 60;
const GRANT_SECONDS = 30 * 24 * 60 * 60;

// GrantProps travel with a grant, encrypted in OAUTH_KV: the tenant, the
// relay key that approved it (so a key's end can end its grants), when, and
// the grant's id, which names the sender ("relay-mcp-" + id, as Go's
// relaySender) once the code is exchanged.
export interface GrantProps {
	tenant: string;
	keyId: string;
	at: number;
	grantId?: string;
}

// grantUser is the library's userId for a tenant. The library writes it into
// every token in clear ("userId:grantId:secret"), and a tenant id is the
// hash of the account's first key, so a client holds a digest of it
// instead: opaque, and recomputable from the tenant to list or revoke its
// grants.
export async function grantUser(tenant: string): Promise<string> {
	const digest = new Uint8Array(await crypto.subtle.digest("SHA-256", new TextEncoder().encode("oauth-grant-user:" + tenant)));
	return "u" + [...digest.slice(0, 16)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

const servers = new Map<string, OAuthAuthorizationServer<Env>>();

// authorizationServer is the one for this relay's issuer (the library fixes
// it at construction; OAUTH_ISSUER is per deploy).
export function authorizationServer(issuer: string): OAuthAuthorizationServer<Env> {
	let server = servers.get(issuer);
	if (!server) {
		server = new OAuthAuthorizationServer<Env>({
			issuer,
			resources: [mcpResource(issuer)],
			defaultResource: mcpResource(issuer),
			authorizeEndpoint: "/oauth/authorize",
			tokenEndpoint: "/oauth/token",
			clientRegistrationEndpoint: "/oauth/register",
			scopesSupported: Object.values(SCOPE_NAMES),
			accessTokenTTL: ACCESS_SECONDS,
			refreshTokenTTL: GRANT_SECONDS,
			clientRegistrationCallback: ({ clientMetadata }) => registrationRefusal(clientMetadata),
			// The code's exchange is the first time a grant's id is known.
			tokenExchangeCallback: ({ grantType, grantId, props }) => (grantType === GrantType.AUTHORIZATION_CODE ? { newProps: { ...(props as GrantProps), grantId } } : undefined),
		});
		servers.set(issuer, server);
	}
	return server;
}

export function mcpResource(issuer: string): string {
	return issuer + "/mcp";
}

// registrationRefusal is relayserver oauthRegister's checks beyond the
// library's own (which already takes only https or loopback http callbacks):
// public clients, 1 to 8 callbacks of at most 2048 bytes and 4096 in all, a
// name of at most 120 bytes.
function registrationRefusal(meta: Record<string, unknown>): { code: string; description: string } | undefined {
	const redirects = meta.redirect_uris;
	const name = meta.client_name;
	const method = meta.token_endpoint_auth_method;
	if (!Array.isArray(redirects) || redirects.length === 0 || redirects.length > 8 || (name !== undefined && (typeof name !== "string" || utf8Length(name) > 120)) || (method !== undefined && method !== "none")) {
		return { code: "invalid_client_metadata", description: "Public clients with redirect_uris are required" };
	}
	let total = 0;
	for (const raw of redirects) {
		if (typeof raw !== "string" || utf8Length(raw) > 2048 || (total += utf8Length(raw)) > 4096) {
			return { code: "invalid_redirect_uri", description: "Use HTTPS or a loopback HTTP callback without fragments or credentials" };
		}
	}
	return undefined;
}

function utf8Length(s: string): number {
	return new TextEncoder().encode(s).byteLength;
}

// bearerAuth is /mcp's OAuth: the access token, valid for this relay's /mcp,
// as the tenant, scopes and sender its grant carries; anything else is Go's
// 401.
export async function bearerAuth(env: Env, request: Request): Promise<McpAuth | Response> {
	const issuer = env.OAUTH_ISSUER;
	const header = request.headers.get("Authorization") ?? "";
	if (!issuer || !header.startsWith("Bearer ")) return unauthorized(issuer);
	const token = await authorizationServer(issuer).validateToken<GrantProps>(mcpResource(issuer), header.slice(7), env);
	if (!token?.props.grantId) return unauthorized(issuer);
	const scopes = (Object.keys(SCOPE_NAMES) as McpScope[]).filter((s) => token.scope.includes(SCOPE_NAMES[s]));
	if (!scopes.includes("read")) return unauthorized(issuer);
	return { tenant: token.props.tenant, scopes, sender: "relay-mcp-" + token.props.grantId };
}
