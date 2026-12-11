// Lane F: the dashboard's sign-in and its static files. Sign-in matches the Go
// relay (relayserver server.go: landing, auth, authCheck, dashboard); the
// static paths, headers and cache rules match the stage-1 Worker
// (deploy/cloudflare/src/index.ts), which ported repowire-web's nginx.
import landingPage from "../../assets/landing.html";
import type { Env } from "../env";
import { type APIKey, cookieKey, validate } from "../keys";
import { type Handler, type Route, route } from "../route";
import { goError } from "../wire";

const COOKIE_MAX_AGE = 30 * 24 * 3600;
// Go's ParseForm reads at most 10 MB of a urlencoded body.
const FORM_LIMIT = 10 << 20;
// RFC 6265 cookie-octet.
const COOKIE_VALUE = /^[\x21\x23-\x2B\x2D-\x3A\x3C-\x5B\x5D-\x7E]+$/;

// The headers repowire-web sends (web-image/security-headers.conf).
const SECURITY_HEADERS: Record<string, string> = {
	"X-Content-Type-Options": "nosniff",
	"Referrer-Policy": "strict-origin-when-cross-origin",
	"Permissions-Policy": "interest-cohort=()",
	"X-Frame-Options": "DENY",
	"Content-Security-Policy":
		"default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; font-src 'self' data:; script-src 'self' 'unsafe-inline'; connect-src 'self'; base-uri 'self'; frame-ancestors 'none'; form-action 'self'",
	"X-Repowire-Served-By": "repowire-web",
};

const LANDING_ERRORS: Record<string, string> = {
	missing_token: "Enter your relay key.",
	invalid_key: "That relay key was not recognized.",
	no_daemon: "No daemon is connected for that relay key.",
	bad_origin: "Sign in from this relay's own page.",
};

// validKey is relayserver keyFor: validate(), and the key must also be a valid
// cookie value, since sign-in echoes it into Set-Cookie.
async function validKey(env: Env, key: string | null): Promise<APIKey | null> {
	return key !== null && COOKIE_VALUE.test(key) ? validate(env, key) : null;
}

function redirect(location: string, status: 302 | 303, headers: Record<string, string> = {}): Response {
	return new Response(null, { status, headers: { Location: location, ...headers } });
}

// GET /: the sign-in page, or the dashboard for a browser already signed in.
const landing: Handler = async (request, env, url) => {
	if (await validKey(env, cookieKey(request))) return redirect("/dashboard", 302);
	const message = LANDING_ERRORS[url.searchParams.get("error") ?? ""];
	const error = message ? `<p class="error">${message}</p>` : "";
	return new Response(landingPage.replace("{{ERROR}}", error), { headers: { "Content-Type": "text/html; charset=utf-8" } });
};

// POST /auth: the landing form's key becomes the dashboard cookie, once a
// daemon of its tenant is connected.
const signIn: Handler = async (request, env, url) => {
	if (!ownOrigin(request, url)) return redirect("/?error=bad_origin", 303);
	const token = (await formValue(request, url, "token"))?.trim();
	if (!token) return redirect("/?error=missing_token", 303);
	const key = await validKey(env, token);
	if (!key) return redirect("/?error=invalid_key", 303);
	let daemons: unknown[];
	try {
		daemons = await env.TENANT.getByName(key.tenant).daemons();
	} catch (error) {
		// The tenant's object failed mid-call (a reset). Say so rather than
		// claim no daemon is connected; the browser can simply try again.
		console.error("sign-in: tenant daemons() failed:", error);
		return goError(503, "Could not reach this key's daemons; try again");
	}
	if (daemons.length === 0) return redirect("/?error=no_daemon", 303);
	const setCookie = `rw_token=${token}; Path=/; Max-Age=${COOKIE_MAX_AGE}; HttpOnly; Secure; SameSite=Lax`;
	return redirect("/dashboard", 303, { "Set-Cookie": setCookie });
};

// ownOrigin reports whether the sign-in form came from this relay's own page.
// A browser sends Origin on every cross-site POST, so a form posted by another
// site carries a foreign Origin and must not receive the cookie: the victim's
// browser would land in the attacker's dashboard (login CSRF). A client that
// sends neither header (curl, an app) is not a browser form and has no browser
// session to hijack, so it still signs in.
function ownOrigin(request: Request, url: URL): boolean {
	const origin = request.headers.get("Origin");
	if (origin !== null) return hostIs(origin, url.host);
	const referer = request.headers.get("Referer");
	if (referer !== null) return hostIs(referer, url.host);
	return true;
}

