import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ConversationView, newestOpenAsk, type ConversationFocus } from "./ConversationView";
import type { ConvItem, OpenAsk } from "../lib/conversation";

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

const HUMAN = { peer_id: "repow-default-h", name: "human", role: "human" };
const ORCH = { peer_id: "repow-1-orch", name: "orchestrator", role: "orchestrator" };
const ALPHA = { peer_id: "repow-1-alpha", name: "alpha", role: "agent" };

const ASK: ConvItem = {
  id: "inb-ask",
  source: "inbox",
  kind: "ask",
  type: "message",
  peer: ALPHA.peer_id,
  peer_name: "alpha",
  from: ALPHA,
  to: HUMAN,
  excerpt: "merge #12?",
  created_at: "2026-12-02T03:00:00Z",
  unread: true,
  state: "open",
  correlation_id: "ask-12",
};

const MINE: ConvItem = {
  id: "inb-mine",
  source: "inbox",
  kind: "message",
  type: "message",
  peer: ORCH.peer_id,
  peer_name: "orchestrator",
  from: HUMAN,
  to: ORCH,
  excerpt: "status?",
  created_at: "2026-12-02T02:59:00Z",
};

const OPEN: OpenAsk = { id: "inb-ask", peer: ALPHA.peer_id, peer_name: "alpha", correlation_id: "ask-12", excerpt: "merge #12?", created_at: ASK.created_at };

const ROWS = {
  conversations: [
    { peer: "*", display_name: "Every agent", unread_count: 1, open_asks_count: 1 },
    { peer: ORCH.peer_id, display_name: "orchestrator", role: "orchestrator", online: true, unread_count: 0, open_asks_count: 0 },
    { peer: ALPHA.peer_id, display_name: "alpha", role: "agent", online: true, unread_count: 1, open_asks_count: 1 },
  ],
};

type Call = { url: string; init?: RequestInit };

/** fetch stub: the projection's reads, and the send recorded. around= misses with not_in_zoom unless aroundHit. */
function stubFetch({ items = [MINE, ASK], openAsks = [OPEN], aroundHit = true }: { items?: ConvItem[]; openAsks?: OpenAsk[]; aroundHit?: boolean } = {}) {
  const calls: Call[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init?: RequestInit) => {
      calls.push({ url, init });
      if (url.startsWith("/conversations")) return jsonResponse(ROWS);
      if (url.startsWith("/conversation?")) {
        const q = new URLSearchParams(url.split("?")[1]);
        if (q.get("around") && !aroundHit) return jsonResponse({ detail: "not here", code: "not_in_zoom" }, 404);
        return jsonResponse({ peer: q.get("peer"), zoom: q.get("zoom"), items, older: null, newer: null, open_asks: openAsks });
      }
      if (url === "/conversation" && init?.method === "POST") return jsonResponse({ ok: true, id: "inb-new", peer: ORCH.peer_id, duplicate: false });
      return jsonResponse({ ok: true });
    }),
  );
  return calls;
}

function view(props: Partial<{ focus: ConversationFocus | null; onNeedsYou: () => void; onMarkRead: (id: string) => void }> = {}) {
  return render(
    <ConversationView apiBase="" signal={0} focus={props.focus ?? null} onNeedsYou={props.onNeedsYou ?? (() => {})} onMarkRead={props.onMarkRead ?? (() => {})} />,
  );
}

/** The thread shows text (the Replying-to chip may repeat it). */
async function inThread(text: string) {
  return within(await screen.findByTestId("conversation-thread")).findByText(text);
}

