// Lane C (MCP): the daemon tools against a scripted daemon. The Go relay
// replays the same script (relayserver TestRelayMCPScript) and wrote the
// golden: what reached the daemon, and what each tool returned. Native must
// match both, byte for byte.
import { WebStandardStreamableHTTPServerTransport } from "@modelcontextprotocol/server";
import { env } from "cloudflare:workers";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import type { Env } from "../src/env";
import type { McpAuth } from "../src/mcp/auth";
import { goMarshal } from "../src/wire";
import { mcpServer } from "../src/mcp/tools";
import { type Daemon, type Owner, dial, owner } from "./daemon";
import golden from "./fixtures/mcp-script.golden.json";
import script from "./fixtures/mcp-script.json";

type Answer = { status: number; body: unknown };
type Scenario = { name: string; tool: string; args: Record<string, unknown>; daemon: Record<string, Answer> };

const SENDER = /relay-mcp-[A-Za-z0-9_-]+/g;

let o: Owner;
let desk: Daemon;
let current: Scenario | undefined;
let seen: Record<string, unknown>[] = [];
let running = true;

// serve answers desk's tunnelled requests from the current scenario, and
// records each as the Go test does.
async function serve(): Promise<void> {
	let next = 0;
	while (running) {
		const frame = desk.frames.slice(next).find((f) => f.type === "http_request");
		if (!frame) {
			await scheduler.wait(2);
			continue;
		}
		next = desk.frames.indexOf(frame) + 1;
		const body = frame.body ? new TextDecoder().decode(Uint8Array.from(atob(frame.body as string), (c) => c.charCodeAt(0))) : "";
		const query = frame.query_string ? `?${frame.query_string}` : "";
		const key = `${frame.method} ${frame.path}${query}`.replace(SENDER, "SENDER");
		const got: Record<string, unknown> = { body: body.replace(SENDER, "SENDER"), request: key };
		const timeout = (frame.headers as Record<string, string> | undefined)?.["X-Repowire-Timeout"];
		if (timeout !== undefined) got.timeout = timeout;
		seen.push(got);
		const answer = current?.daemon[key] ?? { status: 599, body: { detail: "unscripted" } };
		const out = btoa(String.fromCharCode(...new TextEncoder().encode(goMarshal(answer.body)))); // as the Go test's json.Marshal
		desk.ws.send(JSON.stringify({ type: "http_response", request_id: frame.request_id, status: answer.status, headers: { "Content-Type": "application/json" }, body: out }));
	}
}

async function call(auth: McpAuth, name: string, args: Record<string, unknown>) {
	const transport = new WebStandardStreamableHTTPServerTransport({ sessionIdGenerator: undefined, enableJsonResponse: true });
	await mcpServer(env as Env, auth).connect(transport);
	const body = { jsonrpc: "2.0", id: 1, method: "tools/call", params: { name, arguments: args } };
	const r = await transport.handleRequest(
		new Request("http://127.0.0.1/mcp", { method: "POST", headers: { "Content-Type": "application/json", Accept: "application/json, text/event-stream" }, body: JSON.stringify(body) }),
	);
	return r.json<{ result: unknown }>();
}

let served: Promise<void>;

beforeAll(async () => {
	o = await owner();
	await dial(o, "laptop", "i-laptop"); // online, never answers: with desk, two machines and no home
	desk = await dial(o, "desk", "i-desk");
	served = serve();
});

afterAll(async () => {
	running = false;
	await served;
});

describe("daemon tools, as the Go relay runs them", () => {
	const scenarios = (script as unknown as { scenarios: Scenario[] }).scenarios;

	it("covers the same scenarios as the golden", () => {
		expect(golden.map((g) => g.name)).toEqual(scenarios.map((s) => s.name));
	});

	for (const [i, scenario] of scenarios.entries()) {
		it(scenario.name, async () => {
			current = scenario;
			seen = [];
			const auth: McpAuth = { tenant: o.tenant, scopes: ["read", "write"], sender: "relay-mcp-native" };
			const { result } = await call(auth, scenario.tool, scenario.args);
			const want = golden[i];
			expect(seen, "what reached the daemon").toEqual(want.requests);
			expect(result, "what the tool returned").toEqual(want.result);
			// The text a model reads is compared as a string above, so its key
			// order (Go sorts a map's) is pinned too. The envelope around it is
			// compared as values: the golden is re-marshalled through Go maps.
		});
	}
});

// One connection across the directory rehearsal. Exercise the real MCP and
// tunnel handlers against a synthetic peer, without a model or a live daemon.
it("discovers a reviewer, follows up, then reads the answer without resending", async () => {
	const auth: McpAuth = { tenant: o.tenant, scopes: ["read", "write"], sender: "relay-mcp-demo" };
	const peer = "repow-1-aa";
	const answer = "checkout_timeout";
	const ok = (body: unknown) => ({ status: 200, body });
	const thread = { correlation_id: "ask-1", to_peer: peer, text: "Review the sample report" };
	current = { name: "review", tool: "", args: {}, daemon: {
		"GET /peers?listed=true&status=online": ok({ peers: [{ peer_id: peer, display_name: "demo-reviewer", status: "online", addressable: true }] }),
		["GET /peers/" + peer]: ok({ peer_id: peer }),
		"GET /health": ok({ capabilities: { ask_pull_delivery: true, asker_follow_up: true, ask_answered_listing: true } }),
		"POST /ask": ok({ correlation_id: thread.correlation_id }),
		"POST /reply": ok({ outcome: "added", sent: { to: peer, state: "delivered" } }),
		"POST /asks/ask-1/wait": ok({ ...thread, status: "resolved", reply: answer }),
		"GET /asks/pending?direction=outbound&include=answered&peer_id=SENDER": ok({ asks: [{ ...thread, status: "answered", reply_preview: answer }] }),
	} };
	seen = [];
	const run = async (tool: string, args: Record<string, unknown> = {}) => {
		const { result } = await call(auth, tool, tool === "machines" ? {} : { machine: "desk", ...args });
		return (result as { structuredContent: Record<string, unknown> }).structuredContent;
	};
	expect((await run("machines")).machines).toContainEqual(expect.objectContaining({ id: "desk" }));
	expect((await run("peers")).peers).toContainEqual(expect.objectContaining({ peer_id: peer }));
	const { message_id, status } = await run("send", { to: peer, message: thread.text, expect_reply: true });
	expect(status).toBe("pending");
	expect(await run("reply", { message_id, message: "Only the failing test name" })).toMatchObject({ outcome: "added", delivery_state: "delivered" });
	expect((await run("wait", { message_id })).reply).toBe(answer);
	expect((await run("inbox")).threads).toContainEqual(expect.objectContaining({ message_id, reply_preview: answer }));
	expect((await run("wait", { message_id })).reply).toBe(answer);
	expect(seen.filter((r) => r.request === "POST /ask")).toHaveLength(1);
});
