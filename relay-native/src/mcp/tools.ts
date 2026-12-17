// The relay's MCP server: initialize and tools/list are the Go relay's own
// answers (relay-tools.json, captured from it by relayserver's
// TestRelayMCPGolden), and each tool's result is framed as the Go SDK frames
// it: the value as structuredContent and as its JSON text, or an error as
// isError text.
import { McpServer, ProtocolError, ProtocolErrorCode, Server } from "@modelcontextprotocol/server";
import type { SkillCatalog } from "@modelcontextprotocol/server/ext/skills";
import type { Env } from "../env";
import type { HomeView } from "../tunnel/machines";
import { goMarshal } from "../wire";
import { type McpAuth, type McpScope, SCOPE_NAMES } from "./auth";
import { type Json, ToolError, daemonCall, hasCapability, needCapability, pathEscape, validID, validMessage, validateMessage } from "./daemon";
import golden from "./relay-tools.json";

type ToolResult = { content: { type: "text"; text: string }[]; structuredContent?: unknown; isError?: true };
type Tool = (env: Env, auth: McpAuth, args: Record<string, unknown>) => Promise<unknown>;


const TOOLS: Record<string, { scope: McpScope; run: Tool }> = {
	machines: { scope: "read", run: machines },
	peers: { scope: "read", run: peers },
	send: { scope: "write", run: send },
	wait: { scope: "read", run: wait },
	inbox: { scope: "read", run: inbox },
	reply: { scope: "write", run: reply },
};

// No list_changed ever leaves this relay (it refuses subscriptions/listen and
// has no stale-tool answer), so it advertises listChanged for no list; the
// daemon keeps tools.listChanged because its stale-tool answer sends one inline
// (daemon-go/hub/mcp_stale.go). Deliberately unlike the Go capture (#1548).
const CAPABILITIES = { ...golden.initialize.capabilities, tools: {} };

// The low-level Server, not McpServer: the tool list is the Go relay's,
// served as captured rather than rebuilt from schemas, so it stays byte for
// byte (the SDK keeps Server for such advanced uses).
// mcpServer is one request's server (the transport is stateless, as the Go
// relay's is), bound to that request's auth.
export function mcpServer(env: Env, auth: McpAuth): Server {
	const init = golden.initialize;
	return withTools(new Server(init.serverInfo, { capabilities: CAPABILITIES, instructions: init.instructions }), env, auth);
}

// modernServer serves the 2026-07-28 revision (createMcpHandler, routes.ts):
// the same tools on the same low-level handlers, plus the relay's skills,
// which need that revision. An McpServer only because the Skills extension
// attaches to one; no tool is registered through it.
export function modernServer(env: Env, auth: McpAuth, skills: SkillCatalog): McpServer {
	const init = golden.initialize;
	// Set explicitly: McpServer defaults both lists' listChanged to true.
	const capabilities = { ...CAPABILITIES, tools: { listChanged: false }, resources: { listChanged: false } };
	const mcp = new McpServer(init.serverInfo, { capabilities, instructions: init.instructions });
	withTools(mcp.server, env, auth);
	skills.attach(mcp);
	return mcp;
}

function withTools(server: Server, env: Env, auth: McpAuth): Server {
	server.setRequestHandler("tools/list", async () => ({ tools: golden.tools }) as never);
	server.setRequestHandler("tools/call", async (request) => {
		const { name, arguments: args = {} } = request.params;
		const tool = Object.hasOwn(TOOLS, name) ? TOOLS[name] : undefined;
		const schema = SCHEMAS.get(name);
		// The Go SDK's callTool: an unknown tool is a JSON-RPC error.
		if (!tool || !schema) throw new ProtocolError(ProtocolErrorCode.InvalidParams, `unknown tool ${JSON.stringify(name)}`);
		return (await call(env, auth, tool, schema, args)) as never;
	});
	return server;
}

// call is the Go SDK's tool handler around relayserver's: arguments checked
// against the tool's input schema, then the grant's scope, then the tool. A
// refusal is the tool's error text; any other failure is logged and shown as
// a generic error, never its internals.
async function call(env: Env, auth: McpAuth, tool: { scope: McpScope; run: Tool }, schema: InputSchema, args: Record<string, unknown>): Promise<ToolResult> {
	try {
		const invalid = validateArguments(schema, args);
		if (invalid) throw new ToolError(`validating "arguments": validating root: ${invalid}`);
		if (!auth.scopes.includes(tool.scope)) {
			throw new ToolError(`missing ${SCOPE_NAMES[tool.scope]} scope; reconnect and approve messaging access`);
		}
		const value = await tool.run(env, auth, args);
		return { content: [{ type: "text", text: goMarshal(value) }], structuredContent: value };
	} catch (error) {
		if (error instanceof ToolError) return { content: [{ type: "text", text: error.message }], isError: true };
		console.error("mcp: tool failed", error);
		return { content: [{ type: "text", text: "The relay could not complete this call; try again" }], isError: true };
	}
}

