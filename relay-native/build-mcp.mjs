// Builds src/gen/mcp-server.mjs: the MCP SDK, zod and the relay's tools as one
// module that wrangler uploads beside the Worker (the "rules" in
// wrangler.jsonc) and /mcp imports on its first call. Bundled into the Worker,
// they are compiled and their schemas built on every startup, and every
// WebSocket upgrade waits for startup. Remote MCP's OAuth and its consent and
// Connected apps pages are in it too.
//
// The module gets its own copy of whatever it imports. So it never imports
// the key registry (src/keys.ts validate, keyRow): a second copy of
// RegistryUnavailable would not be the class index.ts answers 503 for, and a
// registry outage would fail open. Code here that needs a key check takes the
// main module's (src/oauth/consent.ts KeyChecks).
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
	// The skills' SKILL.md files, as text (src/mcp/skills.ts).
	loader: { ".md": "text" },
	logLevel: "warning",
});
