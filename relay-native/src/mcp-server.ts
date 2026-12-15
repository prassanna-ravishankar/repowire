// The separately built module (build-mcp.mjs): /mcp's server and remote
// MCP's OAuth, loaded on the first request that needs them. Wrangler leaves
// the specifier as written and the runtime resolves it against the Worker's
// main module, so this import lives beside src/index.ts. (An object, so a
// test can make the load fail.)
export const mcpServerModule = { load: () => import("./gen/mcp-server.mjs") };

export type McpServerModule = Awaited<ReturnType<typeof mcpServerModule.load>>;

// loadMcpModule is the module, or null when it did not load. A failed load
// is not kept: the next call imports again, and meanwhile the caller answers
// 503.
export async function loadMcpModule(): Promise<McpServerModule | null> {
	try {
		return await mcpServerModule.load();
	} catch (err) {
		console.error("mcp: the server module did not load; the next call tries again:", err);
		return null;
	}
}
