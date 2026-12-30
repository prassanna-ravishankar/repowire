// Pure pieces of the cross-machine protocol as the managed machine speaks it
// (rfcs/cross-machine-circles.md, rfcs/managed-in-the-mesh.md): the reserved
// machine id, the id and circle rules the daemon applies (daemon-go/proto
// remote.go, hub/remote.go), and a run's result in the daemon's close
// vocabulary. No Durable Object API here, so every rule is a unit test.

import { MANAGED } from "./switch";

export { MANAGED };

// A remote principal as the daemon sends it: the sending peer, vouched for by
// its machine. A circle of "@human" is the owner's human (state.RemoteHumanCircle).
export interface Principal {
	peer_id: string;
	display_name: string;
	circle: string;
}

export const HUMAN_CIRCLE = "@human";

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
const digits = (s: string) => s !== "" && /^[0-9]+$/.test(s);

// sharedCircle is proto.SharedCircle: a circle that spans the owner's
// machines. Generated names (default, a tmux session's digits, window-N, a
// rex window's window-<uuid>) never leave their machine.
export function sharedCircle(circle: string): boolean {
	if (circle === "" || circle === "*" || circle === "default" || digits(circle)) return false;
	if (circle.startsWith("window-")) {
		const rest = circle.slice("window-".length);
		if (digits(rest) || UUID.test(rest)) return false;
	}
	return true;
}

// principal reads a request's from field: every part present and bounded,
// and the circle shared or the human's. Anything else is refused 403, as the
// daemon's validPrincipal refuses it.
export function principal(value: unknown): Principal | null {
	const from = value as Partial<Principal> | null;
	const text = (v: unknown): v is string => typeof v === "string" && v.length > 0 && v.length <= 200;
	if (!from || !text(from.peer_id) || !text(from.display_name) || typeof from.circle !== "string") return null;
	if (from.circle !== HUMAN_CIRCLE && !sharedCircle(from.circle)) return null;
	return { peer_id: from.peer_id, display_name: from.display_name, circle: from.circle };
}

export type Kind = "ask" | "notify";

const ID: Record<Kind, RegExp> = { ask: /^ask-(\d+)-[0-9a-f]{32}$/, notify: /^notif-(\d+)-[0-9a-f]{32}$/ };

// idTime is the creation time (unix seconds) an id carries, <kind>-<unix>-<32 hex>
// (hub/remote.go remoteIDTime), or null for a malformed id.
export function idTime(kind: Kind, id: unknown): number | null {
	const match = typeof id === "string" ? ID[kind].exec(id) : null;
	return match ? Number(match[1]) : null;
}

export const kindOf = (id: string): Kind => (id.startsWith("notif-") ? "notify" : "ask");

// A run's result as the daemon closes an ask: an answer is an ack with its
// text, anything else closes with the run's reason.
export function remoteResult(status: "done" | "unanswered", reason: string | null, text: string | null): [string, string | null] {
	if (status === "done") return text ? ["ack_with_msg", text] : ["ack", null];
	return [reason ?? "unanswered", null];
}

// framed is how a peer's text reaches a managed agent: an untrusted
// peer-message, as the daemon frames it, never bare text.
export function framed(sender: string, kind: Kind, id: string, text: string): string {
	return `<peer-message from="@${escape(sender)}" type="${kind}" correlation-id="${id}">\n${escape(text)}\n</peer-message>`;
}

function escape(text: string): string {
	return text.replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c]!);
}
