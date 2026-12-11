import { cloudflareTest } from "@cloudflare/vitest-plugin";
import { defineConfig } from "vitest/config";

// Unit tests run in workerd with the Worker's own wrangler config; the
// conformance suite (scripts/relay-conformance.py) checks the relay from outside.
export default defineConfig({
	plugins: [cloudflareTest({ wrangler: { configPath: "./wrangler.jsonc" } })],
});
