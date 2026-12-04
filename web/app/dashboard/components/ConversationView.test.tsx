import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ConversationView, INITIAL_TALK, newestOpenAsk, talkAt, type TalkState } from "./ConversationView";
import { useConversations, type ConvItem, type OpenAsk } from "../lib/conversation";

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
  unread: true,
};

const OPEN: OpenAsk = { id: "inb-ask", peer: ALPHA.peer_id, peer_name: "alpha", correlation_id: "ask-12", excerpt: "merge #12?", created_at: ASK.created_at };
const NEWER: OpenAsk = { id: "inb-drop", peer: ALPHA.peer_id, peer_name: "alpha", correlation_id: "ask-13", excerpt: "drop the staging DB?", created_at: "2026-12-02T03:05:00Z" };

const ROWS = {
  conversations: [
    { peer: "*", display_name: "Every agent", unread_count: 1, open_asks_count: 1 },
    { peer: ORCH.peer_id, display_name: "orchestrator", role: "orchestrator", online: true, unread_count: 0, open_asks_count: 0 },
    { peer: ALPHA.peer_id, display_name: "alpha", role: "agent", online: true, unread_count: 1, open_asks_count: 1 },
  ],
};

type Call = { url: string; init?: RequestInit };

/** The daemon as the stub answers it; tests change it between reloads. */
interface Daemon {
  items: ConvItem[];
  openAsks: OpenAsk[];
  aroundHit: boolean;
  /** The page before items (a `before=` read), when there is one. */
  olderItems?: ConvItem[];
}

function stubFetch(daemon: Partial<Daemon> = {}) {
  const state: Daemon = { items: [MINE, ASK], openAsks: [OPEN], aroundHit: true, ...daemon };
  const calls: Call[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init?: RequestInit) => {
      calls.push({ url, init });
      if (url.startsWith("/conversations")) return jsonResponse(ROWS);
      if (url.startsWith("/conversation?")) {
        const q = new URLSearchParams(url.split("?")[1]);
        if (q.get("around") && !state.aroundHit) return jsonResponse({ detail: "not here", code: "not_in_zoom" }, 404);
        if (q.get("before")) return jsonResponse({ items: state.olderItems ?? [], older: null, newer: null, open_asks: state.openAsks });
        const older = state.olderItems?.length ? "c1" : null;
        return jsonResponse({ peer: q.get("peer"), zoom: q.get("zoom"), items: state.items, older, newer: null, open_asks: state.openAsks });
      }
      if (url === "/conversation" && init?.method === "POST") return jsonResponse({ ok: true, id: "inb-new", peer: ORCH.peer_id, duplicate: false });
      return jsonResponse({ ok: true });
    }),
  );
  return { calls, state };
}

/** IntersectionObserver that reports every observed row as on screen. */
class SeeAll {
  constructor(private cb: IntersectionObserverCallback) {}
  observe(el: Element) {
    this.cb([{ isIntersecting: true, target: el } as IntersectionObserverEntry], this as unknown as IntersectionObserver);
  }
  disconnect() {}
  unobserve() {}
  takeRecords() {
    return [];
  }
}

let latestTalk: TalkState = INITIAL_TALK;
let bump: () => void = () => {};
let jump: (id: string) => void = () => {};

function Harness({
  initial = INITIAL_TALK,
  onNeedsYou = () => {},
  onMarkRead = () => {},
  agents = [],
}: {
  initial?: TalkState;
  onNeedsYou?: () => void;
  onMarkRead?: (id: string) => void;
  agents?: { peer_id: string; name: string; to: string | null }[];
}) {
  const [talk, setTalk] = useState<TalkState>(initial);
  const [signal, setSignal] = useState(0);
  const { rows } = useConversations("", signal);
  latestTalk = talk;
  bump = () => setSignal((n) => n + 1);
  jump = (id) => setTalk((prev) => talkAt(prev, id));
  return <ConversationView rows={rows} apiBase="" signal={signal} talk={talk} onTalk={setTalk} onNeedsYou={onNeedsYou} onMarkRead={onMarkRead} agents={agents} />;
}

/** The thread shows text (the Replying-to chip may repeat it). */
async function inThread(text: string) {
  return within(await screen.findByTestId("conversation-thread")).findByText(text);
}

const reads = (calls: Call[]) => calls.filter((c) => c.url.startsWith("/conversation?")).map((c) => new URLSearchParams(c.url.split("?")[1]));
const posts = (calls: Call[]) => calls.filter((c) => c.init?.method === "POST" && c.url === "/conversation").map((c) => JSON.parse(String(c.init?.body)));
const alphaView: TalkState = { ...INITIAL_TALK, peer: ALPHA.peer_id };

