// The Go relay's OAuth response helpers (relayserver oauthHeaders,
// oauthError), shared by /mcp and the OAuth endpoints.
import { goJSON } from "../wire";

// oauthHeaders: nothing an OAuth answer carries is cached, referred or framed.
export const OAUTH_HEADERS: Record<string, string> = {
	"Cache-Control": "no-store",
	Pragma: "no-cache",
	"Referrer-Policy": "same-origin",
	"X-Content-Type-Options": "nosniff",
	"Content-Security-Policy": "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'",
};

// withOAuthHeaders sets them on an answer.
export function withOAuthHeaders(response: Response): Response {
	const out = new Response(response.body, response);
	for (const [name, value] of Object.entries(OAUTH_HEADERS)) out.headers.set(name, value);
	return out;
}

// oauthError is {"error", "error_description"}, as RFC 6749 shapes it.
export function oauthError(status: number, code: string, description: string): Response {
	return withOAuthHeaders(goJSON(status, { error: code, error_description: description }));
}
