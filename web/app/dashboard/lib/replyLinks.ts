import type { InboxItem } from "../types";
import { askTargetKey, isOpenAsk } from "./peerAsks";

/**
 * What the composer replies to. An inbox item is answered through the inbox
 * (POST /inbox/{id}/reply): an open ask is closed, anything else opens a new
 * ask that links back to the item. A turn is replied to with a normal send
 * carrying `in_reply_to`.
 */
export interface ReplyTarget {
  id: string;
  text: string;
  created_at: string;
  via: "inbox" | "turn";
  /** Sending closes the peer's ask. */
  closesAsk: boolean;
}

/** Where a reply's hint row jumps: a thread target key, and the original's words. */
export interface ReplyLink {
  key: string;
  text: string;
}

/** A turn in the thread, as far as reply links need it. */
export interface ReplyableTurn {
  session_id?: string;
  turn_id?: string;
  text?: string;
}

export function timelineKey(sessionId?: string, turnId?: string): string | null {
  if (!turnId) return null;
  return `${sessionId || "legacy"}:${turnId}`;
}

/** The thread target key of an inbox item: its ask, or the item itself. */
export function inboxTargetKey(item: InboxItem): string {
  return item.kind === "ask" && item.correlation_id ? askTargetKey(item.correlation_id) : `inbox:${item.id}`;
}

export function replyTargetFromInbox(item: InboxItem): ReplyTarget {
  return { id: item.id, text: item.text, created_at: item.created_at, via: "inbox", closesAsk: isOpenAsk(item) };
}

export function replyTargetFromTurn(turn: { turn_id: string; text: string; timestamp: string }): ReplyTarget {
  return { id: turn.turn_id, text: turn.text, created_at: turn.timestamp, via: "turn", closesAsk: false };
}

/**
 * resolveReplyRef finds what an `in_reply_to` names among what the thread
 * shows: an inbox item by id, an ask by correlation id, or a turn by id. The
 * daemon stores the reference as given (#717), so anything else (a message
 * id, or something scrolled out) has no link: null.
 */
export function resolveReplyRef(ref: string | undefined, inboxItems: InboxItem[], turns: ReplyableTurn[]): ReplyLink | null {
  if (!ref) return null;
  const item = inboxItems.find((it) => it.id === ref) ?? inboxItems.find((it) => it.kind === "ask" && it.correlation_id === ref);
  if (item) return { key: inboxTargetKey(item), text: item.text };
  for (const turn of turns) {
    if (turn.turn_id !== ref) continue;
    const key = timelineKey(turn.session_id, turn.turn_id);
    if (key) return { key, text: turn.text ?? "" };
  }
  return null;
}