beforeEach(() => {
  latestTalk = INITIAL_TALK;
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("ConversationView", () => {
  it("opens on Every agent at Direct, with the pill and the picker's counts", async () => {
    const { calls } = stubFetch();
    const onNeedsYou = vi.fn();
    render(<Harness onNeedsYou={onNeedsYou} />);
    expect(await inThread("merge #12?")).toBeTruthy();
    const first = reads(calls)[0];
    expect(first.get("peer")).toBe("*");
    expect(first.get("zoom")).toBe("direct");
    fireEvent.click(screen.getByTestId("needs-you-pill"));
    expect(onNeedsYou).toHaveBeenCalled();
    expect(screen.getByTestId("talking-to").textContent).toContain("Every agent");
    // No badge on the picker: the pill is the needs-you count.
    expect(screen.getByTestId("talking-to").textContent).not.toMatch(/\d/);
    fireEvent.click(screen.getByTestId("talking-to"));
    const options = await screen.findAllByRole("option");
    expect(options[0].textContent).toContain("Every agent");
    expect(options[2].textContent).toContain("alpha");
    expect(options[2].textContent).toContain("? 1");
  });

  it("marks an item read only once it has been on screen, never the human's own", async () => {
    stubFetch();
    const onMarkRead = vi.fn();
    const first = render(<Harness onMarkRead={onMarkRead} />);
    await inThread("merge #12?");
    expect(onMarkRead).not.toHaveBeenCalled(); // no IntersectionObserver: nothing is seen
    first.unmount();

    vi.stubGlobal("IntersectionObserver", SeeAll);
    render(<Harness onMarkRead={onMarkRead} />);
    await waitFor(() => expect(onMarkRead).toHaveBeenCalledWith("inb-ask"));
    expect(onMarkRead).toHaveBeenCalledTimes(1);
    expect(onMarkRead).not.toHaveBeenCalledWith("inb-mine");
  });

  it("in Every agent a new message goes to the orchestrator, never answering an ask on its own", async () => {
    const { calls } = stubFetch();
    render(<Harness />);
    await inThread("merge #12?");
    expect(screen.queryByTestId("replying-to")).toBeNull();
    const box = screen.getByLabelText("Message the orchestrator");
    fireEvent.change(box, { target: { value: "status?" } });
    fireEvent.keyDown(box, { key: "Enter" });
    await waitFor(() => expect(posts(calls)).toHaveLength(1));
    expect(posts(calls)[0]).toMatchObject({ text: "status?", surface: "dashboard" });
    expect(posts(calls)[0].to).toBeUndefined();
    expect(posts(calls)[0].in_reply_to).toBeUndefined();
    expect(posts(calls)[0].idempotency_key).toBeTruthy();
  });

  it("in an agent's view the chip answers the ask shown when typing began, even if a newer one arrives", async () => {
    const { calls, state } = stubFetch();
    render(<Harness initial={alphaView} />);
    await inThread("merge #12?");
    expect(screen.getByTestId("replying-to").textContent).toContain("merge #12?");
    // The chip's ask is one of the agent's questions: Reply to <name>, as the app.
    const box = screen.getByLabelText("Reply to alpha");
    fireEvent.change(box, { target: { value: "yes" } });

    state.openAsks = [OPEN, NEWER];
    act(() => bump());
    await waitFor(() => expect(reads(calls).length).toBeGreaterThan(1));
    expect(screen.getByTestId("replying-to").textContent).toContain("merge #12?");
    fireEvent.keyDown(box, { key: "Enter" });
    await waitFor(() => expect(posts(calls)).toHaveLength(1));
    expect(posts(calls)[0]).toMatchObject({ text: "yes", in_reply_to: "inb-ask" });
    expect(posts(calls)[0].to).toBeUndefined();
  });

  it("dismissing the chip while typing sends a new message to the agent", async () => {
    const { calls } = stubFetch();
    render(<Harness initial={alphaView} />);
    await inThread("merge #12?");
    const box = screen.getByLabelText("Reply to alpha");
    fireEvent.change(box, { target: { value: "new topic" } });
    fireEvent.click(screen.getByLabelText("Send as a new message instead"));
    expect(screen.queryByTestId("replying-to")).toBeNull();
    // A new message again: Message <name>.
    expect(box).toHaveAttribute("placeholder", "Message alpha");
    fireEvent.click(screen.getByLabelText("Send"));
    await waitFor(() => expect(posts(calls)).toHaveLength(1));
    expect(posts(calls)[0]).toMatchObject({ text: "new topic", to: ALPHA.peer_id });
    expect(posts(calls)[0].in_reply_to).toBeUndefined();
  });

  it("Reply on a message, not a question: the composer reads Reply, as the app", async () => {
    const NOTE: ConvItem = { ...ASK, id: "inb-note", kind: "message", state: undefined, correlation_id: undefined, unread: false, excerpt: "build is green", text: "build is green" };
    stubFetch({ items: [NOTE], openAsks: [] });
    render(<Harness initial={alphaView} />);
    expect(await screen.findByLabelText("Message alpha")).toBeInTheDocument();
    fireEvent.click(await screen.findByRole("button", { name: /reply to alpha/i }));
    expect(screen.getByLabelText("Reply")).toHaveAttribute("placeholder", "Reply");
  });

  it("a Direct item's text is the whole body, as markdown; no show all unless the daemon cut it", async () => {
    const NOTE: ConvItem = { ...ASK, id: "inb-long", kind: "message", state: undefined, correlation_id: undefined, unread: false, excerpt: "Status: all green…", text: "Status: **all green**\n\n- api\n- web" };
    const { calls } = stubFetch({ items: [NOTE], openAsks: [] });
    render(<Harness />);
    const strong = await within(await screen.findByTestId("conversation-thread")).findByText("all green");
    expect(strong.tagName).toBe("STRONG");
    const bubble = strong.closest("[data-testid=message-body]")!;
    expect(bubble.querySelectorAll("li")).toHaveLength(2);
    expect(screen.queryByText("show all")).toBeNull();
    expect(calls.some((c) => c.url.startsWith("/inbox/"))).toBe(false);
  });

  it("text cut at 8 KB: shows it, and show all reads the whole item", async () => {
    const CUT: ConvItem = { ...ASK, id: "inb-cut", kind: "message", state: undefined, correlation_id: undefined, unread: false, excerpt: "first part…", text: "first part of a long body", text_cut: true };
    stubFetch({ items: [CUT], openAsks: [] });
    const base = globalThis.fetch as (url: string, init?: RequestInit) => Promise<Response>;
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) =>
      url === "/inbox/inb-cut" ? jsonResponse({ text: "first part of a long body, and **the rest**" }) : base(url, init)));
    render(<Harness />);
    expect(await inThread("first part of a long body")).toBeInTheDocument();
    fireEvent.click(screen.getByText("show all"));
    expect((await screen.findByText("the rest")).tagName).toBe("STRONG");
    expect(screen.queryByText("show all")).toBeNull();
  });

  it("a failed show all keeps the text it had and offers to try again; trying again loads it", async () => {
    const CUT: ConvItem = { ...ASK, id: "inb-cut2", kind: "message", state: undefined, correlation_id: undefined, unread: false, excerpt: "the first part…", text: "the first 8 KB of a long body", text_cut: true };
    stubFetch({ items: [CUT], openAsks: [] });
    const base = globalThis.fetch as (url: string, init?: RequestInit) => Promise<Response>;
    let up = false;
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) =>
      url === "/inbox/inb-cut2" ? (up ? jsonResponse({ text: "the first 8 KB of a long body, and **the end**" }) : jsonResponse({ detail: "down" }, 503)) : base(url, init)));
    render(<Harness />);
    expect(await inThread("the first 8 KB of a long body")).toBeInTheDocument();
    fireEvent.click(screen.getByText("show all"));
    const retry = await screen.findByText("Couldn't load it. Try again");
    expect(screen.getByText("the first 8 KB of a long body")).toBeInTheDocument();
    expect(screen.queryByText("the first part…")).toBeNull();
    up = true;
    fireEvent.click(retry);
    expect((await screen.findByText("the end")).tagName).toBe("STRONG");
    expect(screen.queryByText("Couldn't load it. Try again")).toBeNull();
    expect(screen.queryByText("show all")).toBeNull();
  });

  it("show all only for an item readable by id (inbox or message), as the app does", async () => {
    const EVENT_CUT: ConvItem = { ...ASK, id: "ev-9", source: "event", kind: "message", state: undefined, correlation_id: undefined, unread: false, excerpt: "an event cut short…", text: "an event's text", text_cut: true };
    const MSG_CUT: ConvItem = { ...EVENT_CUT, id: "msg-9", source: "message", excerpt: "a message cut short…", text: "a message's text" };
    stubFetch({ items: [EVENT_CUT, MSG_CUT], openAsks: [] });
    render(<Harness />);
    expect(await inThread("a message's text")).toBeInTheDocument();
    expect(screen.getAllByText("show all")).toHaveLength(1);
  });

  it("from a daemon without text: the excerpt, and show all only when it was cut short", async () => {
    const OLD_CUT: ConvItem = { ...ASK, id: "inb-old1", kind: "message", state: undefined, correlation_id: undefined, unread: false, excerpt: "an older long note…" };
    const OLD_WHOLE: ConvItem = { ...OLD_CUT, id: "inb-old2", excerpt: "short and whole" };
    stubFetch({ items: [OLD_CUT, OLD_WHOLE], openAsks: [] });
    render(<Harness />);
    expect(await inThread("short and whole")).toBeInTheDocument();
    expect(screen.getAllByText("show all")).toHaveLength(1);
  });

  it("home offline (503 home_offline): the panel adds nothing under the banner", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => jsonResponse({ error: "home_offline", detail: "Home machine alpha is offline (last seen 2026-12-02T23:36:20Z). Name one of the online machines, or move home (repowire machines home MACHINE_ID).", home_id: "alpha", home_seen_at: "2026-12-02T23:36:20Z" }, 503)));
    render(<Harness />);
    expect(await screen.findByTestId("conversation-home-offline")).toBeInTheDocument();
    expect(screen.queryByText("conversation unavailable")).toBeNull();
    // Not "nothing here yet" either: the messages wait on home.
    expect(screen.queryByText("nothing here yet")).toBeNull();
    expect(document.body.textContent).not.toMatch(/repowire machines home|2026-12-02T23/);
  });

  it("any other failed read keeps the daemon's detail", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => jsonResponse({ detail: "conversation store is locked" }, 500)));
    render(<Harness />);
    expect(await screen.findByText("conversation unavailable")).toBeInTheDocument();
    expect(screen.getByText("conversation store is locked")).toBeInTheDocument();
  });

  it("a new message to an agent on another machine goes to the address its daemon gave", async () => {
    const calls: Call[] = [];
    const far = { peer: "opaque-7f3", remote: { machine: "desk", peer_id: "peer-9", address: "peer-9@desk" }, display_name: "far", role: "agent", online: true, unread_count: 0, open_asks_count: 0 };
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      calls.push({ url, init });
      if (url.startsWith("/conversations")) return jsonResponse({ conversations: [...ROWS.conversations, far] });
      if (url.startsWith("/conversation?")) return jsonResponse({ peer: far.peer, remote: far.remote, zoom: "direct", items: [], older: null, newer: null, open_asks: [] });
      return jsonResponse({ ok: true, correlation_id: "ask-far" });
    }));
    render(<Harness initial={{ ...INITIAL_TALK, peer: far.peer }} />);
    const box = await screen.findByLabelText("Message far");
    fireEvent.change(box, { target: { value: "status?" } });
    fireEvent.click(screen.getByLabelText("Send"));
    await waitFor(() => expect(posts(calls)).toHaveLength(1));
    expect(posts(calls)[0]).toMatchObject({ text: "status?", to: "peer-9@desk" });
  });

  it("one known only from records, without a name, is an agent on its machine wherever it is named", async () => {
    const calls: Call[] = [];
    // The daemon leaves display_name empty when it has no name for the agent.
    const far = { peer: "opaque-7f3", remote: { machine: "desk", peer_id: "peer-9" }, display_name: "", role: "agent", online: true, unread_count: 0, open_asks_count: 0 };
    const said: ConvItem = { ...ASK, id: "inb-far", peer: far.peer, peer_name: "", from: { peer_id: far.peer, name: "", role: "agent", remote: far.remote }, excerpt: "desk is green", state: undefined, correlation_id: undefined, unread: false };
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      calls.push({ url, init });
      if (url.startsWith("/conversations")) return jsonResponse({ conversations: [...ROWS.conversations, far] });
      if (url.startsWith("/conversation?")) return jsonResponse({ peer: far.peer, remote: far.remote, zoom: "direct", items: [said], older: null, newer: null, open_asks: [] });
      return jsonResponse({ ok: true });
    }));
    render(<Harness initial={{ ...INITIAL_TALK, peer: far.peer }} />);
    const box = await screen.findByLabelText("Message an agent on desk");
    // The header, the row in its list and the item's sender say the same.
    expect(screen.getByRole("button", { name: /TALKING TO/i }).textContent).toContain("an agent on desk");
    expect((await screen.findByText("desk is green")).closest("li")?.textContent).toContain("an agent on desk");
    fireEvent.click(screen.getByRole("button", { name: /TALKING TO/i }));
    const option = within(await screen.findByRole("listbox", { name: "Talking to" })).getAllByRole("option").find((o) => o.getAttribute("aria-selected") === "true");
    expect(option?.textContent).toContain("an agent on desk");
    expect(document.body.textContent).not.toMatch(/opaque-7f3|peer-9/);
    fireEvent.change(box, { target: { value: "status?" } });
    fireEvent.click(screen.getByLabelText("Send"));
    expect((await screen.findByText(/^Can't send to/)).textContent).toBe("Can't send to an agent on desk: its machine didn't say where. Update Repowire there.");
    expect(posts(calls)).toHaveLength(0);
  });

  it("an agent on another machine whose machine gave no address: the send says so, by its handle, and nothing goes", async () => {
    const calls: Call[] = [];
    const far = { peer: "opaque-7f3", remote: { machine: "desk", peer_id: "peer-9" }, display_name: "far@desk", label: "Far on desk", role: "agent", online: true, unread_count: 0, open_asks_count: 0 };
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      calls.push({ url, init });
      if (url.startsWith("/conversations")) return jsonResponse({ conversations: [...ROWS.conversations, far] });
      if (url.startsWith("/conversation?")) return jsonResponse({ peer: far.peer, remote: far.remote, zoom: "direct", items: [], older: null, newer: null, open_asks: [] });
      return jsonResponse({ ok: true });
    }));
    render(<Harness initial={{ ...INITIAL_TALK, peer: far.peer }} />);
    const box = await screen.findByLabelText("Message Far on desk");
    fireEvent.change(box, { target: { value: "status?" } });
    fireEvent.click(screen.getByLabelText("Send"));
    // The name a person reads is the label; the sentence about where to send names the handle.
    expect((await screen.findByText(/^Can't send to/)).textContent).toBe("Can't send to @far@desk: its machine didn't say where. Update Repowire there.");
    expect(posts(calls)).toHaveLength(0);
    // Kept for when it can go.
    expect((box as HTMLTextAreaElement).value).toBe("status?");
  });

  it("talks to the picked peer, and is read-only at All with type toggles", async () => {
    const { calls } = stubFetch({ openAsks: [] });
    render(<Harness />);
    await inThread("merge #12?");
    fireEvent.click(screen.getByTestId("talking-to"));
    fireEvent.click((await screen.findAllByRole("option"))[2]);
    await waitFor(() => expect(reads(calls).some((q) => q.get("peer") === ALPHA.peer_id)).toBe(true));
    const box = await screen.findByLabelText("Message alpha");
    // The header names the agent as its row does: @name.
    expect(screen.getByTestId("talking-to").textContent).toBe("Talking toalpha");
    fireEvent.change(box, { target: { value: "hi" } });
    fireEvent.click(screen.getByLabelText("Send"));
    await waitFor(() => expect(posts(calls)).toHaveLength(1));
    expect(posts(calls)[0]).toMatchObject({ text: "hi", to: ALPHA.peer_id });

    fireEvent.click(screen.getByRole("radio", { name: "All" }));
    await waitFor(() => expect(reads(calls).some((q) => q.get("zoom") === "all")).toBe(true));
    expect(screen.queryByLabelText("Message @alpha")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Delivery" }));
    await waitFor(() => expect(reads(calls).some((q) => q.get("types") === "delivery")).toBe(true));
  });

  it("an explicit Reply goes to the item's own peer", async () => {
    const { calls } = stubFetch({ openAsks: [] });
    render(<Harness />);
    await inThread("merge #12?");
    fireEvent.click(screen.getByRole("button", { name: /reply to alpha/i }));
    // An explicit Reply on alpha's open ask, from All: named for whoever asked.
    fireEvent.change(screen.getByLabelText("Reply to alpha"), { target: { value: "on it" } });
    fireEvent.click(screen.getByLabelText("Send"));
    await waitFor(() => expect(posts(calls)).toHaveLength(1));
    expect(posts(calls)[0]).toMatchObject({ in_reply_to: "inb-ask" });
    expect(posts(calls)[0].to).toBeUndefined();
  });

  it("a jump holds the view at its item across live reloads until the reader lets go", async () => {
    const { calls } = stubFetch();
    render(<Harness initial={alphaView} />);
    await inThread("merge #12?");
    act(() => jump("inb-ask"));
    expect(latestTalk.peer).toBe("*");
    await waitFor(() => expect(reads(calls).at(-1)?.get("around")).toBe("inb-ask"));
    act(() => bump());
    await waitFor(() => expect(reads(calls).filter((q) => q.get("around") === "inb-ask").length).toBe(2));

    fireEvent.click(await screen.findByRole("button", { name: "jump to latest" }));
    expect(latestTalk.anchor).toBeNull();
    await waitFor(() => expect(reads(calls).at(-1)?.get("around")).toBeNull());
  });

  it("an anchored reload keeps the older pages the reader loaded", async () => {
    const olderItems = Array.from({ length: 60 }, (_, i): ConvItem => ({ ...MINE, id: `inb-o${i}`, excerpt: `old ${i}`, unread: false }));
    const { calls } = stubFetch({ olderItems });
    render(<Harness initial={talkAt(INITIAL_TALK, "inb-ask")} />);
    await inThread("merge #12?");
    fireEvent.click(await screen.findByRole("button", { name: "load older" }));
    await inThread("old 0");
    act(() => bump());
    // 61 loaded items are older than the anchor (60 plus MINE): a centred
    // reread needs 2 * 61 + 1.
    await waitFor(() => expect(reads(calls).at(-1)?.get("limit")).toBe("123"));
    expect(reads(calls).at(-1)?.get("around")).toBe("inb-ask");
  });

  it("a jump to an item not at this zoom shows the newest page and lets go", async () => {
    const { calls } = stubFetch({ aroundHit: false });
    render(<Harness initial={talkAt(INITIAL_TALK, "inb-gone")} />);
    expect(await inThread("merge #12?")).toBeTruthy();
    const q = reads(calls);
    expect(q[0].get("around")).toBe("inb-gone");
    expect(q[1].get("around")).toBeNull();
    await waitFor(() => expect(latestTalk.anchor).toBeNull());
  });
});

