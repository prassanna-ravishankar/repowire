// The relay's MCP server: initialize and tools/list are the Go relay's own
// answers (relay-tools.json, captured from it by relayserver's
// TestRelayMCPGolden), and each tool's result is framed as the Go SDK frames
// it: the value as structuredContent and as its JSON text, or an error as
// isError text.
import { ProtocolError, ProtocolErrorCode, Server } from "@modelcontextprotocol/server";
import type { Env } from "../env";
import type { HomeView } from "../tunnel/machines";
import { goMarshal } from "../wire";
import { type McpAuth, type McpScope, SCOPE_NAMES } from "./auth";
import golden from "./relay-tools.json";

type ToolResult = { content: { type: "text"; text: string }[]; structuredContent?: unknown; isError?: true };
type Tool = (env: Env, auth: McpAuth, args: Record<string, unknown>) => Promise<unknown>;

// A tool's refusal, shown to the model as the tool's error text.
class ToolError extends Error {}

const TOOLS: Record<string, { scope: McpScope; run: Tool }> = {
	machines: { scope: "read", run: machines },
	peers: { scope: "read", run: notWired },
	send: { scope: "write", run: notWired },
	wait: { scope: "read", run: notWired },
	inbox: { scope: "read", run: notWired },
	reply: { scope: "write", run: notWired },
};

// The low-level Server, not McpServer: the tool list is the Go relay's,
// served as captured rather than rebuilt from schemas, so it stays byte for
// byte (the SDK keeps Server for such advanced uses).
// mcpServer is one request's server (the transport is stateless, as the Go
// relay's is), bound to that request's auth.
export function mcpServer(env: Env, auth: McpAuth): Server {
	const init = golden.initialize;
	const server = new Server(init.serverInfo, { capabilities: init.capabilities, instructions: init.instructions });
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

// toolRow is proto.MachineToolRow: daemon_id plus the descriptor's tool keys.
// A Go map marshals with its keys sorted, so the row is built sorted.
function toolRow(descriptor: Record<string, unknown>): Record<string, unknown> {
	const row: Record<string, unknown> = { daemon_id: descriptor.id };
	for (const key of golden.machine_tool_keys) {
		if (key in descriptor) row[key] = descriptor[key];
	}
	return Object.fromEntries(Object.entries(row).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)));
}

// notWired answers for a tool that needs the daemon, until lane A's
// Tenant.request seam lands: loud, and named.
async function notWired(): Promise<never> {
	throw new ToolError("this tool is not served by the native relay yet (it needs the Tenant request seam)");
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
