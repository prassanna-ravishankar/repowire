// What an MCP request is allowed to do. Lane C's OAuth layer produces one per
// request; MCP never reads a key or a token itself.
import type { Env } from "../env";
import { validate } from "../keys";
import { goError, goJSON } from "../wire";

export type McpScope = "read" | "write";

export interface McpAuth {
	tenant: string;
	scopes: McpScope[];
	// sender is the peer name this connection's messages go out under, and so
	// the scope of its threads: inbox, wait and reply see only threads it
	// started. Contract: for a grant the Go relay issued it is exactly Go's
	// relaySender, "relay-mcp-" + grant.ID, so an app's open threads survive
	// cutover (lane E migrates OAuth grants with their ids). A new grant gets
	// a new sender, as in Go: reauthorizing starts a new set of threads.
	sender: string;
}

// The relay's OAuth scope names (relayserver oauthRead, oauthWrite).
export const SCOPE_NAMES: Record<McpScope, string> = { read: "agents:read", write: "agents:write" };

// testAuth is the stand-in for lane C's OAuth layer, for wrangler dev and CI
// only: a relay key as the bearer, read and write granted. It fails closed. It
// is on only with MCP_TEST_AUTH=1 AND an OAUTH_ISSUER that is an http
// loopback origin; MCP_TEST_AUTH=1 with any other issuer, unset included (a
// fresh production deploy has none), refuses every MCP request loudly.
// Returns the auth, a refusal, or undefined when test auth is off.
export async function testAuth(env: Env, request: Request): Promise<McpAuth | Response | undefined> {
	if (env.MCP_TEST_AUTH !== "1") return undefined;
	if (!loopbackIssuer(env.OAUTH_ISSUER)) {
		console.error("mcp: MCP_TEST_AUTH=1 on a relay whose OAUTH_ISSUER is not an http loopback origin; refusing every MCP request");
		return goError(500, "MCP test auth enabled on a non-local relay");
	}
	const auth = request.headers.get("Authorization");
	const key = await validate(env, auth?.startsWith("Bearer ") ? auth.slice(7) : null);
	if (!key) return unauthorized(env.OAUTH_ISSUER);
	// Follow-up (lane B): once validate() tells a device key from an owner
	// key, refuse device keys here; a device key must not get read and write
	// as the owner.
	return { tenant: key.tenant, scopes: ["read", "write"], sender: "test-" + key.hash.slice(0, 16) };
}

// unauthorized is the Go relay's /mcp 401 (oauthError invalid_token), naming
// where a client finds how to authorize.
export function unauthorized(issuer: string | undefined): Response {
	const response = goJSON(401, { error: "invalid_token", error_description: "Connect or refresh your Repowire authorization" });
	response.headers.set("WWW-Authenticate", `Bearer resource_metadata="${issuer ?? ""}/.well-known/oauth-protected-resource/mcp", scope="agents:read agents:write"`);
	return response;
}

// loopbackIssuer: http, on localhost, 127.0.0.1 or [::1], and nothing else.
export function loopbackIssuer(issuer: string | undefined): boolean {
	if (!issuer) return false;
	let url: URL;
	try {
		url = new URL(issuer);
	} catch {
		return false;
	}
	return url.protocol === "http:" && ["localhost", "127.0.0.1", "[::1]"].includes(url.hostname) && url.pathname === "/" && !url.search && !url.hash && !url.username;
}
