import type { Hello } from "./machines";

// A daemon's connection as the Tenant keeps it: the attachment on its socket,
// so it survives hibernation (relayserver daemonConn).
export interface Conn {
	id: string; // this connection, so a reconnect under the same daemon id is told apart
	daemon: string; // daemon_id
	install: string; // the daemon's install id ("" from a daemon too old to send it)
	connectedAt: number; // epoch ms
	keyHash: string; // sha256 of the key it dialled with, for endKey
	tenant: string; // its owner, the tenant id
	hello?: Hello; // what it said in machine_hello; absent from a daemon too old to say
}

// Headers the Worker sets on every request it forwards to the Tenant,
// replacing any a caller sent, and the Tenant drops before a daemon sees the
// request: the tenant, the key's hash, and when the key stops working (epoch
// ms, for a key in its rotation overlap).
export const RELAY_TENANT = "X-Relay-Tenant";
export const RELAY_KEY_HASH = "X-Relay-Key-Hash";
export const RELAY_KEY_ENDS = "X-Relay-Key-Ends";
// RELAY_SHARE names the share link a keyless request comes through (lane B
// builds those requests itself); it is never a key use, so endKey ignores it.
export const RELAY_SHARE = "X-Relay-Share";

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