// jsdom lays nothing out: each scroller gets the geometry a browser would give it.
function geometry(el: Element, g: { height: number; client: number; top: number }) {
  Object.defineProperty(el, "scrollHeight", { configurable: true, get: () => g.height });
  Object.defineProperty(el, "clientHeight", { configurable: true, get: () => g.client });
  Object.defineProperty(el, "scrollTop", { configurable: true, get: () => g.top, set: (v: number) => { g.top = Math.max(0, Math.min(v, g.height - g.client)); } });
  return g;
}

describe("ConversationView follows the newest item", () => {
  let resized: (() => void)[] = [];
  beforeEach(() => {
    resized = [];
    vi.stubGlobal("ResizeObserver", class {
      constructor(cb: () => void) { resized.push(cb); }
      observe() {}
      disconnect() {}
    });
  });
  const resize = () => act(() => resized.forEach((cb) => cb()));
  const scrolled = (el: Element, g: { top: number }, top: number) => { g.top = top; fireEvent.scroll(el); };

  async function openThread() {
    const NOTES: ConvItem[] = [1, 2, 3].map((n) => ({ ...ASK, id: `inb-n${n}`, kind: "message", state: undefined, correlation_id: undefined, unread: false, excerpt: `note ${n}` }));
    stubFetch({ items: NOTES, openAsks: [] });
    render(<Harness />);
    await inThread("note 3");
    return screen.getByTestId("conversation-thread");
  }

  it("rows that grow after the first paint keep a reader at the end there", async () => {
    const thread = await openThread();
    const g = geometry(thread, { height: 1000, client: 400, top: 0 });
    scrolled(thread, g, 600);
    g.height = 1600; // a table rewrapped, a font swapped in
    resize();
    expect(g.top).toBe(1200);
  });

  it("a reader who scrolled up stays put", async () => {
    const thread = await openThread();
    const g = geometry(thread, { height: 1000, client: 400, top: 0 });
    scrolled(thread, g, 600);
    scrolled(thread, g, 200);
    g.height = 1600;
    resize();
    expect(g.top).toBe(200);
  });

  it("a scroll the browser makes on a resize does not count as leaving the end", async () => {
    const thread = await openThread();
    const g = geometry(thread, { height: 1000, client: 400, top: 0 });
    scrolled(thread, g, 600);
    g.client = 200; // the window got shorter; the browser nudged the thread down
    scrolled(thread, g, 640);
    resize();
    expect(g.top).toBe(800);
  });

  it("on a phone, where the page scrolls, the page goes to its end, where the composer is", async () => {
    // jsdom has no scrollingElement; a browser's is the root element.
    const page = document.documentElement;
    Object.defineProperty(document, "scrollingElement", { configurable: true, get: () => page });
    const pg = geometry(page, { height: 3000, client: 800, top: 0 });
    const NOTES: ConvItem[] = [1, 2].map((n) => ({ ...ASK, id: `inb-p${n}`, kind: "message", state: undefined, correlation_id: undefined, unread: false, excerpt: `phone note ${n}` }));
    stubFetch({ items: NOTES, openAsks: [] });
    render(<Harness />);
    await inThread("phone note 2");
    expect(pg.top).toBe(2200);
    // Reading up the page, a grown row leaves the reader there.
    pg.top = 900;
    fireEvent.scroll(window);
    pg.height = 3600;
    resize();
    expect(pg.top).toBe(900);
    delete (page as unknown as Record<string, unknown>).scrollHeight;
    delete (page as unknown as Record<string, unknown>).clientHeight;
    delete (page as unknown as Record<string, unknown>).scrollTop;
    delete (document as unknown as Record<string, unknown>).scrollingElement;
  });
});

