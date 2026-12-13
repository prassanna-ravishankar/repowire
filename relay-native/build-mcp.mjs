// Builds src/gen/mcp-server.mjs: the MCP SDK, zod and the relay's tools as one
// module that wrangler uploads beside the Worker (the "rules" in
// wrangler.jsonc) and /mcp imports on its first call. Bundled into the Worker,
// they are compiled and their schemas built on every startup, and every
// WebSocket upgrade waits for startup.
import { build } from "esbuild";

await build({
	entryPoints: ["src/mcp/server.ts"],
	outfile: "src/gen/mcp-server.mjs",
	bundle: true,
	format: "esm",
	platform: "neutral",
	target: "es2024",
	// Wrangler's own resolution for a Worker.
	conditions: ["workerd", "worker", "browser"],
	mainFields: ["module", "main"],
	external: ["cloudflare:*"],
	logLevel: "warning",
});
