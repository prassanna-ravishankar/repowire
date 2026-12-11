// An MCP tool's calls to the user's daemon, as relayserver makes them
// (mcpDaemonCall, mcpMachine, validID, validateMessage, needCapability): one
// fixed request through Tenant.request, the machine it reached, and the
// daemon's JSON, with Go's refusals in Go's words.
import type { Env } from "../env";
import { encodeQuery } from "../tunnel/query";
import type { McpAuth } from "./auth";

// A tool's refusal, shown to the model as the tool's error text.
export class ToolError extends Error {}

export type Json = Record<string, unknown>;

export interface DaemonCall {
	method: "GET" | "POST";
	path: string; // built from PathEscape'd parts
	query?: [string, string][];
	body?: unknown; // marshalled as Go does: absent is null
	waitSeconds?: number; // the daemon is asked to wait this long
}

// daemonCall is mcpDaemonCall, after mcpMachine: the machine named, else
// home, else the only one online. A relay refusal (no such machine, or
// several and no home) is mcpMachine's error; a daemon answer outside 2xx is
// daemonStatusError's.
export async function daemonCall(env: Env, auth: McpAuth, machine: string | undefined, call: DaemonCall): Promise<{ machine: string; data: Json }> {
	const query = new Map<string, string[]>();
	for (const [k, v] of call.query ?? []) query.set(bytes(k), [...(query.get(bytes(k)) ?? []), bytes(v)]);
	const answer = await env.TENANT.getByName(auth.tenant).request(
		machine ?? "",
		call.method,
		call.path,
		encodeQuery(query),
		JSON.stringify(call.body ?? null),
		(call.waitSeconds ?? 0) * 1000,
	);
	// request() answers the daemon's response and the machine that gave it;
	// with no machine named, no home and several online, the online ids; any
	// other refusal (the machine named or home is not connected) as the
	// relay's answer.
	if ("machineRequired" in answer) {
		const ids = answer.machineRequired;
		throw new ToolError(`name a machine: no home machine is set and ${ids.length} are online (${ids.join(", ")})`);
	}
	if (answer instanceof Response) throw new ToolError(machineRefusal(await answer.text()));
	const { machine: served, response } = answer;
	const text = await response.text();
	if (response.status < 200 || response.status >= 300) {
		throw new DaemonStatusError(response.status, text.trim());
	}
	try {
		const data = JSON.parse(text);
		if (data === null || typeof data !== "object" || Array.isArray(data)) throw new Error("not an object");
		return { machine: served, data };
	} catch (error) {
		throw new ToolError(`invalid daemon response: ${(error as Error).message}`);
	}
}

// DaemonStatusError is a daemon answer other than 2xx; validateMessage reads
// its status.
export class DaemonStatusError extends ToolError {
	constructor(
		readonly status: number,
		body: string,
	) {
		super(`daemon request returned HTTP ${status}: ${body}. Delivery may be uncertain after a timeout; do not automatically resend`);
	}
}

// machineRefusal is mcpMachine's error for the relay's refusal of a
// machine: its detail, then where to look.
function machineRefusal(text: string): string {
	let body: { detail?: string } = {};
	try {
		body = JSON.parse(text);
	} catch {}
	const detail = typeof body.detail === "string" ? body.detail : "machine unavailable";
	return `${detail.replace(/\.$/, "")}. Call machines to see which are online`;
}

// validID is a peer or message id fit to put in a daemon path. Go counts
// bytes.
export function validID(id: unknown): id is string {
	return typeof id === "string" && id !== "" && bytes(id).length <= 256 && !/[/?#%\\]/.test(id);
}

// validMessage is 1 to 64000 bytes, not only blanks (Go's TrimSpace).
export function validMessage(message: unknown): message is string {
	return typeof message === "string" && goTrimSpace(message) !== "" && bytes(message).length <= 64000;
}

// validateMessage: the recipient exists on that machine under exactly that
// peer_id (a display name would reach whoever holds it now).
export async function validateMessage(env: Env, auth: McpAuth, machine: string | undefined, to: unknown, message: unknown): Promise<string> {
	if (!validMessage(message) || !validID(to)) {
		throw new ToolError("to (a peer_id) and a message of 1 to 64000 bytes are required");
	}
	let peer: { machine: string; data: Json };
	try {
		peer = await daemonCall(env, auth, machine, { method: "GET", path: "/peers/" + pathEscape(to) });
	} catch (error) {
		if (error instanceof DaemonStatusError && error.status === 404) {
			throw new ToolError(`no agent ${goQuote(to)} on machine ${await machineOf(env, auth, machine)}: use the exact peer_id from peers; nothing was sent`);
		}
		throw error;
	}
	if (peer.data.peer_id !== to) throw new ToolError("use the exact peer_id from peers, not a display name");
	return peer.machine;
}

// machineOf is the machine a call reached, for an error raised before a
// result could say: a cheap health call, as the next call would make.
async function machineOf(env: Env, auth: McpAuth, machine: string | undefined): Promise<string> {
	return (await daemonCall(env, auth, machine, { method: "GET", path: "/health" })).machine;
}

// hasCapability reads the daemon's advertised capabilities from /health.
export async function hasCapability(env: Env, auth: McpAuth, machine: string | undefined, capability: string): Promise<{ machine: string; has: boolean }> {
	const { machine: served, data } = await daemonCall(env, auth, machine, { method: "GET", path: "/health" });
	const caps = data.capabilities as Json | undefined;
	return { machine: served, has: caps?.[capability] === true };
}

// needCapability refuses, saying why, when the daemon lacks capability.
export async function needCapability(env: Env, auth: McpAuth, machine: string | undefined, capability: string, why: string): Promise<void> {
	const { machine: served, has } = await hasCapability(env, auth, machine, capability);
	if (!has) throw new ToolError(`update Repowire on machine ${served}: ${why}`);
}

// bytes is a string's UTF-8, one char per byte, as tunnel/query.ts and Go's
// escapers count and encode.
function bytes(s: string): string {
	return String.fromCharCode(...new TextEncoder().encode(s));
}

// pathEscape is url.PathEscape: unreserved bytes and $&+:=@ stay, every other
// byte is %XX in upper case.
export function pathEscape(s: string): string {
	let out = "";
	for (const c of bytes(s)) {
		out += /[A-Za-z0-9\-_.~$&+:=@]/.test(c) ? c : "%" + c.charCodeAt(0).toString(16).toUpperCase().padStart(2, "0");
	}
	return out;
}

// goQuote is %q of a string, close enough for the printable ids validID lets
// through.
function goQuote(s: string): string {
	return JSON.stringify(s);
}

// goTrimSpace trims Unicode white space, as strings.TrimSpace does.
function goTrimSpace(s: string): string {
	return s.replace(/^[\s\u0085]+|[\s\u0085]+$/gu, "");
}
