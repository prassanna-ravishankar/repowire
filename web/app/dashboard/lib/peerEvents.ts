// What a lifecycle event does to the agents list, by the rule web and iOS
// share:
// - A status event (peer_status, status_change, peer_offline, and peer_online
//   when it carries a status) patches the row it identifies: status, turn_state
//   when the event gives one (never cleared or guessed when absent), last_seen.
//   If no listed row matches, the list is read again.
// - A roster event (peer_reaped, peer_renamed, peer_updated, and peer_online
//   without a status) reads the list again.
// - Anything else (peer_contradiction, peer_not_addressable, ...) is a notice:
//   no patch, no read.
// The page coalesces the reads. Re-reading on every status change filled the
// daemon's tunnel queue (#865).

import type { Event, Peer } from "../types";

const STATUSES = new Set<Peer["status"]>(["online", "busy", "offline"]);
const ROSTER = new Set<string>(["peer_reaped", "peer_renamed", "peer_updated", "peer_online"]);

export type PeerEventEffect = { patch: Peer[] } | "read" | null;

/** The status a status event gives its agent, else null. */
function statusOf(event: Event): Peer["status"] | null {
  if (event.type === "peer_offline") return "offline";
  if (event.type !== "peer_status" && event.type !== "status_change" && event.type !== "peer_online") return null;
  return STATUSES.has(event.status as Peer["status"]) ? (event.status as Peer["status"]) : null;
}

/** The row the event identifies: by remote{} parts for another machine's, else the home row with its peer_id. */
function isRow(peer: Peer, event: Event): boolean {
  if (event.remote) return peer.readOn === event.remote.machine && peer.peer_id === event.remote.peer_id;
  return !peer.readOn && peer.peer_id === event.peer_id;
}

/** What the event does to the rows: a patch, a read of the list, or nothing. */
export function peerEventEffect(peers: Peer[], event: Event): PeerEventEffect {
  const status = statusOf(event);
  if (!status) return ROSTER.has(event.type) ? "read" : null;
  const at = peers.findIndex((peer) => isRow(peer, event));
  if (at < 0) return "read";
  const given = (event as { turn_state?: unknown }).turn_state;
  const peer = peers[at];
  const next = [...peers];
  next[at] = {
    ...peer,
    status,
    turn_state: typeof given === "string" ? (given as Peer["turn_state"]) : peer.turn_state,
    last_seen: event.timestamp,
  };
  return { patch: next };
}
