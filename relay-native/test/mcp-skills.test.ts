// /mcp's skills (src/mcp/skills.ts): served to 2026-07-28 clients through
// the MCP Skills extension, while 2025-era clients get the Go relay's /mcp
// unchanged. Requests are shaped as the v2 client SDK sends them.
import { env } from "cloudflare:workers";
import { describe, expect, it } from "vitest";
import type { Env } from "../src/env";
import golden from "../src/mcp/relay-tools.json";
import { mcpRoutes } from "../src/mcp/routes";

const ISSUER = "http://127.0.0.1:8788";
const MODERN = "2026-07-28";
const FILES = import.meta.glob("../src/mcp/skills/*/SKILL.md", { query: "?raw", import: "default", eager: true }) as Record<string, string>;
const SKILLS = Object.fromEntries(Object.entries(FILES).map(([path, text]) => [path.split("/").at(-2)!, text]));

const bearer = { Authorization: `Bearer rw_test_${crypto.randomUUID().replaceAll("-", "")}` };

async function post(message: Record<string, unknown>, headers: Record<string, string> = {}): Promise<Response> {
	const request = new Request(`${ISSUER}/mcp`, {
		method: "POST",
		headers: { "Content-Type": "application/json", Accept: "application/json, text/event-stream", ...bearer, ...headers },
		body: JSON.stringify(message),
	});
	return mcpRoutes[0].handle(request, { ...(env as Env), MCP_TEST_AUTH: "1", OAUTH_ISSUER: ISSUER }, new URL(request.url));
}

// modern is one 2026-07-28 request: the protocol headers and the _meta envelope.
async function modern(method: string, params: Record<string, unknown> = {}): Promise<{ result?: Record<string, any>; error?: { code: number } }> {
	const _meta = {
		"io.modelcontextprotocol/protocolVersion": MODERN,
		"io.modelcontextprotocol/clientInfo": { name: "test", version: "1.0.0" },
		"io.modelcontextprotocol/clientCapabilities": {},
	};
	// The client names a read's resource, or a call's tool, in Mcp-Name too, and the server checks the two agree.
	const named = method === "resources/read" ? params.uri : method === "tools/call" ? params.name : undefined;
	const name: Record<string, string> = named === undefined ? {} : { "Mcp-Name": String(named) };
	const r = await post({ jsonrpc: "2.0", id: 1, method, params: { ...params, _meta } }, { "MCP-Protocol-Version": MODERN, "Mcp-Method": method, ...name });
	expect(r.status, method).toBe(200);
	return r.json();
}

async function sha256(text: string): Promise<string> {
	const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(text));
	return "sha256:" + [...new Uint8Array(digest)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

describe("the skill files", () => {
	it("are the four relay skills, each named for its folder, needing no plugin", () => {
		expect(Object.keys(SKILLS).sort()).toEqual(["cross-agent-plan", "cross-agent-review", "delegate", "talk-to-agents"]);
		for (const [name, text] of Object.entries(SKILLS)) {
			const front = text.match(/^---\n([\s\S]*?)\n---\n/)?.[1] ?? "";
			expect(front, name).toMatch(new RegExp(`^name: ${name}$`, "m"));
			expect(front, name).toMatch(/^description: .{20,1024}$/m);
			expect(text, name).not.toMatch(/\/plugin|marketplace|remote MCP/i);
		}
	});
});

describe("2026-07-28 clients", () => {
	it("discover the skills extension beside the relay's tools", async () => {
		const { result } = await modern("server/discover");
		expect(result!.supportedVersions).toContain(MODERN);
		// No list advertises listChanged: the relay sends no list_changed (#1548).
		expect(result!.capabilities.tools).toEqual({ listChanged: false });
		expect(result!.capabilities.resources).toEqual({ listChanged: false });
		expect(result!.capabilities.extensions).toHaveProperty(["io.modelcontextprotocol/skills"]);
		expect((await modern("tools/list")).result!.tools).toEqual(golden.tools);
	});

	it("list each skill with its frontmatter and the digest and size of its one file", async () => {
		const { result } = await modern("skills/list");
		expect(result!.resultType).toBe("complete");
		expect([result!.ttlMs, result!.cacheScope]).toEqual([300_000, "public"]);
		expect(result!.skills.map((s: { frontmatter: { name: string } }) => s.frontmatter.name)).toEqual(Object.keys(SKILLS).sort());
		for (const skill of result!.skills) {
			const name = skill.frontmatter.name;
			const text = SKILLS[name];
			expect(skill.uri).toBe(`skill://${name}/SKILL.md`);
			expect(text).toContain(`description: ${skill.frontmatter.description}\n`);
			expect(skill.resources).toEqual([{ uri: skill.uri, digest: await sha256(text), size: new TextEncoder().encode(text).length }]);
		}
	});

	it("read a skill's SKILL.md as its file's text, and get one by URI", async () => {
		const uri = "skill://talk-to-agents/SKILL.md";
		const read = await modern("resources/read", { uri });
		expect(read.result!.contents).toEqual([expect.objectContaining({ uri, mimeType: "text/markdown", text: SKILLS["talk-to-agents"] })]);
		expect((await modern("skills/get", { uri })).result!.skill.uri).toBe(uri);
		expect((await modern("skills/get", { uri: "skill://no-such-skill/SKILL.md" })).error?.code).toBe(-32602);
	});
});

describe("2026-07-28 tools and streams", () => {
	it("call a tool through the relay's own handler", async () => {
		const { result } = await modern("tools/call", { name: "machines", arguments: {} });
		expect(result!.structuredContent).toMatchObject({ machines: [] });
		const unknown = await modern("tools/call", { name: "no_such_tool", arguments: {} });
		expect(unknown.error?.code).toBe(-32602);
	});

	it("are refused a subscription stream: the relay holds no request open", async () => {
		const r = await post(
			{ jsonrpc: "2.0", id: 7, method: "subscriptions/listen", params: { _meta: { "io.modelcontextprotocol/protocolVersion": MODERN, "io.modelcontextprotocol/clientInfo": { name: "test", version: "1.0.0" }, "io.modelcontextprotocol/clientCapabilities": {} } } },
			{ "MCP-Protocol-Version": MODERN, "Mcp-Method": "subscriptions/listen" },
		);
		expect(r.headers.get("Content-Type")).toContain("application/json");
		expect(await r.json()).toMatchObject({ id: 7, error: { code: -32601 } });
	});
});

describe("2025-era clients", () => {
	it("get the Go relay's initialize, with no skills or resources", async () => {
		const r = await post({ jsonrpc: "2.0", id: 1, method: "initialize", params: { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: "test", version: "1.0.0" } } });
		expect(r.status).toBe(200);
		expect(r.headers.get("Content-Type")).toContain("application/json");
		const { result } = await r.json<{ result: { capabilities: unknown; serverInfo: unknown } }>();
		expect(result.capabilities).toEqual({ ...golden.initialize.capabilities, tools: {} });
		expect(result.serverInfo).toEqual(golden.initialize.serverInfo);
	});
});
