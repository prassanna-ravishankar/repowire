import path from "node:path";
import { cloudflareTest, readD1Migrations } from "@cloudflare/vitest-plugin";
import { defineConfig } from "vitest/config";

// Unit tests run in workerd with the Worker's own wrangler config; the
// conformance suite (scripts/relay-conformance.py) checks the relay from outside.
// Every test file starts on the real D1 schema: test/setup.ts applies all of
// migrations/ in order, the same set `wrangler d1 migrations apply` does, so a
// lane's migration that clashes with another's fails here first.
export default defineConfig(async () => {
	await import("./build-mcp.mjs"); // /mcp loads the server from its build (wrangler builds it for dev and deploy)
	await import("./build-managed.mjs"); // the Managed object loads its behaviour from its build
	await import("./build-accounts.mjs");
	await import("./stamp-build.mjs"); // /health reports the commit it stamps
	const migrations = await readD1Migrations(path.join(import.meta.dirname, "migrations"));
	return {
		plugins: [cloudflareTest({ wrangler: { configPath: "./wrangler.jsonc" }, miniflare: { bindings: { TEST_MIGRATIONS: migrations, MANAGED_ENABLED: "1" } } })],
		// test/smoke is the opt-in provider smoke (vitest.smoke.config.mts), run by hand.
		test: { setupFiles: ["./test/setup.ts"], exclude: ["**/node_modules/**", "test/smoke/**"] },
	};
});
