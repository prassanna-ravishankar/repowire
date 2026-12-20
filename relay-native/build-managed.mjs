// Builds src/gen/managed.mjs: the managed machine's behaviour (src/managed/impl.ts)
// as one module that wrangler uploads beside the Worker (the "rules" in
// wrangler.jsonc) and the Managed object imports on its first wake. Bundled
// into the Worker it would be compiled on every startup, which every daemon
// dial waits for (startup-budget.py); as its own module it costs nothing
// until a tenant with managed on is asked. See build-mcp.mjs for the rule on
// what such a module may import.
import { build } from "esbuild";

await build({
	entryPoints: ["src/managed/impl.ts"],
	outfile: "src/gen/managed.mjs",
	bundle: true,
	format: "esm",
	platform: "neutral",
	target: "es2024",
	conditions: ["workerd", "worker", "browser"],
	mainFields: ["module", "main"],
	external: ["cloudflare:*"],
	logLevel: "warning",
});
