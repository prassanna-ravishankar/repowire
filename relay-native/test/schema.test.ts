// The shared setup leaves tests on the schema wrangler would build.
import { env } from "cloudflare:workers";
import { describe, expect, it } from "vitest";

describe("D1 schema", () => {
	it("has every migrated table", async () => {
		const db = (env as unknown as { RELAY_DB: D1Database }).RELAY_DB;
		const { results } = await db.prepare("SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name").all<{ name: string }>();
		expect(results.map((r) => r.name)).toEqual(expect.arrayContaining(["relay_keys", "relay_pairings", "relay_shares", "push_bindings"]));
	});
});