// machines is relayserver mcpMachines: the tenant's online machines as tool
// rows (proto.MachineToolRow), then the home view.
async function machines(env: Env, auth: McpAuth): Promise<unknown> {
	const view = (await env.TENANT.getByName(auth.tenant).machines()) as { machines: Record<string, unknown>[] } & HomeView;
	const { machines: descriptors, ...home } = view;
	return { machines: descriptors.map(toolRow), ...home };
}

// toolRow is proto.MachineToolRow: the descriptor's tool keys.
// A Go map marshals with its keys sorted, so the row is built sorted.
function toolRow(descriptor: Record<string, unknown>): Record<string, unknown> {
	const row: Record<string, unknown> = {};
	for (const key of golden.machine_tool_keys) {
		if (key in descriptor) row[key] = descriptor[key];
	}
	return Object.fromEntries(Object.entries(row).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)));
}

// The daemon tools, as relayserver registerRelayMCP writes them. Each
// result is a Go map, so it marshals with its keys sorted, nested ones too
// (goSorted).

type Args = Record<string, unknown>;
const str = (v: unknown): string | undefined => (typeof v === "string" ? v : undefined);

// peers is mcpPeers: the online, listed agents on a machine, each with the
// fields a model needs to pick one, project lifted from metadata.
async function peers(env: Env, auth: McpAuth, a: Args): Promise<unknown> {
	const query: [string, string][] = [["listed", "true"], ["status", "online"]];
	if (str(a.circle)) query.push(["circle", str(a.circle)!]);
	const { machine, data } = await daemonCall(env, auth, str(a.machine), { method: "GET", path: "/peers", query });
	const rows = [];
	for (const p of Array.isArray(data.peers) ? data.peers : []) {
		if (!p || typeof p !== "object" || Array.isArray(p)) continue;
		const row: Json = {};
		for (const k of PEER_KEYS) if (Object.hasOwn(p, k)) row[k] = p[k];
		const metadata = p.metadata;
		if (metadata && typeof metadata === "object" && !Array.isArray(metadata) && Object.hasOwn(metadata, "project")) row.project = metadata.project;
		rows.push(row);
	}
	return goSorted({ machine, peers: rows });
}

const PEER_KEYS = ["peer_id", "display_name", "circle", "backend", "status", "description", "model", "path", "addressable", "source", "turn_state"];

// send is mcpAsk (expect_reply) or mcpNotify: a checked recipient, then a
// tracked ask from this connection, or a one-way note.
async function send(env: Env, auth: McpAuth, a: Args): Promise<unknown> {
	if (!validMessage(a.message) || !validID(a.to)) {
		throw new ToolError("to (a peer_id) and a message of 1 to 64000 bytes are required");
	}
	const to = a.to as string;
	const machine = await validateMessage(env, auth, str(a.machine), to, a.message);
	if (a.expect_reply === true) {
		await needCapability(env, auth, machine, "ask_pull_delivery", "it does not support pull-delivery asks; no task was sent");
		const { data } = await daemonCall(env, auth, machine, { method: "POST", path: "/ask", body: { from_peer: auth.sender, reply_delivery: "pull", text: a.message, to_peer: to } });
		const id = data.correlation_id;
		if (typeof id !== "string" || id === "") throw new ToolError("daemon returned no message ID; delivery may have happened, so do not automatically resend");
		return goSorted({ machine, to, message_id: id, status: "pending" });
	}
	const { data } = await daemonCall(env, auth, machine, { method: "POST", path: "/notify", body: { from_peer: auth.sender, text: a.message, to_peer: to } });
	const out: Json = { machine, to };
	for (const k of ["delivery_id", "delivery_state", "delivered", "queued"]) out[k] = data[k] ?? null;
	return goSorted(out);
}

// wait is mcpWait: the reply to an ask this connection opened, waiting up to
// timeout_seconds. A zero wait goes as a tenth of a second: a daemon from
// before #1017 blocks on zero until the tunnel gives up.
async function wait(env: Env, auth: McpAuth, a: Args): Promise<unknown> {
	const seconds = typeof a.timeout_seconds === "number" ? a.timeout_seconds : 0;
	if (seconds < 0 || seconds > 20 || !validID(a.message_id)) {
		throw new ToolError("message_id is required and timeout_seconds must be 0 to 20");
	}
	const id = a.message_id as string;
	const { machine, data } = await daemonCall(env, auth, str(a.machine), {
		method: "POST",
		path: `/asks/${pathEscape(id)}/wait`,
		body: { peer_id: auth.sender, timeout_seconds: Math.max(seconds, 0.1) },
		waitSeconds: seconds,
	});
	delete data.correlation_id;
	return goSorted({ ...data, machine, message_id: id });
}

