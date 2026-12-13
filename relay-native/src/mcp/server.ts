// The separately loaded module's entry point (build-mcp.mjs bundles it to
// src/gen/mcp-server.mjs): /mcp's server, and remote MCP's OAuth. Loaded on
// the first request that needs it, never at Worker startup.
export { WebStandardStreamableHTTPServerTransport } from "@modelcontextprotocol/server";
export { mcpServer } from "./tools";
export { authorizationServer, bearerAuth, grantUser, mcpResource, refreshReplayed, refreshUsed, revokedByToken } from "../oauth/server";