describe("ConversationView All rows", () => {
  it("a row with no recipient names the sender alone; its excerpt reads as one plain line", async () => {
    const TURN: ConvItem = { ...ASK, id: "turn-1", source: "turn", kind: "activity", type: "turn", state: undefined, correlation_id: undefined, unread: false, from: { peer_id: ORCH.peer_id, name: "orchestrator" }, to: { name: "" }, excerpt: "Prass asked why **All** looks sparser" };
    stubFetch({ items: [TURN], openAsks: [] });
    render(<Harness />);
    const row = (await inThread("Prass asked why All looks sparser")).parentElement!;
    expect(row.textContent).toContain("orchestrator");
    expect(row.textContent).not.toContain("@");
    expect(row.textContent).not.toContain("→");
    expect(row.textContent).not.toContain("an agent");
  });

  it("a nameless agent with an id is still a recipient: an agent", async () => {
    const SENT: ConvItem = { ...ASK, id: "ev-2", source: "event", kind: "activity", type: "delivery", state: undefined, correlation_id: undefined, unread: false, from: { peer_id: ORCH.peer_id, name: "orchestrator" }, to: { peer_id: "repow-gone-1", name: "" }, excerpt: "notify queued" };
    stubFetch({ items: [SENT], openAsks: [] });
    render(<Harness />);
    const row = (await inThread("notify queued")).parentElement!;
    expect(row.textContent).toContain("orchestrator → an agent");
  });
});

