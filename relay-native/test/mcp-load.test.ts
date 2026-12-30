// /mcp's server is a module loaded on the first call (build-mcp.mjs). A load
// that fails answers 503, and the next call loads again.
import { env } from "cloudflare:workers";
import { describe, expect, it, vi } from "vitest";
import type { Env } from "../src/env";
import { mcpServerModule } from "../src/mcp-server";
import { mcpRoutes } from "../src/mcp/routes";
import { oauthRoutes } from "../src/oauth/routes";

const ISSUER = "http://127.0.0.1:8788";

function list(key: string): Promise<Response> {
	const request = new Request(`${ISSUER}/mcp`, {
		method: "POST",
		headers: { "Content-Type": "application/json", Accept: "application/json, text/event-stream", Authorization: `Bearer ${key}` },
		body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/list" }),
	});
	return mcpRoutes[0].handle(request, { ...(env as Env), MCP_TEST_AUTH: "1", OAUTH_ISSUER: ISSUER }, new URL(request.url));
}

describe("the MCP server module", () => {
	it("answers 503 when it fails to load, and loads on the next call", async () => {
		const key = "rw_test_" + crypto.randomUUID().replaceAll("-", "");
		const log = vi.spyOn(console, "error").mockImplementation(() => {});
		const load = vi.spyOn(mcpServerModule, "load").mockRejectedValueOnce(new Error("Module not found: file:///gen/mcp-server.mjs"));
		try {
			const failed = await list(key);
			expect(failed.status).toBe(503);
			expect(failed.headers.get("Retry-After")).toBe("1");
			expect(failed.headers.get("WWW-Authenticate")).toBeNull();
			expect(await failed.text()).toBe("MCP server unavailable, try again\n");
			expect(log).toHaveBeenCalledOnce();
			const next = await list(key);
			expect(next.status).toBe(200);
			expect(load).toHaveBeenCalledTimes(2);
			expect(((await next.json()) as { result: { tools: unknown[] } }).result.tools.length).toBeGreaterThan(0);
		} finally {
			log.mockRestore();
			load.mockRestore();
		}
	});

	it("serves the consent and Connected apps pages from it: 503 when it fails to load, the page on the next call", async () => {
		const vars = { ...(env as Env), OAUTH_ISSUER: ISSUER, OAUTH_KEY: "test-oauth-key" };
		const url = new URL(ISSUER + "/oauth/connections");
		const handle = oauthRoutes.find((r) => r.method === "GET" && r.pattern.test(url))!.handle;
		const log = vi.spyOn(console, "error").mockImplementation(() => {});
		const load = vi.spyOn(mcpServerModule, "load").mockRejectedValueOnce(new Error("no module"));
		try {
			const failed = await handle(new Request(url), vars, url);
			expect(failed.status).toBe(503);
			expect(await failed.json()).toEqual({ error: "temporarily_unavailable", error_description: "OAuth unavailable, try again" });
			const next = await handle(new Request(url), vars, url);
			expect(next.status).toBe(200);
			expect(await next.text()).toContain("<h1>Connected apps</h1>");
		} finally {
			log.mockRestore();
			load.mockRestore();
		}
	});
});
