import { describe, expect, it } from "vitest";
import { byTime, peerInboxEntries, shownAsInboxEntry } from "./peerAsks";
import type { Event, InboxItem } from "../types";

const item = (opts: Partial<InboxItem>): InboxItem => ({
  id: "i1",
  direction: "in",
  kind: "notify",
  from: "alice",
  from_peer_id: "p1",
  text: "done",
  created_at: "2025-01-01T00:00:00Z",
  read: false,
  replied: false,
  ...opts,
});

describe("peerAsks", () => {
  it("keeps the peer's asks, replies and notes, not broadcasts or other peers'", () => {
    const entries = peerInboxEntries(
      [item({ id: "a", kind: "ask" }), item({ id: "b", kind: "broadcast" }), item({ id: "c", from_peer_id: "p2" }), item({ id: "d", kind: "answer" })],
      "p1",
    );
    expect(entries.map((e) => e.item.id)).toEqual(["a", "d"]);
  });

  it("matches a live note by text and a live ask by correlation id", () => {
    const entries = peerInboxEntries([item({ id: "n" }), item({ id: "a", kind: "ask", correlation_id: "ask-1", text: "q" })], "p1");
    const ev = (opts: Partial<Event>): Event => ({ id: "e", timestamp: "t", from_peer_id: "p1", ...opts }) as Event;
    expect(shownAsInboxEntry(ev({ type: "notification", text: " done " }), entries)).toBe(true);
    expect(shownAsInboxEntry(ev({ type: "ask", correlation_id: "ask-1", text: "other" }), entries)).toBe(true);
    expect(shownAsInboxEntry(ev({ type: "ask", correlation_id: "ask-2" }), entries)).toBe(false);
    expect(shownAsInboxEntry(ev({ type: "notification", text: "done", from_peer_id: "p2" }), entries)).toBe(false);
  });

  it("orders by instant across ISO forms", () => {
    const a = { timestamp: "2025-01-01T00:00:00.500Z" };
    const b = { timestamp: "2025-01-01T00:00:01Z" };
    expect([b, a].sort(byTime)).toEqual([a, b]);
  });
});
