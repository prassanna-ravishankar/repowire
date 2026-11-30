import type { Event, InboxItem } from "../types";

/** An inbox item from the viewed peer, placed in its thread at the time it was sent. */
export interface InboxThreadEntry {
  type: "inbox_entry";
  id: string;
  timestamp: string;
  item: InboxItem;
}

/**
 * An ask the human can still answer: replying closes it. The daemon's
 * `answerable` is false once the ask closed any other way (Deny through
 * /answer, a timeout, another surface), which `replied` does not record.
 */
export function isOpenAsk(item: InboxItem): boolean {
  return item.kind === "ask" && Boolean(item.correlation_id) && !item.replied && item.answerable !== false;
}

/** A tool-permission request: Deny, or one of its allow options. */
export function isApproval(item: InboxItem): boolean {
  return item.question?.scope === "tool_permission";
}

/** The thread key an ask is found by, so the banner can jump to it. */
export function askTargetKey(correlationId: string): string {
  return `ask:${correlationId}`;
}

/**
 * The peer's asks, replies and notes to the human, as thread entries (the
 * app's rule: what an agent sends you sits in its own thread). Broadcasts stay
 * in the Inbox.
 */
export function peerInboxEntries(items: InboxItem[], peerId: string): InboxThreadEntry[] {
  return items
    .filter((item) => item.from_peer_id === peerId && item.kind !== "broadcast")
    .map((item) => ({ type: "inbox_entry", id: `inbox-${item.id}`, timestamp: item.created_at, item }));
}

/**
 * Whether a live mesh event is the same message as one of the inbox entries,
 * so the thread shows it once, as the inbox entry: an ask or a reply by its
 * correlation id, a note by its text.
 */
export function shownAsInboxEntry(event: Event, entries: InboxThreadEntry[]): boolean {
  if (event.type !== "ask" && event.type !== "notification" && event.type !== "response") return false;
  return entries.some(({ item }) =>
    event.from_peer_id === item.from_peer_id &&
    (event.correlation_id && item.correlation_id
      ? event.correlation_id === item.correlation_id && (event.type === "ask") === (item.kind === "ask")
      : (!event.to || !item.to || event.to === item.to) && (event.text ?? "").trim() === item.text.trim()),
  );
}

/** Orders by instant, so ISO strings with and without fractions compare right. */
export function byTime(a: { timestamp: string }, b: { timestamp: string }): number {
  const ta = Date.parse(a.timestamp);
  const tb = Date.parse(b.timestamp);
  if (Number.isNaN(ta) || Number.isNaN(tb) || ta === tb) return a.timestamp.localeCompare(b.timestamp);
  return ta - tb;
}
