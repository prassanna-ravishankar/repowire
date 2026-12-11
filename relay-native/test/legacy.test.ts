// Lane B: /d/{token}/{path...}, old clients' key-in-path tunnel, against the
// Worker in workerd with a stand-in Tenant that records what reaches it.
import { env } from "cloudflare:workers";
import { describe, expect, it } from "vitest";
import type { Env } from "../src/env";
import worker from "../src/index";
import { secretHash } from "../src/keys";
import { RELAY_KEY_HASH } from "../src/tunnel/conn";

const E = env as unknown as Env;

function withTenant(): { env: Env; seen: { tenant: string; request: Request }[] } {
	const seen: { tenant: string; request: Request }[] = [];
	const ns = { getByName: (tenant: string) => ({ fetch: async (request: Request) => (seen.push({ tenant, request }), new Response("from the daemon")) }) };
	return { env: { ...E, TENANT: ns as unknown as Env["TENANT"] }, seen };
}

const call = (e: Env, path: string, init?: RequestInit) => worker.fetch(new Request("https://relay.test" + path, init), e);

describe("legacy /d/{token}/ tunnel", () => {
	it("tunnels the rest of the path and the query to the key's tenant", async () => {
		const { env: e, seen } = withTenant();
		const key = "rw_test-" + crypto.randomUUID().replaceAll("-", "");
		const r = await call(e, `/d/${key}/peers/a%2Fb?x=1`, { method: "POST", body: "hi" });
		expect([r.status, await r.text()]).toEqual([200, "from the daemon"]);
		const hash = await secretHash(key);
		expect(seen).toHaveLength(1);
		expect(seen[0].tenant).toBe("token-" + hash);
		const url = new URL(seen[0].request.url);
		expect(url.pathname + url.search).toBe("/peers/a%2Fb?x=1");
		expect(seen[0].request.method).toBe("POST");
		expect(await seen[0].request.text()).toBe("hi");
		expect(seen[0].request.headers.get(RELAY_KEY_HASH)).toBe(hash);
	});

	it("refuses a bad key with Go's 401, and a path without a slash after it is 404", async () => {
		const { env: e, seen } = withTenant();
		const bad = await call(e, "/d/rw_short/peers");
		expect([bad.status, await bad.text()]).toEqual([401, '{"detail":"Invalid API key"}\n']);
		expect((await call(e, "/d/rw_" + "x".repeat(40))).status).toBe(404);
		expect(seen).toHaveLength(0);
	});
});
