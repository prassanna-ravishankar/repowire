// The consent page, as the Go relay's consentTemplate renders it (byte for
// byte: consent-golden.json is Go's own rendering, kept current by
// relayserver's TestConsentPageGolden). Every field is the client's or the
// request's, so every field is escaped as html/template escapes it.
//
// The consent and Connected apps pages are in the lazy module (src/mcp/
// server.ts), outside Worker startup. The main module hands them its key
// checks (KeyChecks): the key registry stays in one copy, so its
// RegistryUnavailable is the one index.ts answers 503 for.
import { authorizationErrorRedirect } from "@cloudflare/workers-oauth-provider";
import { parseGoForm, readCapped } from "../body";
import type { Env } from "../env";
import type { cookieKey, validate } from "../keys";
import { SCOPE_NAMES } from "../mcp/auth";
import { oauthError, withOAuthHeaders } from "./http";
import { authorizationServer, consentUsed, consentWasUsed, grantUser, seal, sha256, unseal } from "./server";

// KeyChecks is what the main module lends the pages: its key validation, the
// dashboard cookie's key, and lane B's wording for a rotated key.
export interface KeyChecks {
	validate: typeof validate;
	cookieKey: typeof cookieKey;
	keyRotated: string;
}

export interface ConsentView {
	name: string; // the client's registered name (client-provided, so shown as such)
	redirect: string; // its callback
	request: string; // the sealed pending request the form posts back
	loggedIn: boolean; // a dashboard cookie is set, so no relay secret is asked
	write: boolean; // the scope asks to send, not only read
	error?: string; // why the last attempt was refused
}

export function consentPage(v: ConsentView): string {
	return (
		"<!doctype html><html><head><meta name=\"viewport\" content=\"width=device-width\"><title>Connect Repowire</title><style>body{font:17px system-ui;max-width:520px;margin:8vh auto;padding:24px;color:#19283a;background:#f6f8fb}input,button{font:inherit;padding:12px;margin:8px 0}input{box-sizing:border-box;width:100%}button{cursor:pointer}small{color:#536275}</style></head><body><h1>Connect to Repowire</h1><p><strong>" +
		esc(v.name) +
		"</strong> requests access to your relay-connected machines.</p><p>Read agents and replies" +
		(v.write ? "; send messages and work requests" : "") +
		".</p><p><small>Client-provided name. Callback: " +
		esc(v.redirect) +
		"</small></p><form method=\"post\" action=\"/oauth/authorize\"><input type=\"hidden\" name=\"request\" value=\"" +
		esc(v.request) +
		"\">" +
		(v.error ? "<p role=\"alert\">" + esc(v.error) + "</p>" : "") +
		(v.loggedIn ? "<p>You are signed in to the relay.</p>" : "<label>Relay secret<input type=\"password\" name=\"relay_secret\" autocomplete=\"current-password\" placeholder=\"rw_…\" required></label>") +
		"<p>Access lasts up to 30 days. You can revoke it from Connected apps. Allowing access also signs this browser into your relay dashboard for 30 days.</p><button name=\"decision\" value=\"allow\">Allow access</button> <button name=\"decision\" value=\"deny\" formnovalidate>Cancel</button></form></body></html>"
	);
}

// esc is html/template's escaper for text and quoted attributes alike
// (htmlReplacementTable): these six characters as entities, NUL as U+FFFD.
const ENTITIES: Record<string, string> = { "\0": "\uFFFD", '"': "&#34;", "&": "&amp;", "'": "&#39;", "+": "&#43;", "<": "&lt;", ">": "&gt;" };

