// Lane C (MCP): the fail-closed test-auth gate, the Go relay's /mcp framing,
// and the tools as relay-tools.json pins them.
import { env, exports } from "cloudflare:workers";
import { describe, expect, it } from "vitest";
import type { Env } from "../src/env";
import { loopbackIssuer } from "../src/mcp/auth";
import golden from "../src/mcp/relay-tools.json";
import { mcpRoutes } from "../src/mcp/routes";

const ISSUER = "http://127.0.0.1:8788";

function newKey(): string {
	return "rw_test_" + crypto.randomUUID().replaceAll("-", "");
}

// mcp calls /mcp with the given test-auth settings, set explicitly: the
// Worker's own env reads a local .dev.vars, which conformance/dev-vars.sh may
// have written.
function mcp(vars: Partial<Env>, body: unknown, headers: Record<string, string> = {}): Promise<Response> {
	const request = new Request("http://127.0.0.1:8788/mcp", {
		method: "POST",
		headers: { "Content-Type": "application/json", Accept: "application/json, text/event-stream", ...headers },
		body: typeof body === "string" ? body : JSON.stringify(body),
	});
	return mcpRoutes[0].handle(request, { ...(env as Env), ...vars }, new URL(request.url));
}

const testAuth = { MCP_TEST_AUTH: "1", OAUTH_ISSUER: ISSUER };
const list = { jsonrpc: "2.0", id: 1, method: "tools/list" };
const bearer = (key: string) => ({ Authorization: `Bearer ${key}` });

describe("test auth gate", () => {
	it("is honoured only on an http loopback issuer", () => {
		for (const ok of ["http://127.0.0.1:8788", "http://localhost:8796", "http://[::1]:8788", "http://127.0.0.1"]) {
			expect(loopbackIssuer(ok), ok).toBe(true);
		}
		for (const bad of [undefined, "", "https://127.0.0.1:8788", "http://relay.repowire.io", "http://127.0.0.1.evil.example", "http://localhost:8788/path", "http://u@localhost:8788", "not a url"]) {
			expect(loopbackIssuer(bad), String(bad)).toBe(false);
		}
	});

	it("refuses every request, loudly, when the issuer is not local", async () => {
		for (const OAUTH_ISSUER of [undefined, "https://relay.repowire.io", "https://127.0.0.1:8788"]) {
			const r = await mcp({ MCP_TEST_AUTH: "1", OAUTH_ISSUER }, list, bearer(newKey()));
			expect(r.status, String(OAUTH_ISSUER)).toBe(500);
			expect(await r.json()).toEqual({ detail: "MCP test auth enabled on a non-local relay" });
		}
	});

	it("takes a relay key as the bearer on a local issuer", async () => {
		const r = await mcp(testAuth, list, bearer(newKey()));
		expect(r.status).toBe(200);
		expect((await r.json<{ result: { tools: unknown } }>()).result.tools).toEqual(golden.tools);
	});

	it("is off without MCP_TEST_AUTH=1: a relay key reaches no tool", async () => {
		for (const MCP_TEST_AUTH of [undefined, "0", "true"]) {
			const r = await mcp({ MCP_TEST_AUTH, OAUTH_ISSUER: ISSUER }, list, bearer(newKey()));
			expect(r.status, String(MCP_TEST_AUTH)).toBe(501);
		}
	});
});

describe("/mcp", () => {
	it("answers a bad bearer with the Go relay's 401", async () => {
		for (const headers of [{}, bearer("not-a-key"), { Authorization: "Basic eA==" }]) {
			const r = await mcp(testAuth, list, headers);
			expect(r.status).toBe(401);
			expect(r.headers.get("WWW-Authenticate")).toBe(`Bearer resource_metadata="${ISSUER}/.well-known/oauth-protected-resource/mcp", scope="agents:read agents:write"`);
			expect(await r.json()).toEqual({ error: "invalid_token", error_description: "Connect or refresh your Repowire authorization" });
			expect(r.headers.get("Cache-Control")).toBe("no-store");
		}
	});

	it("refuses another origin and takes its own", async () => {
		const key = newKey();
		expect((await mcp(testAuth, list, { ...bearer(key), Origin: "https://evil.example" })).status).toBe(403);
		expect((await mcp(testAuth, list, { ...bearer(key), Origin: ISSUER })).status).toBe(200);
	});

	it("sets the Go relay's OAuth headers on its answers", async () => {
		const r = await mcp(testAuth, list, bearer(newKey()));
		expect(r.headers.get("Content-Security-Policy")).toBe("default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'");
		expect(r.headers.get("Referrer-Policy")).toBe("same-origin");
		expect(r.headers.get("X-Content-Type-Options")).toBe("nosniff");
		expect(r.headers.get("Pragma")).toBe("no-cache");
	});

	it("refuses a body over 1 MiB", async () => {
		const big = JSON.stringify({ ...list, params: { pad: "x".repeat(1 << 20) } });
		const r = await mcp(testAuth, big, bearer(newKey()));
		expect(r.status).toBe(413);
	});

	it("initializes as the Go relay does", async () => {
		const r = await mcp(testAuth, { jsonrpc: "2.0", id: 1, method: "initialize", params: { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: "t", version: "1" } } }, bearer(newKey()));
		expect(r.status).toBe(200);
		expect((await r.json<{ result: unknown }>()).result).toEqual(golden.initialize);
	});
});

describe("tools", () => {
	function call(key: string, name: string, args: Record<string, unknown> = {}) {
		return mcp(testAuth, { jsonrpc: "2.0", id: 1, method: "tools/call", params: { name, arguments: args } }, bearer(key)).then((r) => r.json<{ result: Record<string, unknown> }>());
	}

	it("frames machines as the Go relay does: structured content and its JSON text", async () => {
		const { result } = await call(newKey(), "machines");
		expect(result.structuredContent).toEqual({ machines: [], home_id: "" });
		expect(result.content).toEqual([{ type: "text", text: '{"machines":[],"home_id":""}' }]);
	});

	it("lists a connected daemon as the Go relay's machine row", async () => {
		const key = newKey();
		const dial = await exports.default.fetch("https://relay.test/ws/relay?daemon_id=laptop", { headers: { Upgrade: "websocket", Authorization: `Bearer ${key}` } });
		const ws = dial.webSocket!;
		ws.accept();
		try {
			const { result } = await call(key, "machines");
			const want = golden.calls.machines.structuredContent;
			const got = result.structuredContent as typeof want;
			expect(Object.keys(got.machines[0])).toEqual(Object.keys(want.machines[0]));
			expect({ ...got.machines[0], connected_at: "" }).toEqual({ ...want.machines[0], connected_at: "" });
			expect(got.home_id).toBe(want.home_id);
		} finally {
			ws.close();
		}
	});

	it("answers a tool that needs the daemon with a named tool error, not silence", async () => {
		const { result } = await call(newKey(), "peers");
		expect(result.isError).toBe(true);
		expect(JSON.stringify(result.content)).toContain("not served by the native relay yet");
	});
});
