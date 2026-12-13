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
