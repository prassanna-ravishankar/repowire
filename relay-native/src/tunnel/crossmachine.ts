// Cross-machine requests (rfcs/cross-machine-circles.md; relayserver
// crossmachine.go). A daemon sends machine_request naming another of its
// owner's machines; the Tenant re-issues it to that machine as remote_request
// under a relay-minted id, with from_machine taken from the sending
// connection, and answers the source with machine_response. Only /remote/
// paths cross, and the relay never interprets the body.
import { encodeBody } from "../codec";
import * as proto from "../proto.gen";
import { byteLength, goMarshal } from "../wire";

// One connection's machine_requests run 16 at a time, and 64 more wait their
// turn; past that a request is refused 429 at once (Go's machineWorkers and
// machineQueue). A request's deadline starts when it runs.
export const MACHINE_WORKERS = 16;
export const MACHINE_QUEUE = 64;
// How long the target has to answer (Go: the server's tunnel timeout).
export const MACHINE_DEADLINE_MS = 30_000;

// A cross-machine answer: the status, and the body machine_response carries,
// already base64. A machine's body passes through as it came, never decoded.
export type Answer = { status: number; body: string };

export function answer(status: number, detail: string): Answer {
	return { status, body: encodeBody(new TextEncoder().encode(goMarshal({ detail }))) };
}

// passBody is a machine's answer body as machine_response carries it. Go
// decodes it and encodes it again; for anything Go's decoder accepts (padded
// standard base64, line breaks ignored) the bytes the source decodes are the
// same, so it passes through without a copy. Anything else is sent empty,
// where Go sends the bytes it decoded before the first bad character.
export function passBody(b64: string): string {
	const bare = b64.replace(/[\r\n]/g, "");
	return bare.length % 4 === 0 && /^[A-Za-z0-9+/]*={0,2}$/.test(bare) ? b64 : "";
}

// remoteRequest is the frame a machine is asked with, keys in Go's map order.
export function remoteRequest(id: string, from: string, method: string, route: string, body: string, deadline: number): string {
	return goMarshal({ body, deadline, from_machine: from, method, path: route, request_id: id, type: proto.RelayRemoteRequest });
}

// machineResponse is the frame answering a source's request id, keys in
// Go's map order. One that would not fit the source's tunnel says so instead.
export function machineResponse(id: string, a: Answer): string {
	const text = goMarshal({ body: a.body, id, status: a.status, type: proto.RelayMachineResponse });
	if (byteLength(text) <= proto.RelayFrameLimit) return text;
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
