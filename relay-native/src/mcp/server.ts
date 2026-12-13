// The MCP server's entry point: build-mcp.mjs bundles it to src/gen/mcp-server.mjs,
// which routes.ts imports on the first /mcp call, never at Worker startup.
export { WebStandardStreamableHTTPServerTransport } from "@modelcontextprotocol/server";
export { mcpServer } from "./tools";
