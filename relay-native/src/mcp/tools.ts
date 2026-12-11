// The relay's MCP server: initialize and tools/list are the Go relay's own
// answers (relay-tools.json, captured from it by relayserver's
// TestRelayMCPGolden), and each tool's result is framed as the Go SDK frames
// it: the value as structuredContent and as its JSON text, or an error as
// isError text.
import { Server } from "@modelcontextprotocol/server";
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
		const tool = TOOLS[name];
		if (!tool) throw new Error(`unknown tool ${JSON.stringify(name)}`);
		return (await call(env, auth, tool, args)) as never;
	});
	return server;
}

async function call(env: Env, auth: McpAuth, tool: { scope: McpScope; run: Tool }, args: Record<string, unknown>): Promise<ToolResult> {
	try {
		if (!auth.scopes.includes(tool.scope)) {
			throw new ToolError(`missing ${SCOPE_NAMES[tool.scope]} scope; reconnect and approve messaging access`);
		}
		const value = await tool.run(env, auth, args);
		return { content: [{ type: "text", text: goMarshal(value) }], structuredContent: value };
	} catch (error) {
		if (!(error instanceof ToolError)) throw error;
		return { content: [{ type: "text", text: error.message }], isError: true };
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
