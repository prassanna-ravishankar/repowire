// loadMcpServer imports /mcp's server, built apart by build-mcp.mjs. Wrangler
// leaves the specifier as written and the runtime resolves it against the
// Worker's main module, so this import lives beside src/index.ts.
export const loadMcpServer = () => import("./gen/mcp-server.mjs");
