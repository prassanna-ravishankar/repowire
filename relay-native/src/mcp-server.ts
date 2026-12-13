// mcpServerModule.load imports /mcp's server, built apart by build-mcp.mjs.
// Wrangler leaves the specifier as written and the runtime resolves it against
// the Worker's main module, so this import lives beside src/index.ts. (An
// object, so a test can make the load fail.)
export const mcpServerModule = { load: () => import("./gen/mcp-server.mjs") };
