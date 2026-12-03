import type { Event, InboxItem } from "../types";
import { nameOf, type Party } from "./names";
import { isAgent } from "./machines";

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
  return item.kind === "ask" && Boolean(item.correlation_id) && !item.replied && item.answerable !== false && !item.resolution;
}

/**
 * How an item closed by someone other than the human reads (#732):
 * "Withdrawn by @x" or "Resolved by @x", with the sender's name when they
 * closed it themselves. Only the sender, the operator or an orchestrator can
 * close one, and the record names a third party by peer id only, so that
 * case reads "an orchestrator" unless the daemon sends resolved_by_name.
 * null for an item the human handled or still open.
 */
export function resolutionLabel(item: InboxItem, humanPeerId?: string, name: (party: Party) => string = (party) => nameOf(party)): string | null {
  if (!item.resolution) return null;
  const verb = { withdrawn: "Withdrawn", resolved: "Resolved", expired: "Expired", closed: "Closed", lost: "Lost" }[item.resolution] ?? "Closed";
  // The daemon's own closes name no one.
  if (item.resolved_by === "daemon") return verb;
  // Named as Conversation names a closer: "by @name", "by you", "by the operator".
  const by =
    item.resolved_by === "operator" || item.resolved_by_name === "operator"
      ? "the operator"
      : humanPeerId && item.resolved_by === humanPeerId
        ? "you"
        : !item.resolved_by || item.resolved_by === item.from_peer_id
          ? name({ name: item.from, label: item.from_label, remote: item.from_remote, peer_id: item.from_peer_id })
          : item.resolved_by_name
            ? `@${item.resolved_by_name}`
            : "an orchestrator";
  return `${verb} by ${by}`;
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
export function peerInboxEntries(items: InboxItem[], peerId: string, machine?: string): InboxThreadEntry[] {
  return items
    .filter((item) => isAgent(item.from_peer_id, item.from_remote, peerId, machine) && item.kind !== "broadcast")
    .map((item) => ({ type: "inbox_entry", id: `inbox-${item.id}`, timestamp: item.created_at, item }));
}

/** The human's answer to one of the peer's asks, placed at the time they answered. */
export interface InboxReplyEntry {
  type: "inbox_reply";
  id: string;
  timestamp: string;
  item: InboxItem;
}

/**
 * The human's answers to the peer's asks, as their own entries (the app's
 * rule: your answer sits in the thread as your message, linked to the
 * question). An answer the transcript already shows as a turn, by the ask's
 * correlation id, is left to the transcript.
 */
export function humanReplyEntries(entries: InboxThreadEntry[], shownCids: Set<string>): InboxReplyEntry[] {
  return entries
    .filter(({ item }) => item.kind === "ask" && item.reply_text && item.replied_at && !(item.correlation_id && shownCids.has(item.correlation_id)))
    .map(({ item }) => ({ type: "inbox_reply", id: `reply-${item.id}`, timestamp: item.replied_at as string, item }));
}

/**
 * The asks whose reply a runtime turn's text already carries: the daemon frames
 * a reply as `[ack #<cid> from @...]` (or `[declined #<cid> ...]`) when it
 * delivers it, and a live user turn has no provenance to read the id from.
 */
export function framedReplyIds(text: string): string[] {
  return [...text.matchAll(/\[(?:ack|declined) #(\S+?) /g)].map((m) => m[1]);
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