describe("ConversationView forward", () => {
  it("forwards an item to the chosen agent with a note", async () => {
    const { calls } = stubFetch();
    render(<Harness agents={[{ peer_id: ALPHA.peer_id, name: "alpha", to: ALPHA.peer_id }, { peer_id: ORCH.peer_id, name: "orchestrator", to: ORCH.peer_id }]} />);
    await inThread("merge #12?");
    fireEvent.click(screen.getByRole("button", { name: /Forward: merge #12\?/ }));
    // The item's own agent is not the default target.
    expect((screen.getByLabelText("Forward to") as HTMLSelectElement).value).toBe(ORCH.peer_id);
    fireEvent.change(screen.getByLabelText("Forward note"), { target: { value: "can you take this?" } });
    fireEvent.click(screen.getByRole("button", { name: "Forward" }));
    await waitFor(() => expect(posts(calls)).toHaveLength(1));
    expect(posts(calls)[0]).toMatchObject({ forward: "inb-ask", to: ORCH.peer_id, text: "can you take this?", surface: "dashboard" });
    expect(posts(calls)[0].idempotency_key).toBeTruthy();
  });

  it("sends a forward once: the panel is spent after it lands", async () => {
    const { calls } = stubFetch();
    render(<Harness agents={[{ peer_id: ORCH.peer_id, name: "orchestrator", to: ORCH.peer_id }]} />);
    await inThread("merge #12?");
    fireEvent.click(screen.getByRole("button", { name: /Forward: merge #12\?/ }));
    fireEvent.click(screen.getByRole("button", { name: "Forward" }));
    await screen.findByText(/^(Forwarded to @orchestrator|Handed to @orchestrator; you'll get a copy of the answer)$/);
    const again = screen.getByRole("button", { name: "Forward" }) as HTMLButtonElement;
    expect(again.disabled).toBe(true);
    fireEvent.click(again);
    expect(posts(calls)).toHaveLength(1);
  });

  it("offers no forward without agents to forward to", async () => {
    stubFetch();
    render(<Harness />);
    await inThread("merge #12?");
    expect(screen.queryByRole("button", { name: /^Forward:/ })).toBeNull();
  });
});

describe("ConversationView your sends", () => {
  it("says where your send stands: waiting, answered, declined with the reason", async () => {
    stubFetch({
      items: [
        { ...MINE, id: "inb-w", excerpt: "status?", state: "open" },
        { ...MINE, id: "inb-a", excerpt: "ship it", state: "answered", resolution: { state: "answered", by: ORCH.peer_id, by_name: "orchestrator" } },
        { ...MINE, id: "inb-g", excerpt: "fix the build", state: "answered", resolution: { state: "answered", by: ALPHA.peer_id, by_name: "alpha" } },
        { ...MINE, id: "inb-d", excerpt: "drop prod", state: "declined", resolution: { state: "declined", by: ORCH.peer_id, by_name: "orchestrator", reason: "not safe" } },
        { ...ASK },
      ],
    });
    render(<Harness />);
    const thread = await screen.findByTestId("conversation-thread");
    const row = (text: string) => within(thread).getByText(text).closest("li")!;
    await within(thread).findByText("status?");
    expect(row("status?").textContent).toMatch(/waiting for a reply/i);
    expect(row("ship it").textContent).toMatch(/answered/i);
    expect(row("ship it").textContent).not.toMatch(/closed|answered by/i);
    // Sent to the orchestrator, answered by its delegate: named.
    expect(row("fix the build").textContent).toContain("Answered by alpha");
    expect(row("drop prod").textContent).toContain("Declined by @orchestrator: not safe");
    // An agent's open ask still needs you.
    expect(row("merge #12?").textContent).toMatch(/needs you/i);
    expect(row("merge #12?").textContent).not.toMatch(/waiting for a reply/i);
  });

  it("shows nothing extra for a send from an older daemon (no state)", async () => {
    stubFetch({ items: [MINE] });
    render(<Harness />);
    const thread = await screen.findByTestId("conversation-thread");
    const li = (await within(thread).findByText("status?")).closest("li")!;
    expect(li.textContent).not.toMatch(/waiting|answered|declined|closed/i);
  });
});

describe("ConversationView answers", () => {
  const CHOICE_ASK: ConvItem = {
    ...ASK,
    id: "inb-choice",
    correlation_id: "ask-choice",
    excerpt: "which DB?",
    question_kind: "choice",
    options: [{ id: "pg", title: "Postgres" }, { id: "sqlite", title: "SQLite" }],
  };

  it("answers an open choice with its chips, and offers no text reply to it", async () => {
    const { calls } = stubFetch({ items: [CHOICE_ASK] });
    render(<Harness />);
    await inThread("which DB?");
    expect(screen.queryByRole("button", { name: /Reply to @alpha: which DB/ })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "SQLite" }));
    await waitFor(() => expect(calls.some((c) => c.url === "/inbox/inb-choice/reply")).toBe(true));
    const reply = calls.find((c) => c.url === "/inbox/inb-choice/reply")!;
    expect(JSON.parse(String(reply.init?.body))).toEqual({ surface: "dashboard", option_id: "sqlite" });
    await waitFor(() => expect(screen.queryByRole("group", { name: "Quick answers" })).toBeNull());
  });

  it("offers Deny on an approval only when the daemon names its scope", async () => {
    stubFetch({ items: [{ ...CHOICE_ASK, question_scope: "tool_permission" }] });
    render(<Harness />);
    await inThread("which DB?");
    const chips = within(screen.getByRole("group", { name: "Quick answers" })).getAllByRole("button");
    expect(chips.map((b) => b.textContent)).toEqual(["Deny", "Postgres", "SQLite"]);
  });

  it("reads a denied approval as Denied", async () => {
    stubFetch({ items: [{ ...CHOICE_ASK, state: "answered", question_scope: "tool_permission", answer: { text: "Denied", option_id: null } }], openAsks: [] });
    render(<Harness />);
    await inThread("which DB?");
    expect(screen.getByText("Denied")).toBeInTheDocument();
  });

  it("reads an empty answer (Telegram's Got it) as Got it", async () => {
    stubFetch({ items: [{ ...ASK, state: "answered", answer: { text: "", option_id: null } }], openAsks: [] });
    render(<Harness />);
    await inThread("merge #12?");
    expect(screen.getByText("Got it")).toBeInTheDocument();
    expect(screen.queryByText("acknowledged")).toBeNull();
  });

  it("needs-you counts in the picker use the Needs you words and colour", async () => {
    stubFetch();
    render(<Harness />);
    await inThread("merge #12?");
    fireEvent.click(screen.getByTestId("talking-to"));
    const badge = screen.getAllByTitle(/needs? you$/)[0];
    expect(badge.className).toContain("bg-warning");
    expect(screen.queryByText(/questions? for you/)).toBeNull();
  });

  it("offers Got it on a text ask, and no chips at All", async () => {
    stubFetch();
    render(<Harness />);
    await inThread("merge #12?");
    expect(within(screen.getByRole("group", { name: "Quick answers" })).getByRole("button", { name: "Got it" })).toBeInTheDocument();
    fireEvent.click(screen.getByRole("radio", { name: "All" }));
    await inThread("merge #12?");
    expect(screen.queryByRole("group", { name: "Quick answers" })).toBeNull();
  });
});

describe("ConversationView notice", () => {
  it("shows a quiet line under the header when given one", async () => {
    stubFetch();
    render(<ConversationView rows={ROWS.conversations} apiBase="" signal={0} talk={INITIAL_TALK} onTalk={() => {}} onNeedsYou={() => {}} onMarkRead={() => {}} notice="The orchestrator is offline." />);
    expect((await screen.findByTestId("conversation-notice")).textContent).toBe("The orchestrator is offline.");
  });
});

describe("newestOpenAsk", () => {
  const older: OpenAsk = { ...OPEN, id: "inb-old", created_at: "2026-12-01T00:00:00Z", peer: ORCH.peer_id };
  it("is the newest in view: any peer at Every agent, else that peer's", () => {
    expect(newestOpenAsk([older, OPEN], "*")?.id).toBe("inb-ask");
    expect(newestOpenAsk([older, OPEN], ORCH.peer_id)?.id).toBe("inb-old");
    // A choice is answered by its chips, never by typed text.
    expect(newestOpenAsk([older, { ...OPEN, question_kind: "choice" }], "*")?.id).toBe("inb-old");
    expect(newestOpenAsk([older], ALPHA.peer_id)).toBeNull();
  });
});

describe("ConversationView labels (#832)", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("names an agent by its label in the header, its row and its items, and messages it at its handle's address", async () => {
    const calls: Call[] = [];
    const far = { peer: "opaque-7f3", remote: { machine: "desk", peer_id: "peer-9" }, display_name: "bob-claude-code@desk", label: "Bob on desk", role: "agent", online: true, unread_count: 0, open_asks_count: 0 };
    const said: ConvItem = { ...ASK, id: "inb-far", peer: far.peer, peer_name: "bob-claude-code@desk", peer_label: "Bob on desk", from: { peer_id: far.peer, name: "bob-claude-code@desk", label: "Bob on desk", role: "agent", remote: far.remote }, excerpt: "desk is green", state: undefined, correlation_id: undefined, unread: false };
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      calls.push({ url, init });
      if (url.startsWith("/conversations")) return jsonResponse({ conversations: [...ROWS.conversations, far] });
      if (url.startsWith("/conversation?")) return jsonResponse({ peer: far.peer, remote: far.remote, zoom: "direct", items: [said], older: null, newer: null, open_asks: [] });
      return jsonResponse({ ok: true });
    }));
    render(<Harness initial={{ ...INITIAL_TALK, peer: far.peer }} />);
    expect(await screen.findByLabelText("Message Bob on desk")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /TALKING TO/i }).textContent).toContain("Bob on desk");
    const li = (await screen.findByText("desk is green")).closest("li");
    expect(li?.textContent).toContain("Bob on desk");
    expect(li?.textContent).not.toContain("@bob-claude-code");
    fireEvent.click(screen.getByRole("button", { name: /TALKING TO/i }));
    const option = within(await screen.findByRole("listbox", { name: "Talking to" })).getAllByRole("option").find((o) => o.getAttribute("aria-selected") === "true");
    expect(option?.textContent).toContain("Bob on desk");
  });

  it("an item in another agent's conversation says so by label", async () => {
    const elsewhere: ConvItem = { ...ASK, id: "inb-x", peer: "repow-r3", peer_name: "repowire-3-claude-code", peer_label: "Repowire 3", from: { peer_id: "repow-o", name: "orchestrator-claude-code", label: "Orchestrator", role: "orchestrator" }, to: { name: "human", role: "human" }, excerpt: "tag is out", state: undefined, correlation_id: undefined, unread: false };
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (url.startsWith("/conversations")) return jsonResponse(ROWS);
      if (url.startsWith("/conversation?")) return jsonResponse({ peer: "*", zoom: "direct", items: [elsewhere], older: null, newer: null, open_asks: [] });
      return jsonResponse({ ok: true });
    }));
    render(<Harness />);
    const li = (await screen.findByText("tag is out")).closest("li");
    expect(li?.textContent).toContain("Orchestrator");
    expect(li?.textContent).toContain("in Repowire 3");
  });
});
