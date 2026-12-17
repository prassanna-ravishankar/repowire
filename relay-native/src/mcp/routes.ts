// /mcp, as the Go relay serves it (relayserver registerRelayMCP): its OAuth
// headers on every answer, the origin check, the bearer, a 1 MiB body, then a
// stateless streamable-HTTP MCP server answering in JSON. The server itself
// (the SDK, zod, the tools) is a separate module loaded on the first call
// (build-mcp.mjs), so it costs the Worker's startup nothing.
import { readCapped } from "../body";
import type { Env } from "../env";
import { type Handler, type Route, route } from "../route";
import { goError } from "../wire";
import { type McpServerModule, loadMcpModule } from "../mcp-server";
import { withOAuthHeaders } from "../oauth/http";
import { type McpAuth, testAuth } from "./auth";
import type { SkillCatalog } from "@modelcontextprotocol/server/ext/skills";

const BODY_LIMIT = 1 << 20;

const mcp: Handler = async (request, env) => withOAuthHeaders(await serve(request, env));

async function serve(request: Request, env: Env): Promise<Response> {
	const test = await testAuth(env, request);
	if (test instanceof Response && test.status === 500) return test; // misconfigured: refuse everything
	// relayserver sameOrigin: no Origin (an empty one counts as none), or the
	// relay's own.
	const origin = request.headers.get("Origin");
	if (origin && origin !== env.OAUTH_ISSUER) {
		return plainError(403, "Invalid origin");
	}
	const server = await loadMcpModule();
	if (!server) return plainError(503, "MCP server unavailable, try again", { "Retry-After": "1" });
	// An OAuth access token for this relay's /mcp; with test auth on (wrangler
	// dev, CI), an owner's relay key as well.
	const auth = test && !(test instanceof Response) ? test : await server.bearerAuth(env, request);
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
	const body = new Request(request, { body: text });
	// The 2026-07-28 revision (a request carrying its _meta envelope) gets the
	// SDK's per-request handler, which also serves the skills (skills.ts).
	// Everything else is 2025-era and is served exactly as before.
	if (!(await server.isLegacyRequest(body, parsedBody))) return serveModern(server, env, auth, body, parsedBody);
	const { WebStandardStreamableHTTPServerTransport, mcpServer } = server;
	const transport = new WebStandardStreamableHTTPServerTransport({ sessionIdGenerator: undefined, enableJsonResponse: true });
	await mcpServer(env, auth).connect(transport);
	return transport.handleRequest(body, { parsedBody });
}

// serveModern answers one 2026-07-28 request. legacy "reject": the 2025-era
// path above stays this relay's own (JSON answers), never the SDK fallback's.
// A skill catalog that will not build is a 503, as an unloaded module is.
async function serveModern(server: McpServerModule, env: Env, auth: McpAuth, request: Request, parsedBody: unknown): Promise<Response> {
	// The SDK would answer subscriptions/listen with an event stream that a
	// per-request handler can never publish to, held open until the client
	// leaves. This relay keeps no streams (as with GET above): the method is
	// not served.
	const message = parsedBody as { id?: unknown; method?: unknown } | undefined;
	if (message?.method === "subscriptions/listen") {
		return Response.json({ jsonrpc: "2.0", id: message.id ?? null, error: { code: -32601, message: "Method not found: this relay keeps no subscription streams" } });
	}
	let skills: SkillCatalog;
	try {
		skills = await server.skillCatalog();
	} catch (err) {
		console.error("mcp: the skill catalog did not build; the next call tries again:", err);
		return plainError(503, "MCP server unavailable, try again", { "Retry-After": "1" });
	}
	return server.createMcpHandler(() => server.modernServer(env, auth, skills), { legacy: "reject" }).fetch(request, { parsedBody });
}

// plainError is Go's http.Error: the message and a newline, as plain text.
function plainError(status: number, message: string, headers: Record<string, string> = {}): Response {
	return new Response(message + "\n", { status, headers: { "Content-Type": "text/plain; charset=utf-8", "X-Content-Type-Options": "nosniff", ...headers } });
}

export const mcpRoutes: Route[] = [route("*", "/mcp", mcp)];