// inbox is mcpThreads: this connection's threads on a machine, open first,
// then (a daemon with ask_answered_listing) the answered and closed ones.
async function inbox(env: Env, auth: McpAuth, a: Args): Promise<unknown> {
	const { machine, has: answered } = await hasCapability(env, auth, str(a.machine), "ask_answered_listing");
	const query: [string, string][] = [["direction", "outbound"], ["peer_id", auth.sender]];
	if (answered) query.push(["include", "answered"]);
	const { data } = await daemonCall(env, auth, machine, { method: "GET", path: "/asks/pending", query });
	const threads = [];
	for (const ask of Array.isArray(data.asks) ? data.asks : []) {
		if (!ask || typeof ask !== "object" || Array.isArray(ask)) continue;
		const thread: Json = { message_id: ask.correlation_id ?? null, to: ask.to_peer ?? null, message: ask.text ?? null, created_at: ask.created_at ?? null, status: "pending" };
		if (ask.status === "answered" || ask.status === "closed") {
			thread.status = ask.status;
			for (const k of ["close_reason", "responder", "reply_preview"]) {
				if (typeof ask[k] === "string" && ask[k] !== "") thread[k] = ask[k];
			}
		}
		threads.push(thread);
	}
	const out: Json = { machine, threads };
	if (data.truncated === true) out.truncated = true;
	if (!answered) out.note = "This machine's Repowire lists open threads only; update it to also list answered ones.";
	return goSorted(out);
}

// reply adds a follow-up to a thread this connection started.
async function reply(env: Env, auth: McpAuth, a: Args): Promise<unknown> {
	if (!validID(a.message_id) || !validMessage(a.message)) {
		throw new ToolError("message_id and a message of 1 to 64000 bytes are required");
	}
	await needCapability(env, auth, str(a.machine), "asker_follow_up", "it cannot add to a thread from a remote app; nothing was sent");
	const { machine, data } = await daemonCall(env, auth, str(a.machine), { method: "POST", path: "/reply", body: { from_peer: auth.sender, message: a.message, message_id: a.message_id } });
	const out: Json = { machine, message_id: a.message_id, outcome: data.outcome ?? null };
	const sent = data.sent;
	if (sent && typeof sent === "object" && !Array.isArray(sent)) {
		out.to = (sent as Json).to ?? null;
		out.delivery_state = (sent as Json).state ?? null;
	}
	return goSorted(out);
}

// Arguments are checked before any call, so a call with bad arguments and
// no reachable machine reports the arguments; Go resolves the machine first
// (mcpCall) and reports that. Only the order of two refusals differs.

// goSorted is a Go map marshalled: keys sorted, at every depth.
function goSorted(value: unknown): unknown {
	if (Array.isArray(value)) return value.map(goSorted);
	if (value && typeof value === "object") {
		return Object.fromEntries(
			Object.keys(value)
				.sort((a, b) => (a < b ? -1 : a > b ? 1 : 0))
				.map((k) => [k, goSorted((value as Json)[k])]),
		);
	}
	return value;
}

// The tools' input schemas use only these keywords (a test pins it), so this
// is all the validation they need. It is the Go SDK's (jsonschema-go), with
// its messages: each present property's type, then additional properties,
// then required. (With several failures Go's order varies: it ranges over
// maps. Here it is fixed.)
interface InputSchema {
	type: "object";
	properties?: Record<string, { type: string; description?: string }>;
	required?: string[];
	additionalProperties?: boolean;
}

const SCHEMAS = new Map(golden.tools.map((t) => [t.name, t.inputSchema as InputSchema]));

export function validateArguments(schema: InputSchema, args: Record<string, unknown>): string | null {
	const properties = schema.properties ?? {};
	for (const [name, property] of Object.entries(properties)) {
		if (!Object.hasOwn(args, name)) continue;
		const got = jsonType(args[name]);
		const ok = got === property.type || (property.type === "number" && got === "integer");
		if (!ok) return `validating /properties/${name}: type: ${goValue(args[name])} has type ${JSON.stringify(got)}, want ${JSON.stringify(property.type)}`;
	}
	if (schema.additionalProperties === false) {
		const extra = Object.keys(args).filter((name) => !Object.hasOwn(properties, name));
		if (extra.length) return `unexpected additional properties ${goStrings(extra)}`;
	}
	const missing = (schema.required ?? []).filter((name) => !Object.hasOwn(args, name));
	if (missing.length) return `required: missing properties: ${goStrings(missing)}`;
	return null;
}

// jsonType is jsonschema-go's name for a JSON value's type.
function jsonType(value: unknown): string {
	if (value === null) return "null";
	if (Array.isArray(value)) return "array";
	if (typeof value === "number") return Number.isInteger(value) ? "integer" : "number";
	return typeof value; // string, boolean, object
}

// goValue is Go's %v of a decoded JSON scalar; compound values, which no
// message here needs exactly, show as JSON.
function goValue(value: unknown): string {
	if (value === null) return "<nil>";
	if (typeof value === "string" || typeof value === "boolean" || typeof value === "number") return String(value);
	return JSON.stringify(value);
}

// goStrings is Go's %q of a []string: ["a" "b"].
function goStrings(names: string[]): string {
	return "[" + names.map((n) => JSON.stringify(n)).join(" ") + "]";
}
