// Connected apps (relayserver oauthConnections, oauthDisconnect): the signed-in
// account's live OAuth grants, each with a Disconnect button. The page is
// Go's template, byte for byte.
// In the lazy module, as the consent page is (src/oauth/consent.ts).
import type { Env } from "../env";
import { browserNonce, cookie, esc, type KeyChecks, NONCE_COOKIE, nonceCookie, oauthForm, storeFailure } from "./consent";
import { oauthError, withOAuthHeaders } from "./http";
import { authorizationServer, disconnect, liveGrants } from "./server";

interface Row {
	id: string;
	name: string;
	scope: string;
	expires: string;
}

// appName is a grant's label. A grant can outlive its client's registration (one
// that expired, or was removed from OAUTH_KV), which Go's page would show with
// a blank name; this names it, with enough of the client id to tell two apart.
// A registration without a name reads as the consent page shows it.
export function appName(client: { clientName?: string } | null, clientId: string): string {
	if (!client) return `Unknown app (client ${clientId.slice(0, 8)})`;
	return client.clientName || "MCP client";
}

// connectionsPage is Go's connectionsTemplate.
export function connectionsPage(loggedIn: boolean, rows: Row[], csrf: string): string {
	let body: string;
	if (!loggedIn) body = '<p><a href="/">Sign in to the relay</a>, then return here to manage connections.</p>';
	else if (rows.length === 0) body = "<p>No connected apps.</p>";
	else {
		body = rows
			.map((g) => `<form method="post" action="/oauth/connections"><p>${esc(g.name)} — ${esc(g.scope)} — expires ${esc(g.expires)}</p><input type="hidden" name="grant" value="${esc(g.id)}"><input type="hidden" name="csrf" value="${esc(csrf)}"><button>Disconnect</button></form>`)
			.join("");
	}
	return `<!doctype html><html><head><meta name="viewport" content="width=device-width"><title>Connected apps · Repowire</title></head><body><h1>Connected apps</h1>${body}</body></html>`;
}

export async function connectionsGet(request: Request, env: Env, _url: URL, keys: KeyChecks): Promise<Response> {
	const issuer = env.OAUTH_ISSUER;
	if (!issuer) return oauthError(404, "not_found", "OAuth is not configured on this relay (OAUTH_ISSUER)");
	const key = await keys.validate(env, keys.cookieKey(request));
	const nonce = browserNonce(request);
	let rows: Row[] = [];
	if (key) {
		try {
			const oauth = authorizationServer(issuer).getOAuthApi(env);
			const { grants } = await liveGrants(env, issuer, key.tenant);
			rows = await Promise.all(
				grants.map(async (g) => ({ id: g.id, name: appName(await oauth.lookupClient(g.clientId), g.clientId), scope: g.scope.join(" "), expires: g.expiresAt ? rfc3339(g.expiresAt * 1000) : "" })),
			);
		} catch (err) {
			return storeFailure(err);
		}
	}
	const response = withOAuthHeaders(new Response(connectionsPage(key !== null, rows, nonce), { headers: { "Content-Type": "text/html; charset=utf-8" } }));
	response.headers.append("Set-Cookie", nonceCookie(nonce, issuer));
	return response;
}

// connectionsPost disconnects one grant: the dashboard cookie's account, from
// this relay's own page (origin and the browser's nonce as its csrf field).
export async function connectionsPost(request: Request, env: Env, url: URL, keys: KeyChecks): Promise<Response> {
	const form = await oauthForm(request, url);
	if (!form) return oauthError(400, "invalid_request", "Invalid form");
	const issuer = env.OAUTH_ISSUER;
	const key = await keys.validate(env, keys.cookieKey(request));
	const origin = request.headers.get("Origin");
	const nonce = cookie(request, NONCE_COOKIE);
	const csrf = form.get("csrf") ?? "";
	if (!issuer || !key || (origin && origin !== issuer) || !nonce || !(await sameSecret(nonce, csrf))) {
		return oauthError(403, "access_denied", "Invalid browser session");
	}
	try {
		await disconnect(env, issuer, key.tenant, form.get("grant") ?? "");
	} catch (err) {
		return storeFailure(err);
	}
	return withOAuthHeaders(new Response(null, { status: 303, headers: { Location: "/oauth/connections" } }));
}

// sameSecret compares in constant time (Go's browserProof compares hashes
// with subtle.ConstantTimeCompare).
async function sameSecret(a: string, b: string): Promise<boolean> {
	const digest = async (s: string) => new Uint8Array(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(s)));
	return crypto.subtle.timingSafeEqual(await digest(a), await digest(b));
}

// rfc3339 is Go's time.RFC3339 in UTC, to the second.
function rfc3339(ms: number): string {
	return new Date(ms).toISOString().replace(/\.\d{3}Z$/, "Z");
}
