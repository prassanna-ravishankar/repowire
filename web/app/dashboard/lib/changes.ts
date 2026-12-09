// The lines each live agent's edit tools changed in its current session
// (GET /peers/changes), its subagents' included, keyed by peer id. Not git:
// an edit later undone counts both ways, a shell command's change doesn't.
// The same numbers as the app's Agents rows.

import type { Peer } from "../types";
import { fetchOn } from "./machines";

export interface SessionChanges {
  session_id: string;
  added: number;
  removed: number;
  files: number;
}

export type ChangesByPeer = Record<string, SessionChanges>;

/** Nothing to show: no edits yet. */
export function noChanges(changes?: { added: number; removed: number } | null): boolean {
  return !changes || (changes.added === 0 && changes.removed === 0);
}

/** One machine's counts: {} from a daemon before line counts (404), null when it can't say. */
export async function changesOn(apiBase: string, machine?: string): Promise<ChangesByPeer | null> {
  try {
    const res = await fetchOn(`${apiBase}/peers/changes`, machine);
    if (res.status === 404) return {};
    if (!res.ok) return null;
    const body = (await res.json()) as { changes?: ChangesByPeer };
    return body.changes ?? {};
  } catch {
    return null;
  }
}

/**
 * Home's counts, then each other machine's, one read at a time (the tunnel's
 * queue is small, #865). A machine that can't say keeps what it said last
 * for its agents.
 */
export async function changesEverywhere(apiBase: string, others: string[], peers: Peer[], last: ChangesByPeer): Promise<ChangesByPeer> {
  const next: ChangesByPeer = {};
  for (const machine of [undefined, ...others]) {
    const read = await changesOn(apiBase, machine);
    if (read) {
      Object.assign(next, read);
      continue;
    }
    for (const peer of peers) {
      if ((peer.readOn ?? undefined) === machine && last[peer.peer_id]) next[peer.peer_id] = last[peer.peer_id];
    }
  }
  return next;
}

/** "120 lines added, 34 removed", for a screen reader. */
export function changesSpoken(changes: { added: number; removed: number }): string {
  return `${changes.added} lines added, ${changes.removed} removed`;
}
