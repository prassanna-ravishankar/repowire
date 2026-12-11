// The consent page, as the Go relay's consentTemplate renders it (byte for
// byte: consent-golden.json is Go's own rendering, kept current by
// relayserver's TestConsentPageGolden). Every field is the client's or the
// request's, so every field is escaped as html/template escapes it.
import { parseGoForm, readCapped } from "../body";
import type { Env } from "../env";
import { oauthError, withOAuthHeaders } from "./http";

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

function esc(s: string): string {
	return s.replace(/[\0"&'+<>]/g, (c) => ENTITIES[c]);
}

// consentPost is the front of relayserver oauthConsent, in its order: the
// form (16 KiB, no query string, strictly parsed), the origin, the decision.
// What follows (opening the sealed request, checking the secret's daemon,
// issuing the code) needs lane C's grant store, so it answers 501 naming
// lane C.
export async function consentPost(request: Request, env: Env, url: URL): Promise<Response> {
	const form = await oauthForm(request, url);
	if (!form) return oauthError(400, "invalid_request", "Invalid form");
	const origin = request.headers.get("Origin");
	if (origin && origin !== env.OAUTH_ISSUER) return oauthError(403, "access_denied", "Invalid origin");
	const decision = form.get("decision");
	if (decision !== "allow" && decision !== "deny") return oauthError(400, "invalid_request", "Choose allow or deny");
	return withOAuthHeaders(Response.json({ error: "not_implemented", lane: "C (oauth: consent grant)" }, { status: 501 }));
}

// oauthForm is relayserver parseOAuthForm: Go's ParseForm reads a
// urlencoded body and ignores any other (an empty form).
async function oauthForm(request: Request, url: URL): Promise<URLSearchParams | null> {
	if (url.search !== "") return null;
	const text = await readCapped(request, FORM_LIMIT);
	if (text === null) return null;
	const type = (request.headers.get("Content-Type") ?? "").split(";")[0].trim().toLowerCase();
	return type === "application/x-www-form-urlencoded" ? parseGoForm(text) : new URLSearchParams();
}

const FORM_LIMIT = 16 << 10; // parseOAuthForm's MaxBytesReader
