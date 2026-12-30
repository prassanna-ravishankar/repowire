import { build } from "esbuild";

await build({
	entryPoints: ["src/accounts/handler.ts"],
	outfile: "src/gen/accounts.mjs",
	bundle: true,
	format: "esm",
	platform: "neutral",
	target: "es2024",
	conditions: ["workerd", "worker", "browser"],
	mainFields: ["module", "main"],
	external: ["cloudflare:*"],
	logLevel: "warning",
});
