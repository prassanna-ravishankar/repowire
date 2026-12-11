// Cross-machine requests (rfcs/cross-machine-circles.md; relayserver
// crossmachine.go). A daemon sends machine_request naming another of its
// owner's machines; the Tenant re-issues it to that machine as remote_request
// under a relay-minted id, with from_machine taken from the sending
// connection, and answers the source with machine_response. Only /remote/
// paths cross, and the relay never interprets the body.
import { encodeBody } from "../codec";
import * as proto from "../proto.gen";
import { goMarshal } from "../wire";

// The most machine_requests one connection may have in flight: Go's worker
// pool and queue together (machineWorkers 16 + machineQueue 64).
export const MACHINE_INFLIGHT = 80;
// How long the target has to answer (Go: the server's tunnel timeout).
export const MACHINE_DEADLINE_MS = 30_000;

// A cross-machine answer: the status and body machine_response carries.
export type Answer = { status: number; body: Uint8Array };

export function answer(status: number, detail: string): Answer {
	return { status, body: new TextEncoder().encode(goMarshal({ detail })) };
}

// machineResponse is the frame answering a source's request id, keys in
// Go's map order. One that would not fit the source's tunnel says so instead.
export function machineResponse(id: string, a: Answer): string {
	const text = goMarshal({ body: encodeBody(a.body), id, status: a.status, type: proto.RelayMachineResponse });
	if (text.length <= proto.RelayFrameLimit) return text;
	return machineResponse(id, answer(502, "the machine's answer is larger than the tunnel carries"));
}

// remotePath accepts only a clean, unescaped path under /remote/: no
// escapes, query or fragment, and nothing path.Clean would change (empty,
// "." or ".." segments, or a trailing slash).
export function remotePath(route: string): boolean {
	if (!route.startsWith("/remote/") || /[%?#\\]/.test(route)) return false;
	return route
		.slice(1)
		.split("/")
		.every((segment) => segment !== "" && segment !== "." && segment !== "..");
}

// stringValue is Go's stringValue for a frame field: a string as it is,
// nothing as "", anything else in its printed form.
export function stringValue(value: unknown): string {
	if (value === undefined || value === null) return "";
	return typeof value === "string" ? value : String(value);
}
