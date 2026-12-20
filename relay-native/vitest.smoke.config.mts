import { defineConfig } from "vitest/config";

// The opt-in smoke against the real inference provider, run by hand:
//   MANAGED_SMOKE=1 npx vitest run --config vitest.smoke.config.mts
// It runs in Node and reaches Workers AI through getPlatformProxy and
// wrangler.smoke.jsonc, so it is never part of `npm test`.
export default defineConfig({
	test: { include: ["test/smoke/**/*.test.ts"], environment: "node", testTimeout: 90_000, hookTimeout: 60_000 },
});
