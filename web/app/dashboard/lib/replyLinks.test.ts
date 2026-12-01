import { describe, expect, it } from "vitest";
import { inboxTargetKey, replyTargetFromInbox, resolveReplyRef } from "./replyLinks";
import type { InboxItem } from "../types";

const item = (opts: Partial<InboxItem>): InboxItem => ({
  id: "inb-1",
  direction: "in",
  kind: "notify",
  from: "alice",
  from_peer_id: "p1",
  text: "build is green",
  created_at: "2026-12-01T00:00:00Z",
  read: false,
  replied: false,
  ...opts,
});

describe("replyLinks", () => {
  it("keys an ask by its correlation id and anything else by its item id", () => {
    expect(inboxTargetKey(item({ kind: "ask", correlation_id: "ask-1" }))).toBe("ask:ask-1");
    expect(inboxTargetKey(item({}))).toBe("inbox:inb-1");
  });

  it("resolves an inbox item, an ask and a turn, and nothing else", () => {
    const items = [item({}), item({ id: "inb-2", kind: "ask", correlation_id: "ask-9", text: "ship it?" })];
    const turns = [{ session_id: "s1", turn_id: "t1", text: "done, see PR" }];
    expect(resolveReplyRef("inb-1", items, turns)).toEqual({ key: "inbox:inb-1", text: "build is green" });
    expect(resolveReplyRef("ask-9", items, turns)).toEqual({ key: "ask:ask-9", text: "ship it?" });
    expect(resolveReplyRef("t1", items, turns)).toEqual({ key: "s1:t1", text: "done, see PR" });
    expect(resolveReplyRef("msg-404", items, turns)).toBeNull();
    expect(resolveReplyRef(undefined, items, turns)).toBeNull();
  });

  it("closes an ask only when it is still open", () => {
    expect(replyTargetFromInbox(item({ kind: "ask", correlation_id: "ask-1", answerable: true })).closesAsk).toBe(true);
    expect(replyTargetFromInbox(item({ kind: "ask", correlation_id: "ask-1", answerable: false, replied: true })).closesAsk).toBe(false);
    expect(replyTargetFromInbox(item({})).closesAsk).toBe(false);
  });
});
