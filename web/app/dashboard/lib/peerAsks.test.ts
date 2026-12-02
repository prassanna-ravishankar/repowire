import { describe, expect, it } from "vitest";
import { byTime, framedReplyIds, humanReplyEntries, isOpenAsk, peerInboxEntries, resolutionLabel, shownAsInboxEntry } from "./peerAsks";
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

describe("humanReplyEntries", () => {
  const ask = (id: string, extra: Partial<InboxItem> = {}): InboxItem => ({
    id, direction: "in", kind: "ask", from: "alpha", from_peer_id: "p1", text: `q ${id}`, created_at: "2025-01-01T00:00:01Z",
    read: true, replied: true, correlation_id: `ask-${id}`, ...extra,
  });
  const entries = (items: InboxItem[]) => peerInboxEntries(items, "p1");

  it("places each answered ask's reply at the time it was answered", () => {
    const got = humanReplyEntries(entries([ask("1", { reply_text: "Here", replied_at: "2025-01-01T00:00:05Z" })]), new Set());
    expect(got).toEqual([{ type: "inbox_reply", id: "reply-1", timestamp: "2025-01-01T00:00:05Z", item: expect.objectContaining({ id: "1" }) }]);
  });

  it("skips replies without text or time, notes, and answers the transcript already shows", () => {
    const items = [
      ask("1"),
      ask("2", { reply_text: "x" }),
      ask("3", { kind: "notify", reply_text: "x", replied_at: "2025-01-01T00:00:05Z" }),
      ask("4", { reply_text: "x", replied_at: "2025-01-01T00:00:05Z" }),
    ];
    expect(humanReplyEntries(entries(items), new Set(["ask-4"]))).toEqual([]);
  });
});

describe("framedReplyIds", () => {
  it("reads the asks whose delivered reply a turn carries", () => {
    const text = 'Another session: <peer-message type="notify">[ack #ask-1 from @prass] Here</peer-message>\n[declined #ask-2 from @bob] not now\n[closed #ask-3 @x: cancelled] y';
    expect(framedReplyIds(text)).toEqual(["ask-1", "ask-2"]);
    expect(framedReplyIds("no frames")).toEqual([]);
  });
});

describe("resolutionLabel (#732)", () => {
  it("names who closed it, and a closed ask is not open", () => {
    const ask = item({ kind: "ask", correlation_id: "ask-1", answerable: true });
    expect(resolutionLabel(ask)).toBeNull();
    expect(isOpenAsk(ask)).toBe(true);
    const withdrawn = { ...ask, resolution: "withdrawn" as const, resolved_by: "p1" };
    expect(resolutionLabel(withdrawn)).toBe("Withdrawn by @alice");
    expect(isOpenAsk(withdrawn)).toBe(false);
    expect(resolutionLabel({ ...withdrawn, resolved_by: "operator" })).toBe("Withdrawn by the operator");
    expect(resolutionLabel({ ...withdrawn, resolved_by: "repow-1-orch" })).toBe("Withdrawn by an orchestrator");
    expect(resolutionLabel(item({ resolution: "resolved", resolved_by: "p1" }))).toBe("Resolved by @alice");
    expect(resolutionLabel(item({ kind: "ask", resolution: "expired", resolved_by: "daemon" }))).toBe("Expired");
    expect(resolutionLabel(item({ kind: "ask", resolution: "lost", resolved_by: "daemon" }))).toBe("Lost");
    expect(resolutionLabel(item({ kind: "ask", resolution: "closed", resolved_by: "daemon" }))).toBe("Closed");
  });

  it("names a third-party closer as Conversation does, when the daemon sends the name", () => {
    const withdrawn = item({ kind: "ask", resolution: "withdrawn", resolved_by: "repow-1-orch", resolved_by_name: "orchestrator" });
    expect(resolutionLabel(withdrawn)).toBe("Withdrawn by @orchestrator");
    expect(resolutionLabel({ ...withdrawn, resolved_by_name: "operator" })).toBe("Withdrawn by the operator");
    // You, by peer id: the human peer can be renamed (human.name), so its name proves nothing.
    expect(resolutionLabel({ ...withdrawn, resolved_by: "repow-h", resolved_by_name: "prass" }, "repow-h")).toBe("Withdrawn by you");
    expect(resolutionLabel({ ...withdrawn, resolved_by: "repow-x", resolved_by_name: "human" }, "repow-h")).toBe("Withdrawn by @human");
  });
});
