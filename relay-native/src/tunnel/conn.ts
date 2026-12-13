import { goMarshal } from "../wire";
import type { Hello } from "./machines";

// goFrame is a frame as the Go relay writes it: every frame there is a
// map[string]any (its headers a map[string]string), and json.Marshal sorts a
// map's keys, nested maps' too. So the Tenant's frames go out sorted, however
// they were built. (Bodies are not frames: a struct keeps its field order.)
export function goFrame(frame: Record<string, unknown>): string {
	return goMarshal(sortKeys(frame));
}

function sortKeys(value: unknown): unknown {
	if (value === null || typeof value !== "object" || Array.isArray(value)) return value;
	const out: Record<string, unknown> = {};
	for (const key of Object.keys(value).sort()) out[key] = sortKeys((value as Record<string, unknown>)[key]);
	return out;
}

// A daemon's connection as the Tenant keeps it: the attachment on its socket,
// so it survives hibernation (relayserver daemonConn).
export interface Conn {
	id: string; // this connection, so a reconnect under the same daemon id is told apart
	daemon: string; // daemon_id
	install: string; // the daemon's install id ("" from a daemon too old to send it)
	connectedAt: number; // epoch ms
	keyHash: string; // sha256 of the key it dialled with, for endKey
	// Whether that key had a registry row at dial time, so the sweep reads it
	// (Tenant.swept). Absent on a socket accepted before it was kept: swept.
	recorded?: boolean;
	hello?: Hello; // what it said in machine_hello; absent from a daemon too old to say
}

// Headers the Worker sets on every request it forwards to the Tenant,
// replacing any a caller sent, and the Tenant drops before a daemon sees the
// request: the key's hash, when the key stops working (epoch ms, for a key
// in its rotation overlap), and "1" when the key has a registry row.
export const RELAY_KEY_HASH = "X-Relay-Key-Hash";
export const RELAY_KEY_ENDS = "X-Relay-Key-Ends";
export const RELAY_KEY_RECORDED = "X-Relay-Key-Recorded";

// keyTag is the socket tag endKey finds a key's sockets by.
export function keyTag(keyHash: string): string {
	return "key:" + keyHash;
}

// sameMachine reports whether a new connection may replace an existing one
// under the same id: the same install reconnecting, or a daemon too old to
// say which install it is (relayserver sameMachine).
export function sameMachine(existing: string, incoming: string): boolean {
	return existing === "" || incoming === "" || existing === incoming;
}