const reads = (calls: Call[]) => calls.filter((c) => c.url.startsWith("/conversation?")).map((c) => new URLSearchParams(c.url.split("?")[1]));
const posts = (calls: Call[]) => calls.filter((c) => c.init?.method === "POST" && c.url === "/conversation").map((c) => JSON.parse(String(c.init?.body)));

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("ConversationView", () => {
  it("opens on Every agent at Direct, with the pill and the picker's counts", async () => {
    const calls = stubFetch();
    const onNeedsYou = vi.fn();
    view({ onNeedsYou });
    expect(await inThread("merge #12?")).toBeTruthy();
    const first = reads(calls)[0];
    expect(first.get("peer")).toBe("*");
    expect(first.get("zoom")).toBe("direct");
    fireEvent.click(screen.getByTestId("needs-you-pill"));
    expect(onNeedsYou).toHaveBeenCalled();
    expect(screen.getByTestId("talking-to").textContent).toContain("Every agent");
    fireEvent.click(screen.getByTestId("talking-to"));
    const options = await screen.findAllByRole("option");
    expect(options[0].textContent).toContain("Every agent");
    expect(options[2].textContent).toContain("alpha");
    expect(options[2].textContent).toContain("? 1");
  });

  it("marks shown unread items read, never the human's own", async () => {
    stubFetch();
    const onMarkRead = vi.fn();
    view({ onMarkRead });
    await inThread("merge #12?");
    expect(onMarkRead).toHaveBeenCalledWith("inb-ask");
    expect(onMarkRead).not.toHaveBeenCalledWith("inb-mine");
  });

  it("sends from Every agent with no to, answering the open ask until it is dismissed", async () => {
    const calls = stubFetch();
    view();
    await inThread("merge #12?");
    expect(screen.getByTestId("replying-to").textContent).toContain("merge #12?");
    const box = screen.getByLabelText("Message Orchestrator");
    fireEvent.change(box, { target: { value: "yes" } });
    fireEvent.keyDown(box, { key: "Enter" });
    await waitFor(() => expect(posts(calls)).toHaveLength(1));
    expect(posts(calls)[0]).toMatchObject({ text: "yes", in_reply_to: "inb-ask", surface: "dashboard" });
    expect(posts(calls)[0].to).toBeUndefined();
    expect(posts(calls)[0].idempotency_key).toBeTruthy();

    fireEvent.click(screen.getByLabelText("Send as a new message instead"));
    fireEvent.change(box, { target: { value: "new topic" } });
    fireEvent.keyDown(box, { key: "Enter" });
    await waitFor(() => expect(posts(calls)).toHaveLength(2));
    expect(posts(calls)[1].in_reply_to).toBeUndefined();
  });

  it("talks to the picked peer, and is read-only at All with type toggles", async () => {
    const calls = stubFetch({ openAsks: [] });
    view();
    await inThread("merge #12?");
    fireEvent.click(screen.getByTestId("talking-to"));
    fireEvent.click((await screen.findAllByRole("option"))[2]);
    await waitFor(() => expect(reads(calls).some((q) => q.get("peer") === ALPHA.peer_id)).toBe(true));
    const box = await screen.findByLabelText("Message alpha");
    fireEvent.change(box, { target: { value: "hi" } });
    fireEvent.click(screen.getByLabelText("Send"));
    await waitFor(() => expect(posts(calls)).toHaveLength(1));
    expect(posts(calls)[0]).toMatchObject({ text: "hi", to: ALPHA.peer_id });

    fireEvent.click(screen.getByRole("radio", { name: "All" }));
    await waitFor(() => expect(reads(calls).some((q) => q.get("zoom") === "all")).toBe(true));
    expect(screen.queryByLabelText("Message alpha")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Delivery" }));
    await waitFor(() => expect(reads(calls).some((q) => q.get("types") === "delivery")).toBe(true));
  });

  it("an explicit Reply goes to the item's own peer", async () => {
    const calls = stubFetch({ openAsks: [] });
    view();
    await inThread("merge #12?");
    fireEvent.click(screen.getByRole("button", { name: /reply/i }));
    fireEvent.change(screen.getByLabelText("Message Orchestrator"), { target: { value: "on it" } });
    fireEvent.click(screen.getByLabelText("Send"));
    await waitFor(() => expect(posts(calls)).toHaveLength(1));
    expect(posts(calls)[0]).toMatchObject({ in_reply_to: "inb-ask" });
    expect(posts(calls)[0].to).toBeUndefined();
  });

  it("opens a focus around its item, and falls back to the newest page when it is not at this zoom", async () => {
    let calls = stubFetch();
    const { unmount } = view({ focus: { id: "inb-ask", seq: 1 } });
    await inThread("merge #12?");
    expect(reads(calls)[0].get("around")).toBe("inb-ask");
    unmount();
    vi.unstubAllGlobals();

    calls = stubFetch({ aroundHit: false });
    view({ focus: { id: "inb-gone", seq: 1 } });
    expect(await inThread("merge #12?")).toBeTruthy();
    const q = reads(calls);
    expect(q[0].get("around")).toBe("inb-gone");
    expect(q[1].get("around")).toBeNull();
  });
});

describe("newestOpenAsk", () => {
  const older: OpenAsk = { ...OPEN, id: "inb-old", created_at: "2026-12-01T00:00:00Z", peer: ORCH.peer_id };
  it("is the newest in view: any peer at Every agent, else that peer's", () => {
    expect(newestOpenAsk([older, OPEN], "*")?.id).toBe("inb-ask");
    expect(newestOpenAsk([older, OPEN], ORCH.peer_id)?.id).toBe("inb-old");
    expect(newestOpenAsk([older], ALPHA.peer_id)).toBeNull();
  });
});