export function esc(s: string): string {
	return s.replace(/[\0"&'+<>]/g, (c) => ENTITIES[c]);
}

// consentGet is relayserver oauthAuthorize: Go's checks on the request, a
// browser nonce, the client and its callback (the library's), then the page
// with the request sealed into its form.
export async function consentGet(request: Request, env: Env, url: URL, keys: KeyChecks): Promise<Response> {
	const issuer = env.OAUTH_ISSUER;
	if (!issuer) return notConfigured();
	const q = url.searchParams;
	const scope = q.get("scope") || SCOPE_NAMES.read;
	if (q.get("response_type") !== "code" || q.get("resource") !== issuer + "/mcp" || q.get("code_challenge_method") !== "S256" || !challenge32(q.get("code_challenge") ?? "") || !validScopes(scope) || (q.get("state") ?? "").length > 2048) {
		return oauthError(400, "invalid_request", "Require code, S256 PKCE, relay MCP resource and supported scopes");
	}
	const nonce = browserNonce(request);
	const setNonce = nonceCookie(nonce, issuer);
	const oauth = authorizationServer(issuer).getOAuthApi(env);
	// Outside the try: a registry outage is index.ts's 503 "key registry
	// unavailable", not storeFailure's OAuth storage error.
	const loggedIn = (await keys.validate(env, keys.cookieKey(request))) !== null;
	try {
		const client = await oauth.lookupClient(q.get("client_id") ?? "");
		if (!client) return withCookie(oauthError(400, "invalid_request", "Client registration expired or is unknown. Remove and re-add this connector in your MCP client, then reconnect"), setNonce);
		let parsed;
		try {
			// The library checks the callback against the registration (any
			// port on loopback, as Go's matchesRedirect), on the issuer's URL.
			parsed = await oauth.parseAuthRequest(new Request(issuer + "/oauth/authorize" + url.search));
		} catch {
			return withCookie(oauthError(400, "invalid_request", "Redirect URI is not registered for this client"), setNonce);
		}
		parsed.scope = scope.split(" ").filter(Boolean);
		const sealed = await seal(env, { id: crypto.randomUUID(), request: parsed, browser: await sha256(nonce), expires: Date.now() + PENDING_MS });
		return withCookie(page(200, { name: client.clientName || "MCP client", redirect: parsed.redirectUri, request: sealed, loggedIn, write: parsed.scope.includes(SCOPE_NAMES.write) }), setNonce);
	} catch (err) {
		return storeFailure(err);
	}
}

// consentPost is relayserver oauthConsent, in its order: the form (16 KiB, no
// query string, strictly parsed), the origin, the key (the dashboard cookie,
// or the relay secret typed in), the decision, the sealed request (this
// browser's, not expired), then for allow: not a paired device's key, and a
// daemon of the key's account connected. Allow issues the code and signs the
// browser in to the dashboard, as Go's does; deny says so to the client.
export async function consentPost(request: Request, env: Env, url: URL, keys: KeyChecks): Promise<Response> {
	const form = await oauthForm(request, url);
	if (!form) return oauthError(400, "invalid_request", "Invalid form");
	const origin = request.headers.get("Origin");
	if (origin && origin !== env.OAUTH_ISSUER) return oauthError(403, "access_denied", "Invalid origin");
	const issuer = env.OAUTH_ISSUER;
	if (!issuer) return oauthError(403, "access_denied", "Invalid origin");
	const secret = form.get("relay_secret") ?? "";
	const key = await keys.validate(env, secret !== "" ? secret : keys.cookieKey(request));
	const decision = form.get("decision");
	if (decision !== "allow" && decision !== "deny") return oauthError(400, "invalid_request", "Choose allow or deny");
	try {
		const sealed = form.get("request") ?? "";
		const pending = await unseal(env, sealed);
		const nonce = cookie(request, NONCE_COOKIE);
		const now = Date.now();
		if (!pending || now >= pending.expires || !nonce || (await sha256(nonce)) !== pending.browser) {
			return oauthError(400, "invalid_request", "Authorization expired or browser session changed");
		}
		const oauth = authorizationServer(issuer).getOAuthApi(env);
		const client = await oauth.lookupClient(pending.request.clientId);
		if (!client) return oauthError(400, "invalid_request", "Unknown client");
		if (decision === "deny" && (await consentWasUsed(env, pending))) return oauthError(400, "invalid_request", "Consent was already used");
		if (decision === "deny") return redirect(authorizationErrorRedirect(pending.request, "access_denied"));
		// A key in its rotation overlap still connects daemons, but approves no
		// app: a rotation often answers a leak (Go approves with it; relay.md).
		// A deny needs no key, as in Go, so this is past the deny.
		const rotated = key !== null && !key.device && key.ends !== null;
		const refusal = key?.device ? CONSENT_DEVICE_KEY : rotated ? keys.keyRotated : !key || !(await daemonOnline(env, key.tenant)) ? CONSENT_NO_DAEMON : "";
		if (refusal) {
			return page(rotated ? 409 : 403, { name: client.clientName || "MCP client", redirect: pending.request.redirectUri, request: sealed, loggedIn: false, write: pending.request.scope.includes(SCOPE_NAMES.write), error: refusal });
		}
		if (!(await consentUsed(env, pending, now))) return oauthError(400, "invalid_request", "Consent was already used");
		const at = Date.now();
		const props = { tenant: key!.tenant, keyId: key!.keyId, at };
		const { redirectTo } = await oauth.completeAuthorization({ request: pending.request, userId: await grantUser(env, key!.tenant), scope: pending.request.scope, props, metadata: { at }, revokeExistingGrants: false });
		const secure = issuer.startsWith("https:") ? "; Secure" : "";
		return withCookie(redirect(redirectTo), `rw_token=${key!.key}; Path=/; Max-Age=${GRANT_SECONDS}; HttpOnly${secure}; SameSite=Lax`);
	} catch (err) {
		return storeFailure(err);
	}
}

// The Go relay's refusals at consent, word for word.
export const CONSENT_DEVICE_KEY = "This is a paired device's key, which cannot connect apps. Enter the relay secret from your machine's daemon (relay.api_key), then try again.";
const CONSENT_NO_DAEMON = "No connected daemon matches this secret. Check the secret and ensure your daemon is online, then try again.";

const PENDING_MS = 10 * 60 * 1000; // oauthPending's 10 minutes
const GRANT_SECONDS = 30 * 24 * 3600; // grantLifetime: the dashboard cookie consent sets
export const NONCE_COOKIE = "rw_oauth_csrf";

// daemonOnline is relayserver anyDaemon: the account has a connected daemon,
// so the key is a mesh's, not merely well-formed.
async function daemonOnline(env: Env, tenant: string): Promise<boolean> {
	return (await env.TENANT.getByName(tenant).daemons()).length > 0;
}

function page(status: number, view: ConsentView): Response {
	return withOAuthHeaders(new Response(consentPage(view), { status, headers: { "Content-Type": "text/html; charset=utf-8" } }));
}

function redirect(location: string): Response {
	return withOAuthHeaders(new Response(null, { status: 303, headers: { Location: location } }));
}

function withCookie(response: Response, setCookie: string): Response {
	response.headers.append("Set-Cookie", setCookie);
	return response;
}

// browserNonce is relayserver browserNonce: this browser's rw_oauth_csrf, or a
// new one; renewed either way so other open consent tabs stay valid.
export function browserNonce(request: Request): string {
	const have = cookie(request, NONCE_COOKIE);
	if (have && have.length === 43) return have;
	const bytes = crypto.getRandomValues(new Uint8Array(32));
	return btoa(String.fromCharCode(...bytes)).replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "");
}

export function nonceCookie(nonce: string, issuer: string): string {
	return `${NONCE_COOKIE}=${nonce}; Path=/oauth; Max-Age=600; HttpOnly${issuer.startsWith("https:") ? "; Secure" : ""}; SameSite=Lax`;
}

export function cookie(request: Request, name: string): string | null {
	for (const part of (request.headers.get("Cookie") ?? "").split(";")) {
		const [k, ...v] = part.trim().split("=");
		if (k === name) return v.join("=");
	}
	return null;
}

// challenge32: a PKCE S256 challenge is 32 bytes, base64url without padding.
function challenge32(s: string): boolean {
	return /^[A-Za-z0-9_-]{43}$/.test(s);
}

// validScopes is relayserver validScopes: known scopes only, read among them.
function validScopes(scope: string): boolean {
	const parts = scope.split(/\s+/).filter(Boolean);
	const known: string[] = Object.values(SCOPE_NAMES);
	return parts.length > 0 && parts.every((p) => known.includes(p)) && parts.includes(SCOPE_NAMES.read);
}

function notConfigured(): Response {
	return oauthError(404, "not_found", "OAuth is not configured on this relay (OAUTH_ISSUER)");
}

// storeFailure: no OAUTH_KEY is a relay not set up for OAuth; anything else
// is the store failing. Either way 503, never a half-made grant.
export function storeFailure(err: unknown): Response {
	if (err instanceof Error && err.name === "OAuthKeyMissing") return oauthError(503, "temporarily_unavailable", "OAuth is not configured on this relay (OAUTH_KEY)");
	console.error("oauth: consent: storage unavailable:", err);
	return oauthError(503, "temporarily_unavailable", "OAuth storage unavailable");
}

// oauthForm is relayserver parseOAuthForm: Go's ParseForm reads a
// urlencoded body and ignores any other (an empty form).
export async function oauthForm(request: Request, url: URL): Promise<URLSearchParams | null> {
	if (url.search !== "") return null;
	const text = await readCapped(request, FORM_LIMIT);
	if (text === null) return null;
	const type = (request.headers.get("Content-Type") ?? "").split(";")[0].trim().toLowerCase();
	return type === "application/x-www-form-urlencoded" ? parseGoForm(text) : new URLSearchParams();
}

const FORM_LIMIT = 16 << 10; // parseOAuthForm's MaxBytesReader