// hostIs reports whether raw, an Origin or Referer value, names own.
function hostIs(raw: string, own: string): boolean {
	try {
		return new URL(raw).host.toLowerCase() === own.toLowerCase();
	} catch {
		return false;
	}
}

// formValue reads a field as Go's ParseForm does: a urlencoded body first,
// then the query string. null is ParseForm's error, such as a body over its
// 10 MB cap.
async function formValue(request: Request, url: URL, name: string): Promise<string | null> {
	if ((request.headers.get("Content-Type") ?? "").toLowerCase().startsWith("application/x-www-form-urlencoded")) {
		const text = await readCapped(request, FORM_LIMIT);
		if (text === null) return null;
		const body = new URLSearchParams(text);
		if (body.has(name)) return body.get(name) ?? "";
	}
	return url.searchParams.get(name) ?? "";
}

// readCapped reads a body as text, or null once it passes limit bytes.
async function readCapped(request: Request, limit: number): Promise<string | null> {
	if (Number(request.headers.get("Content-Length") ?? 0) > limit) return null;
	if (!request.body) return "";
	const chunks: Uint8Array[] = [];
	let size = 0;
	const reader = request.body.getReader();
	for (;;) {
		const { done, value } = await reader.read();
		if (done) break;
		size += value.byteLength;
		if (size > limit) {
			await reader.cancel();
			return null;
		}
		chunks.push(value);
	}
	const bytes = new Uint8Array(size);
	let at = 0;
	for (const chunk of chunks) {
		bytes.set(chunk, at);
		at += chunk.byteLength;
	}
	return new TextDecoder().decode(bytes);
}

// GET /auth/check: 204 or 401, nothing else. The page asks as it opens and
// sends a refused browser to sign in, so the sign-in gate stays the relay's.
const authCheck: Handler = async (request, env) =>
	new Response(null, { status: (await validKey(env, cookieKey(request))) ? 204 : 401, headers: { "Cache-Control": "no-store" } });

// asset serves a file of web/out with repowire-web's headers.
function asset(cache?: string): Handler {
	return async (request, env, url) => {
		const response = await env.ASSETS.fetch(new Request(url, request));
		const served = new Response(response.body, response);
		for (const [name, value] of Object.entries(SECURITY_HEADERS)) served.headers.set(name, value);
		// Only a file that exists gets its cache rule: a year-long immutable 404
		// would pin a chunk missing mid-deploy in browsers for a year.
		if (cache && response.ok) served.headers.set("Cache-Control", cache);
		return served;
	};
}

const dashboardPage = asset("no-cache, must-revalidate");

// GET /dashboard: the page, whose data comes from relay calls that check the
// cookie themselves. A browser without a valid cookie goes to sign in.
const dashboard: Handler = async (request, env, url) =>
	(await validKey(env, cookieKey(request))) ? dashboardPage(request, env, url) : redirect("/", 302);

// notFound is Go's http.NotFound. The Go relay serves / to GET alone (not
// HEAD), and anything else there is not a tunnel path, so it is a 404.
function notFound(): Response {
	return new Response("404 page not found\n", { status: 404, headers: { "Content-Type": "text/plain; charset=utf-8", "X-Content-Type-Options": "nosniff" } });
}

// methods answers a path for the methods it has, and 405 for the rest, as Go's
// ServeMux does (GET includes HEAD).
function methods(handlers: Record<string, Handler>): Handler {
	const allow = Object.keys(handlers).flatMap((m) => (m === "GET" ? ["GET", "HEAD"] : [m]));
	return async (request, env, url) => {
		const handle = handlers[request.method === "HEAD" ? "GET" : request.method];
		if (handle) return handle(request, env, url);
		return new Response("Method Not Allowed\n", { status: 405, headers: { Allow: allow.join(", "), "Content-Type": "text/plain; charset=utf-8" } });
	};
}

export const dashboardRoutes: Route[] = [
	route("*", "/", async (request, env, url) => (request.method === "GET" ? landing(request, env, url) : notFound())),
	route("*", "/auth", methods({ POST: signIn })),
	route("*", "/auth/check", methods({ GET: authCheck })),
	route("*", "/dashboard", methods({ GET: dashboard })),
	route("*", "/_next/static/*", methods({ GET: asset("public, max-age=31536000, immutable") })),
	route("*", "/_next/*", methods({ GET: asset() })),
	route("*", "/brand/*", methods({ GET: asset() })),
	route("*", "/favicon.ico", methods({ GET: asset() })),
];
