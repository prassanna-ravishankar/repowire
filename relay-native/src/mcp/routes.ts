// /mcp, as the Go relay serves it (relayserver registerRelayMCP): its OAuth
// headers on every answer, the origin check, the bearer, a 1 MiB body, then a
// stateless streamable-HTTP MCP server answering in JSON.
import { WebStandardStreamableHTTPServerTransport } from "@modelcontextprotocol/server";
import { readCapped } from "../body";
import type { Env } from "../env";
import { type Handler, type Route, route } from "../route";
import { goError } from "../wire";
import { testAuth } from "./auth";
import { mcpServer } from "./tools";

const BODY_LIMIT = 1 << 20;

// The Go relay's oauthHeaders.
const OAUTH_HEADERS: Record<string, string> = {
	"Cache-Control": "no-store",
	Pragma: "no-cache",
	"Referrer-Policy": "same-origin",
	"X-Content-Type-Options": "nosniff",
	"Content-Security-Policy": "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'",
};

const mcp: Handler = async (request, env) => {
	const response = await serve(request, env);
	const out = new Response(response.body, response);
	for (const [name, value] of Object.entries(OAUTH_HEADERS)) out.headers.set(name, value);
	return out;
};

async function serve(request: Request, env: Env): Promise<Response> {
	const auth = await testAuth(env, request);
	if (auth instanceof Response && auth.status === 500) return auth; // misconfigured: refuse everything
	// relayserver sameOrigin: no Origin (an empty one counts as none), or the
	// relay's own.
	const origin = request.headers.get("Origin");
	if (origin && origin !== env.OAUTH_ISSUER) {
		return plainError(403, "Invalid origin");
	}
	if (auth === undefined) {
		// Lane C's OAuth layer hands MCP an McpAuth; until it lands, only test
		// auth (wrangler dev, CI) reaches the tools.
		return Response.json({ error: "not_implemented", lane: "C (oauth)" }, { status: 501 });
	}
	if (auth instanceof Response) return auth;
	// The Go SDK's stateless handler takes POST only: no event stream to GET,
	// no session to DELETE.
	if (request.method !== "POST") return plainError(405, "Method Not Allowed", { Allow: "POST" });
	// The Go relay reads at most 1 MiB of a request (http.MaxBytesReader).
	const text = await readCapped(request, BODY_LIMIT);
	if (text === null) return goError(413, "MCP request body is larger than 1 MiB");
	let parsedBody: unknown;
	try {
		parsedBody = JSON.parse(text);
	} catch {
		parsedBody = undefined; // the transport answers its own parse error
	}
	// No JSON-RPC batches: one request, one call. The Go SDK refuses them from
	// 2025-06-18 (with these words) and takes them before; this relay refuses
	// every batch, so a POST can never fan out to many daemon calls.
	if (Array.isArray(parsedBody)) {
		const version = request.headers.get("MCP-Protocol-Version") || "2025-03-26";
		const why = version >= "2025-06-18" ? "in 2025-06-18 and later" : "by this relay";
		return plainError(400, `JSON-RPC batching is not supported ${why} (request version: ${version})`);
	}
	const transport = new WebStandardStreamableHTTPServerTransport({ sessionIdGenerator: undefined, enableJsonResponse: true });
	await mcpServer(env, auth).connect(transport);
	return transport.handleRequest(new Request(request, { body: text }), { parsedBody });
}

// plainError is Go's http.Error: the message and a newline, as plain text.
function plainError(status: number, message: string, headers: Record<string, string> = {}): Response {
	return new Response(message + "\n", { status, headers: { "Content-Type": "text/plain; charset=utf-8", "X-Content-Type-Options": "nosniff", ...headers } });
}

export const mcpRoutes: Route[] = [route("*", "/mcp", mcp)];
