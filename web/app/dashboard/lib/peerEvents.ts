// What a lifecycle event does to the agents list. A status change (busy,
// idle, online, offline) is applied to its row from the event itself; only a
// change in who is listed (an agent joining, renamed, removed, its details
// updated) reads GET /peers again, and those reads are coalesced by the page.
// Re-reading on every status change filled the daemon's tunnel queue (#865).

import type { Event, Peer } from "../types";

const STATUSES = new Set<Peer["status"]>(["online", "busy", "offline"]);

/** The status an event reports for its agent, when it reports only that. */
function statusOf(event: Event): Peer["status"] | null {
  switch (event.type) {
    case "peer_online":
      return "online";
    case "peer_offline":
      return "offline";
    case "peer_status":
    case "status_change":
      return STATUSES.has(event.status as Peer["status"]) ? (event.status as Peer["status"]) : null;
    default:
      return null;
  }
}

/** The event's agent among the rows: by its parts on another machine, else by peer_id here. */
function isRow(peer: Peer, event: Event): boolean {
  if (event.remote) return peer.readOn === event.remote.machine && peer.peer_id === event.remote.peer_id;
  return !peer.readOn && peer.peer_id === event.peer_id;
}

/** The turn the event gives, when the daemon sends it. */
function givenTurn(event: Event): Peer["turn_state"] | undefined {
  const given = (event as { turn_state?: unknown }).turn_state;
  return typeof given === "string" ? (given as Peer["turn_state"]) : undefined;
}

/** Its turn: as the event gives it, else what the status implies: busy is
 *  working; online ends a working turn (idle or awaiting input: see
 *  turnUnknown). */
function turnOf(peer: Peer, event: Event, status: Peer["status"]): Peer["turn_state"] {
  const given = givenTurn(event);
  if (given !== undefined) return given;
  if (status === "busy") return "working";
  if (status === "online" && peer.turn_state === "working") return "idle";
  return peer.turn_state;
}

/**
 * True when the event leaves the agent's turn unknown: it went online without
 * a turn_state (a daemon that does not send one), which is idle after Stop and
 * awaiting input after the idle prompt. The page then reads the list once the
 * burst settles, coalesced, for the turn only the daemon knows.
 */
export function turnUnknown(event: Event): boolean {
  return statusOf(event) === "online" && givenTurn(event) === undefined;
}

/**
 * The rows with the event's status applied to its agent, or null when the
 * event needs the list read again: it is not a status change, or it names an
 * agent not listed yet (one that just joined).
 */
export function applyPeerEvent(peers: Peer[], event: Event): Peer[] | null {
  const status = statusOf(event);
  if (!status) return null;
  const at = peers.findIndex((peer) => isRow(peer, event));
  if (at < 0) return null;
  const peer = peers[at];
  const next = [...peers];
  next[at] = { ...peer, status, turn_state: turnOf(peer, event, status), last_seen: event.timestamp };
  return next;
}
