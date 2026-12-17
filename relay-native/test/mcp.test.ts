// Lane C (MCP): the fail-closed test-auth gate, the Go relay's /mcp framing,
// and the tools as relay-tools.json pins them.
import { env, exports } from "cloudflare:workers";
import { WebStandardStreamableHTTPServerTransport } from "@modelcontextprotocol/server";
import { describe, expect, it, vi } from "vitest";
import type { Env } from "../src/env";
import { secretHash, validate } from "../src/keys";
import { type McpAuth, loopbackIssuer } from "../src/mcp/auth";
import golden from "../src/mcp/relay-tools.json";
import { mcpRoutes } from "../src/mcp/routes";
import { mcpServer } from "../src/mcp/tools";

const ISSUER = "http://127.0.0.1:8788";

function newKey(): string {
	return "rw_test_" + crypto.randomUUID().replaceAll("-", "");
}

// mcp calls /mcp with the given test-auth settings, set explicitly: the
// Worker's own env reads a local .dev.vars, which conformance/dev-vars.sh may
// have written.
function mcp(vars: Partial<Env>, body: unknown, headers: Record<string, string> = {}, method = "POST"): Promise<Response> {
	const request = new Request("http://127.0.0.1:8788/mcp", {
		method,
		headers: { "Content-Type": "application/json", Accept: "application/json, text/event-stream", ...headers },
		body: method === "POST" ? (typeof body === "string" || body instanceof ReadableStream ? body : JSON.stringify(body)) : undefined,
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
		const log = vi.spyOn(console, "error").mockImplementation(() => {});
		try {
			for (const OAUTH_ISSUER of [undefined, "https://relay.repowire.io", "https://127.0.0.1:8788"]) {
				log.mockClear();
				const r = await mcp({ MCP_TEST_AUTH: "1", OAUTH_ISSUER }, list, bearer(newKey()));
				expect(r.status, String(OAUTH_ISSUER)).toBe(500);
				expect(await r.json()).toEqual({ detail: "MCP test auth enabled on a non-local relay" });
				expect(log).toHaveBeenCalledWith(expect.stringContaining("MCP_TEST_AUTH=1 on a relay whose OAUTH_ISSUER is not an http loopback origin"));
			}
		} finally {
			log.mockRestore();
		}
	});

	it("takes a relay key as the bearer on a local issuer", async () => {
		const r = await mcp(testAuth, list, bearer(newKey()));
		expect(r.status).toBe(200);
		expect((await r.json<{ result: { tools: unknown } }>()).result.tools).toEqual(golden.tools);
	});

	// What a device key, a retired key and no key reach through /mcp.
	it("refuses a device key, a revoked key and a missing key", async () => {
		const owner = newKey();
		const tenant = (await validate(env as Env, owner))!.tenant;
		const device = newKey();
		const revoked = newKey();
		const now = Date.now() * 1e6;
		await (env as Env).RELAY_DB.batch([
			(env as Env).RELAY_DB.prepare("INSERT INTO relay_keys(key_hash,tenant_id,key_id,origin,label,created_at) VALUES(?,?,?,?,?,?)").bind(await secretHash(device), tenant, "key_mcp_phone", "device", "phone", now),
			(env as Env).RELAY_DB.prepare("INSERT INTO relay_keys(key_hash,tenant_id,key_id,origin,label,created_at,revoked_at) VALUES(?,?,?,?,?,?,?)").bind(await secretHash(revoked), tenant, "key_mcp_old", "device", "old phone", now - 1e9, now - 1e6),
		]);
		expect((await validate(env as Env, device))?.device).toBe(true); // the key is live, so the refusal is test auth's
		expect(await validate(env as Env, revoked)).toBeNull();
		for (const [name, headers] of [["device", bearer(device)], ["revoked", bearer(revoked)], ["none", {}]] as const) {
			const r = await mcp(testAuth, list, headers);
			expect(r.status, name).toBe(401);
			expect(r.headers.get("WWW-Authenticate"), name).toContain("oauth-protected-resource/mcp");
		}
		expect((await mcp(testAuth, list, bearer(owner))).status).toBe(200);
	});

	it("is off without MCP_TEST_AUTH=1: a relay key is no OAuth token, so it reaches no tool", async () => {
		for (const MCP_TEST_AUTH of [undefined, "0", "true"]) {
			const r = await mcp({ MCP_TEST_AUTH, OAUTH_ISSUER: ISSUER }, list, bearer(newKey()));
			expect(r.status, String(MCP_TEST_AUTH)).toBe(401);
			expect(r.headers.get("WWW-Authenticate"), String(MCP_TEST_AUTH)).toContain("oauth-protected-resource/mcp");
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

	it("refuses another origin and takes its own, or none", async () => {
		const key = newKey();
		const refused = await mcp(testAuth, list, { ...bearer(key), Origin: "https://evil.example" });
		expect(refused.status).toBe(403);
		expect(await refused.text()).toBe("Invalid origin\n");
		expect((await mcp(testAuth, list, { ...bearer(key), Origin: ISSUER })).status).toBe(200);
		expect((await mcp(testAuth, list, { ...bearer(key), Origin: "" })).status).toBe(200);
	});

	it("takes POST only, as the Go SDK's stateless handler does", async () => {
		for (const method of ["GET", "DELETE", "PUT"]) {
			const r = await mcp(testAuth, null, bearer(newKey()), method);
			expect(r.status, method).toBe(405);
			expect(r.headers.get("Allow")).toBe("POST");
			expect(await r.text()).toBe("Method Not Allowed\n");
		}
		// Unauthenticated, a GET is the 401 first, as in Go.
		expect((await mcp(testAuth, null, {}, "GET")).status).toBe(401);
	});

	it("refuses a JSON-RPC batch, so one POST is one call", async () => {
		const call = { jsonrpc: "2.0", method: "tools/call", params: { name: "machines", arguments: {} } };
		const batch = [1, 2, 3].map((id) => ({ ...call, id }));
		const r = await mcp(testAuth, batch, { ...bearer(newKey()), "MCP-Protocol-Version": "2025-06-18" });
		expect(r.status).toBe(400);
		expect(await r.text()).toBe("JSON-RPC batching is not supported in 2025-06-18 and later (request version: 2025-06-18)\n");
		const old = await mcp(testAuth, batch, bearer(newKey()));
		expect(old.status).toBe(400);
		expect(await old.text()).toBe("JSON-RPC batching is not supported by this relay (request version: 2025-03-26)\n");
	});

	it("sets the Go relay's OAuth headers on its answers", async () => {
		const r = await mcp(testAuth, list, bearer(newKey()));
		expect(r.headers.get("Content-Security-Policy")).toBe("default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'");
		expect(r.headers.get("Referrer-Policy")).toBe("same-origin");
		expect(r.headers.get("X-Content-Type-Options")).toBe("nosniff");
		expect(r.headers.get("Pragma")).toBe("no-cache");
	});

	it("refuses a body over 1 MiB, declared or not", async () => {
		const big = JSON.stringify({ ...list, params: { pad: "x".repeat(1 << 20) } });
		expect((await mcp(testAuth, big, bearer(newKey()))).status).toBe(413);
		// Chunked, with no Content-Length: the cap counts what arrives.
		const chunk = new TextEncoder().encode("x".repeat(64 << 10));
		let sent = 0;
		const stream = new ReadableStream<Uint8Array>({
			pull(controller) {
				if (sent++ < 20) controller.enqueue(chunk);
				else controller.close();
			},
		});
		expect((await mcp(testAuth, stream, bearer(newKey()))).status).toBe(413);
		expect(sent).toBeLessThan(20); // stopped reading past the cap
	});

	it("initializes as the Go relay does", async () => {
		const r = await mcp(testAuth, { jsonrpc: "2.0", id: 1, method: "initialize", params: { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: "t", version: "1" } } }, bearer(newKey()));
		expect(r.status).toBe(200);
		// The Go capture, except that no list advertises listChanged (#1548).
		expect((await r.json<{ result: unknown }>()).result).toEqual({ ...golden.initialize, capabilities: { ...golden.initialize.capabilities, tools: {} } });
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

	it("checks arguments as the Go relay does, with its words", async () => {
		const cases: Record<string, [string, Record<string, unknown>]> = {
			"peers extra": ["peers", { bogus: 1 }],
			"send missing": ["send", { to: "x" }],
			"wait type": ["wait", { message_id: 5 }],
		};
		for (const [key, [name, args]] of Object.entries(cases)) {
			const { result } = await call(newKey(), name, args);
			expect(result, key).toEqual(golden.calls[key as keyof typeof golden.calls]);
		}
	});

	it("answers an unknown tool with the Go relay's JSON-RPC error", async () => {
		for (const name of ["nope", "constructor", "__proto__"]) {
			const r = await mcp(testAuth, { jsonrpc: "2.0", id: 1, method: "tools/call", params: { name, arguments: {} } }, bearer(newKey()));
			const { error } = await r.json<{ error: { code: number; message: string } }>();
			expect(error.code).toBe(golden.calls["unknown tool"].code);
			expect(error.message).toBe(`unknown tool ${JSON.stringify(name)}`);
		}
	});

	it("refuses a write tool without the write scope", async () => {
		const read: McpAuth = { tenant: "t-" + crypto.randomUUID(), scopes: ["read"], sender: "relay-mcp-test" };
		const both: McpAuth = { ...read, scopes: ["read", "write"] };
		const writes: [string, Record<string, unknown>][] = [
			["send", { to: "someone", message: "hi" }],
			["reply", { message_id: "ask-1", message: "more" }],
		];
		for (const [name, args] of writes) {
			const { result } = await direct(read, name, args);
			expect(result, name).toEqual({ content: [{ type: "text", text: "missing agents:write scope; reconnect and approve messaging access" }], isError: true });
			expect(JSON.stringify((await direct(both, name, args)).result), name).not.toContain("scope");
		}
		// The read tools need only read.
		for (const name of ["peers", "wait", "inbox"]) {
			const args = name === "wait" ? { message_id: "ask-1" } : {};
			expect(JSON.stringify((await direct(read, name, args)).result), name).not.toContain("scope");
		}
	});

	it("refuses the ids a daemon's mux would clean into another route", async () => {
		const auth: McpAuth = { tenant: "t-" + crypto.randomUUID(), scopes: ["read", "write"], sender: "relay-mcp-test" };
		for (const id of [".", ".."]) {
			expect((await direct(auth, "wait", { message_id: id })).result, `wait ${id}`).toMatchObject({ isError: true, content: [{ text: "message_id is required and timeout_seconds must be 0 to 20" }] });
			expect((await direct(auth, "reply", { message_id: id, message: "x" })).result, `reply ${id}`).toMatchObject({ isError: true, content: [{ text: "message_id and a message of 1 to 64000 bytes are required" }] });
			expect((await direct(auth, "send", { to: id, message: "x" })).result, `send ${id}`).toMatchObject({ isError: true, content: [{ text: "to (a peer_id) and a message of 1 to 64000 bytes are required" }] });
		}
	});

	it("shows an internal failure as a generic tool error, and logs it", async () => {
		const log = vi.spyOn(console, "error").mockImplementation(() => {});
		try {
			const broken = { getByName: () => ({ machines: async () => { throw new Error("D1_ERROR: secret internals"); } }) };
			const auth: McpAuth = { tenant: "t", scopes: ["read"], sender: "relay-mcp-test" };
			const { result } = await direct(auth, "machines", {}, { TENANT: broken as never });
			expect(result).toEqual({ content: [{ type: "text", text: "The relay could not complete this call; try again" }], isError: true });
			expect(log).toHaveBeenCalled();
		} finally {
			log.mockRestore();
		}
	});

	it("serves schemas that use only the keywords it validates", () => {
		const allowed = new Set(["type", "properties", "required", "additionalProperties"]);
		for (const tool of golden.tools) {
			const schema = tool.inputSchema as Record<string, unknown>;
			expect(Object.keys(schema).filter((k) => !allowed.has(k)), tool.name).toEqual([]);
			expect(schema.type, tool.name).toBe("object");
			for (const [name, property] of Object.entries((schema.properties ?? {}) as Record<string, Record<string, unknown>>)) {
				expect(Object.keys(property).filter((k) => k !== "type" && k !== "description"), `${tool.name}.${name}`).toEqual([]);
				expect(["string", "boolean", "integer", "number"], `${tool.name}.${name}`).toContain(property.type);
			}
		}
	});
});

// direct calls a tool on the MCP server with a given auth, past the route.
async function direct(auth: McpAuth, name: string, args: Record<string, unknown>, vars: Partial<Env> = {}) {
	const transport = new WebStandardStreamableHTTPServerTransport({ sessionIdGenerator: undefined, enableJsonResponse: true });
	await mcpServer({ ...(env as Env), ...vars }, auth).connect(transport);
	const body = { jsonrpc: "2.0", id: 1, method: "tools/call", params: { name, arguments: args } };
	const r = await transport.handleRequest(new Request("http://127.0.0.1/mcp", { method: "POST", headers: { "Content-Type": "application/json", Accept: "application/json, text/event-stream" }, body: JSON.stringify(body) }));
	return r.json<{ result: Record<string, unknown> }>();
}
