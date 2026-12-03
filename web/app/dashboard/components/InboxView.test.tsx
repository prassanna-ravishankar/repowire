import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { InboxView } from "./InboxView";
import { useInbox } from "../lib/useInbox";
import type { InboxItem } from "../types";

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

const NOTIFY: InboxItem = {
  id: "inb-1",
  direction: "in",
  kind: "notify",
  from: "orchestrator",
  text: "PR is up: https://example.test/1",
  created_at: "2026-10-13T10:05:00Z",
  read: false,
  replied: false,
};

const ASK: InboxItem = {
  id: "inb-2",
  direction: "in",
  kind: "ask",
  from: "reviewer",
  text: "merge #12?",
  created_at: "2026-10-13T10:10:00Z",
  read: false,
  replied: false,
  correlation_id: "ask-2",
};

const CHOICE: InboxItem = {
  ...ASK,
  id: "inb-3",
  correlation_id: "ask-3",
  text: "ship it?",
  question: { kind: "choice", options: [{ id: "yes", title: "Yes" }, { id: "no", title: "No" }] },
};

const OLD_READ: InboxItem = { ...NOTIFY, id: "inb-0", text: "old news", read: true, created_at: "2026-10-12T09:00:00Z" };

function Harness({ signal = 0 }: { signal?: number }) {
  const inbox = useInbox("", signal);
  return <InboxView inbox={inbox} apiBase="" />;
}

/** fetch stub: GET /inbox returns items; every other call is recorded and answered with body. */
function stubFetch(items: InboxItem[], body: Record<string, unknown> = { ok: true }) {
  const calls: { url: string; init?: RequestInit }[] = [];
  const fetchMock = vi.fn(async (url: string, init?: RequestInit) => {
    calls.push({ url, init });
    if (url.startsWith("/inbox?")) return jsonResponse({ items });
    return jsonResponse(body);
  });
  vi.stubGlobal("fetch", fetchMock);
  return calls;
}

describe("InboxView", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("an agent on another machine with no recorded name reads as an agent on its machine", async () => {
    const far: InboxItem = { ...NOTIFY, id: "inb-far", from: "", from_peer_id: "remote:desk:peer-9", from_remote: { machine: "desk", peer_id: "peer-9" }, text: "desk is green" };
    stubFetch([far]);
    render(<Harness />);
    const row = within(await screen.findByRole("list", { name: "Inbox" })).getAllByRole("button")[0];
    expect(row.textContent).toContain("an agent on desk");
    fireEvent.click(row);
    expect((await screen.findByRole("heading", { level: 2 })).textContent).toBe("an agent on desk");
    expect(document.body.textContent).not.toMatch(/remote:desk|@peer-9/);
  });

  it("a list row is the message as one plain line, without its markdown markers", async () => {
    stubFetch([{ ...NOTIFY, id: "inb-md", text: "## Status\n**all green**, see [the run](https://ci.example/1)\n- api\n- web" }]);
    render(<Harness />);
    expect(await screen.findByText("Status all green, see the run api web")).toBeInTheDocument();
  });

  it("lists items newest first with kind, sender and unread state", async () => {
    stubFetch([ASK, NOTIFY, OLD_READ]);
    render(<Harness />);
    const list = await screen.findByRole("list", { name: "Inbox" });
    const rows = within(list).getAllByRole("button");
    expect(rows.map((row) => row.textContent)).toEqual([
      expect.stringContaining("reviewer"),
      expect.stringContaining("orchestrator"),
      expect.stringContaining("old news"),
    ]);
    expect(rows[0]).toHaveTextContent("Ask");
    expect(rows[1]).toHaveTextContent("Message");
    expect(rows[0]).toHaveAttribute("data-unread", "true");
    expect(rows[2]).not.toHaveAttribute("data-unread");
    // No page-counted number in the header: the badge carries what needs you.
    expect(screen.queryByText("unread")).toBeNull();
  });

  it("an opened unread item stays open after reading it takes it off the Unread list", async () => {
    let read = false;
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      if (init?.method === "POST") {
        read = true;
        return jsonResponse({ ok: true });
      }
      if (url.includes("needs_reply=1")) return jsonResponse({ items: [] });
      if (url.includes("unread=1")) return jsonResponse({ items: read ? [] : [NOTIFY] });
      if (url === `/inbox/${NOTIFY.id}`) return jsonResponse({ ...NOTIFY, read: true });
      return jsonResponse({ items: [] });
    }));
    const { rerender } = render(<Harness signal={0} />);
    fireEvent.click(await screen.findByRole("radio", { name: "Unread" }));
    fireEvent.click(await screen.findByRole("button", { name: /orchestrator/ }));
    await waitFor(() => expect(read).toBe(true));
    // The inbox event for the read reloads Unread without the item.
    rerender(<Harness signal={1} />);
    expect(await screen.findByText("all read")).toBeInTheDocument();
    // Out of every list now, it is re-read from the daemon, and stays open.
    await waitFor(() => expect(vi.mocked(fetch).mock.calls.some(([url]) => url === `/inbox/${NOTIFY.id}`)).toBe(true));
    await act(async () => {});
    expect(screen.getAllByText(/PR is up/).length).toBeGreaterThan(0);
  });

  it("an opened ask that left every list is re-read, so one answered elsewhere loses its answers", async () => {
    let answered = false;
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (url.includes("needs_reply=1")) return jsonResponse({ items: answered ? [] : [ASK] });
      if (url === `/inbox/${ASK.id}`) return jsonResponse({ ...ASK, read: true, replied: true, answerable: false });
      // Older than the loaded All page: never in it.
      if (url.startsWith("/inbox?")) return jsonResponse({ items: [] });
      return jsonResponse({ ok: true });
    }));
    const { rerender } = render(<Harness signal={0} />);
    fireEvent.click(await screen.findByRole("radio", { name: "Needs you" }));
    fireEvent.click(await screen.findByRole("button", { name: /reviewer/ }));
    expect(await screen.findByRole("group", { name: "Quick answers" })).toBeInTheDocument();
    // Answered on another surface; the inbox event reloads.
    answered = true;
    rerender(<Harness signal={1} />);
    await waitFor(() => expect(screen.queryByRole("group", { name: "Quick answers" })).toBeNull());
    expect(screen.getAllByText("merge #12?").length).toBeGreaterThan(0);
  });

  it("a list left behind holds no copy: Unread's old items don't stop an opened ask being re-read", async () => {
    let answered = false;
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (url.includes("needs_reply=1")) return jsonResponse({ items: answered ? [] : [ASK] });
      if (url.includes("unread=1")) return jsonResponse({ items: [ASK] });
      if (url === `/inbox/${ASK.id}`) return jsonResponse({ ...ASK, read: true, replied: true, answerable: false });
      if (url.startsWith("/inbox?")) return jsonResponse({ items: [] });
      return jsonResponse({ ok: true });
    }));
    const { rerender } = render(<Harness signal={0} />);
    fireEvent.click(await screen.findByRole("radio", { name: "Unread" }));
    await screen.findByRole("button", { name: /reviewer/ });
    fireEvent.click(screen.getByRole("radio", { name: "Needs you" }));
    fireEvent.click(await screen.findByRole("button", { name: /reviewer/ }));
    await screen.findByRole("group", { name: "Quick answers" });
    answered = true;
    rerender(<Harness signal={1} />);
    await waitFor(() => expect(screen.queryByRole("group", { name: "Quick answers" })).toBeNull());
  });

  it("an opened item the daemon can no longer confirm closes", async () => {
    let gone = false;
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (url.includes("needs_reply=1")) return jsonResponse({ items: gone ? [] : [ASK] });
      if (url === `/inbox/${ASK.id}`) return jsonResponse({ detail: "not found" }, 404);
      if (url.startsWith("/inbox?")) return jsonResponse({ items: [] });
      return jsonResponse({ ok: true });
    }));
    const { rerender } = render(<Harness signal={0} />);
    fireEvent.click(await screen.findByRole("radio", { name: "Needs you" }));
    fireEvent.click(await screen.findByRole("button", { name: /reviewer/ }));
    await screen.findByRole("group", { name: "Quick answers" });
    gone = true;
    rerender(<Harness signal={1} />);
    await waitFor(() => expect(screen.queryByText("merge #12?")).toBeNull());
  });

  it("stops reading the unread list once the Inbox is left", async () => {
    const fetchMock = vi.fn(async (_url: string) => jsonResponse({ items: [] }));
    vi.stubGlobal("fetch", fetchMock);
    function Page({ signal, show }: { signal: number; show: boolean }) {
      const inbox = useInbox("", signal);
      return show ? <InboxView inbox={inbox} apiBase="" /> : null;
    }
    const { rerender } = render(<Page signal={0} show />);
    fireEvent.click(await screen.findByRole("radio", { name: "Unread" }));
    const unreadReads = () => fetchMock.mock.calls.filter(([url]) => String(url).includes("unread=1")).length;
    await waitFor(() => expect(unreadReads()).toBe(1));
    rerender(<Page signal={0} show={false} />);
    rerender(<Page signal={1} show={false} />);
    await waitFor(() => expect(fetchMock.mock.calls.some(([url]) => String(url).includes("needs_reply=1"))).toBe(true));
    expect(unreadReads()).toBe(1);
  });

  it("forwards the opened item, as Conversation does", async () => {
    const calls = stubFetch([ASK], { ok: true, forwarded: "delegated" });
    function WithAgents() {
      const inbox = useInbox("", 0);
      return <InboxView inbox={inbox} apiBase="" agents={[{ peer_id: "repow-r", name: "reviewer", to: "repow-r" }, { peer_id: "repow-o", name: "orchestrator", to: "repow-o" }]} />;
    }
    render(<WithAgents />);
    fireEvent.click(await screen.findByRole("button", { name: /reviewer/ }));
    fireEvent.click(screen.getByRole("button", { name: /Forward: merge #12\?/ }));
    fireEvent.change(screen.getByRole("combobox", { name: "Forward to" }), { target: { value: "repow-o" } });
    fireEvent.click(screen.getByRole("button", { name: "Forward" }));
    expect(await screen.findByText("Handed to @orchestrator; you'll get a copy of the answer")).toBeInTheDocument();
    const sent = calls.filter((c) => c.url === "/conversation");
    expect(sent).toHaveLength(1);
    expect(JSON.parse(String(sent[0].init?.body))).toMatchObject({ forward: ASK.id, to: "repow-o", surface: "dashboard" });
  });

  it("an answered ask reads Answered via the surface", async () => {
    stubFetch([{ ...ASK, read: true, replied: true, answerable: false, reply_surface: "app" }]);
    render(<Harness />);
    fireEvent.click(await screen.findByRole("button", { name: /reviewer/ }));
    expect(await screen.findByText("Answered via app")).toBeInTheDocument();
    expect(screen.queryByText(/replied via/i)).toBeNull();
  });

  it("a slow, superseded Needs you read never overwrites a newer one", async () => {
    let releaseFirst: () => void = () => {};
    let needsCalls = 0;
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (url.includes("needs_reply=1")) {
        needsCalls += 1;
        // The first read is slow and stale (the ask is still open in it).
        if (needsCalls === 1) {
          await new Promise<void>((resolve) => (releaseFirst = resolve));
          return jsonResponse({ items: [ASK] });
        }
        return jsonResponse({ items: [] });
      }
      return jsonResponse({ items: [] });
    }));
    const { rerender } = render(<Harness signal={0} />);
    await waitFor(() => expect(needsCalls).toBe(1));
    rerender(<Harness signal={1} />);
    await waitFor(() => expect(needsCalls).toBe(2));
    fireEvent.click(screen.getByRole("radio", { name: "Needs you" }));
    expect(await screen.findByText("nothing needs you")).toBeInTheDocument();
    await act(async () => releaseFirst());
    expect(screen.getByText("nothing needs you")).toBeInTheDocument();
    expect(screen.queryByText(/@reviewer/)).toBeNull();
  });

  it("Unread shows the daemon's unread list, not a filter over the loaded page", async () => {
    const BURIED: InboxItem = { ...NOTIFY, id: "inb-buried", text: "buried unread note", created_at: "2026-09-01T10:00:00Z" };
    const fetchMock = vi.fn(async (url: string) => {
      if (url.includes("needs_reply=1")) return jsonResponse({ items: [] });
      if (url.includes("unread=1")) return jsonResponse({ items: [NOTIFY, BURIED], next_cursor: null });
      return jsonResponse({ items: [NOTIFY, OLD_READ], next_cursor: "c1" });
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<Harness />);
    await screen.findByRole("list", { name: "Inbox" });
    expect(fetchMock.mock.calls.some(([url]) => String(url).includes("unread=1"))).toBe(false);
    fireEvent.click(screen.getByRole("radio", { name: "Unread" }));
    const list = await screen.findByRole("list", { name: "Inbox" });
    expect(await within(list).findByText(/buried unread note/)).toBeInTheDocument();
    expect(within(list).queryByText(/old news/)).toBeNull();
    expect(fetchMock.mock.calls.some(([url]) => String(url).includes("unread=1&limit="))).toBe(true);
    expect(screen.queryByRole("button", { name: /load older/ })).toBeNull();
  });

  it("marks a progress message with the ask it was threaded under", async () => {
    stubFetch([{ ...NOTIFY, id: "inb-9", correlation_id: "ask-2", text: "CI is running", created_at: "2026-10-13T10:20:00Z" }, NOTIFY]);
    render(<Harness />);
    const list = await screen.findByRole("list", { name: "Inbox" });
    const rows = within(list).getAllByRole("button");
    expect(rows[0]).toHaveTextContent("re #ask-2");
    expect(rows[1]).not.toHaveTextContent("re #");
  });

  it("opening an item marks it read as the dashboard surface", async () => {
    const calls = stubFetch([NOTIFY]);
    render(<Harness />);
    fireEvent.click(await screen.findByRole("button", { name: /orchestrator/ }));
    await waitFor(() => expect(calls.some((c) => c.url === "/inbox/inb-1/read")).toBe(true));
    const read = calls.find((c) => c.url === "/inbox/inb-1/read")!;
    expect(read.init?.method).toBe("POST");
    expect(JSON.parse(String(read.init?.body))).toEqual({ surface: "dashboard" });
    expect(screen.getByRole("button", { name: /orchestrator/ })).not.toHaveAttribute("data-unread");
    expect(screen.getByRole("link", { name: "https://example.test/1" })).toBeInTheDocument();
  });

  it("shows an ask its sender withdrew as withdrawn, with the reason and no answer controls", async () => {
    const withdrawn: InboxItem = { ...CHOICE, read: true, answerable: false, resolution: "withdrawn", resolved_by: "operator", resolution_reason: "stale" };
    stubFetch([withdrawn]);
    render(<Harness />);
    fireEvent.click(await screen.findByRole("button", { name: /reviewer/ }));
    expect(await screen.findByTestId("inbox-resolution")).toHaveTextContent("Withdrawn by the operator: stale");
    expect(screen.getByText("Withdrawn by the operator")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Yes" })).not.toBeInTheDocument();
  });

  it("opening a read item does not mark it again", async () => {
    const calls = stubFetch([OLD_READ]);
    render(<Harness />);
    fireEvent.click(await screen.findByRole("button", { name: /orchestrator/ }));
    await screen.findByLabelText("Reply to orchestrator");
    expect(calls.some((c) => c.url.endsWith("/read"))).toBe(false);
  });

  it("replies to an open ask through the inbox reply route", async () => {
    const calls = stubFetch([ASK], { ok: true, action: "acked", correlation_id: "ask-2" });
    render(<Harness />);
    fireEvent.click(await screen.findByRole("button", { name: /reviewer/ }));
    const box = await screen.findByLabelText("Reply to reviewer");
    expect(box).toHaveAttribute("placeholder", "Reply to reviewer");
    fireEvent.change(box, { target: { value: "yes, merge" } });
    fireEvent.click(screen.getByRole("button", { name: "Send reply" }));
    await screen.findByText("✓ answered");
    const reply = calls.find((c) => c.url === "/inbox/inb-2/reply")!;
    expect(JSON.parse(String(reply.init?.body))).toEqual({ surface: "dashboard", text: "yes, merge" });
  });

  it("offers a choice question's options and answers with the option id", async () => {
    const calls = stubFetch([CHOICE], { ok: true, action: "answered" });
    render(<Harness />);
    fireEvent.click(await screen.findByRole("button", { name: /reviewer/ }));
    fireEvent.click(await screen.findByRole("button", { name: "No" }));
    await screen.findByText(/answered/);
    const reply = calls.find((c) => c.url === "/inbox/inb-3/reply")!;
    expect(JSON.parse(String(reply.init?.body))).toEqual({ surface: "dashboard", option_id: "no" });
  });

  it("denies an approval through /answer, with Deny first among its chips", async () => {
    const approval: InboxItem = {
      ...CHOICE,
      id: "inb-perm",
      correlation_id: "ask-perm",
      text: "run rm -rf build/?",
      question: { kind: "choice", scope: "tool_permission", options: [{ id: "allow", title: "Allow once" }] },
    };
    const calls = stubFetch([approval]);
    render(<Harness />);
    fireEvent.click(await screen.findByRole("button", { name: /reviewer/ }));
    const chips = within(await screen.findByRole("group", { name: "Quick answers" })).getAllByRole("button");
    expect(chips.map((b) => b.textContent)).toEqual(["Deny", "Allow once"]);
    fireEvent.click(chips[0]);
    await waitFor(() => expect(calls.some((c) => c.url === "/answer")).toBe(true));
    const deny = calls.find((c) => c.url === "/answer")!;
    expect(JSON.parse(String(deny.init?.body))).toEqual({ correlation_id: "ask-perm", outcome: "denied", surface: "dashboard" });
  });

  it("closes an ask with no options in one tap: Got it", async () => {
    const calls = stubFetch([ASK], { ok: true, action: "acked" });
    render(<Harness />);
    fireEvent.click(await screen.findByRole("button", { name: /reviewer/ }));
    fireEvent.click(await screen.findByRole("button", { name: "Got it" }));
    await screen.findByText("✓ answered");
    const reply = calls.find((c) => c.url === "/inbox/inb-2/reply")!;
    expect(JSON.parse(String(reply.init?.body))).toEqual({ surface: "dashboard", text: "Got it." });
  });

  it("shows the daemon's refusal instead of claiming the reply went out", async () => {
    const fetchMock = vi.fn(async (url: string) =>
      url.startsWith("/inbox?") ? jsonResponse({ items: [ASK] }) : jsonResponse({ detail: "ask already closed" }, 409),
    );
    vi.stubGlobal("fetch", fetchMock);
    render(<Harness />);
    fireEvent.click(await screen.findByRole("button", { name: /reviewer/ }));
    fireEvent.change(await screen.findByLabelText("Reply to reviewer"), { target: { value: "ok" } });
    fireEvent.click(screen.getByRole("button", { name: "Send reply" }));
    expect(await screen.findByRole("status")).toHaveTextContent("ask already closed");
  });

  it("reloads when an inbox event arrives instead of polling", async () => {
    const calls = stubFetch([NOTIFY]);
    const { rerender } = render(<Harness signal={0} />);
    await screen.findByRole("list", { name: "Inbox" });
    const loads = () => calls.filter((c) => c.url.startsWith("/inbox?limit")).length;
    expect(loads()).toBe(1);
    rerender(<Harness signal={1} />);
    await waitFor(() => expect(loads()).toBe(2));
  });

  it("lists what needs you from needs_reply=1, not the loaded page", async () => {
    // An old open ask past the first page is still in Needs you.
    const old = { ...ASK, id: "inb-old-ask", text: "old ask, still open", created_at: "2026-09-01T00:00:00Z" };
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (url === "/inbox?needs_reply=1") return jsonResponse({ items: [old] });
      if (url.startsWith("/inbox?")) return jsonResponse({ items: [NOTIFY], next_cursor: "c1" });
      return jsonResponse({ ok: true });
    }));
    render(<Harness />);
    await screen.findByRole("list", { name: "Inbox" });
    expect(screen.queryByText("old ask, still open")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("radio", { name: "Needs you" }));
    expect(await screen.findByText("old ask, still open")).toBeInTheDocument();
    expect(screen.queryByText(/PR is up/)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /load older items/i })).not.toBeInTheDocument();
    fireEvent.click(screen.getByText("old ask, still open"));
    expect(await screen.findByText("needs you")).toBeInTheDocument();
  });

  it("fails loud when what needs you can't be read", async () => {
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (url === "/inbox?needs_reply=1") return jsonResponse({ detail: "boom" }, 500);
      if (url.startsWith("/inbox?")) return jsonResponse({ items: [NOTIFY] });
      return jsonResponse({ ok: true });
    }));
    render(<Harness />);
    expect(await screen.findByText("Error 500 reading what needs you")).toBeInTheDocument();
  });

  it("home offline (503 home_offline): adds nothing under the banner, neither the relay's words nor 'no human peer'", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => jsonResponse({ error: "home_offline", detail: "Home machine alpha is offline (last seen 2026-12-02T23:36:20Z). Name one of the online machines, or move home (repowire machines home MACHINE_ID).", home_id: "alpha", home_seen_at: "2026-12-02T23:36:20Z" }, 503)));
    render(<Harness />);
    expect(await screen.findByTestId("inbox-home-offline")).toBeInTheDocument();
    expect(screen.queryByText("inbox unavailable")).toBeNull();
    expect(document.body.textContent).not.toMatch(/repowire machines home|2026-12-02T23|human peer/);
  });

  it("says so when the daemon has no inbox", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => jsonResponse({ detail: "human inbox not configured" }, 503)));
    render(<Harness />);
    expect(await screen.findByText("inbox unavailable")).toBeInTheDocument();
  });

  it("reloads every loaded item in one page, so older rows are fresh and the list has no gap", async () => {
    const page1 = Array.from({ length: 100 }, (_, i) => ({ ...NOTIFY, id: `inb-n${String(i).padStart(3, "0")}`, text: `new ${i}`, created_at: `2026-10-14T10:${String(59 - (i % 60)).padStart(2, "0")}:00Z` }));
    const older = { ...ASK, id: "inb-old", text: "older ask", created_at: "2026-10-13T00:00:00Z" };
    const calls: string[] = [];
    let olderReplied = false;
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      calls.push(url);
      if (url.includes("cursor=c1")) return jsonResponse({ items: [older], next_cursor: null });
      if (url === "/inbox?limit=100") return jsonResponse({ items: page1, next_cursor: "c1" });
      if (url === "/inbox?limit=101") {
        // Answered from another surface meanwhile, and a newer item arrived past
        // what fits: the daemon has more again.
        olderReplied = true;
        return jsonResponse({ items: [...page1, { ...older, read: true, replied: true, text: "older ask (answered)" }], next_cursor: "c2" });
      }
      return jsonResponse({ ok: true });
    }));
    const { rerender } = render(<Harness signal={0} />);
    fireEvent.click(await screen.findByRole("button", { name: /load older items/i }));
    expect(await screen.findByText("older ask")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /load older items/i })).not.toBeInTheDocument();

    rerender(<Harness signal={1} />);
    expect(await screen.findByText("older ask (answered)")).toBeInTheDocument();
    expect(olderReplied).toBe(true);
    expect(calls).toContain("/inbox?limit=101");
    // The fresh page's cursor, not the old end: what lies past it can be loaded.
    expect(screen.getByRole("button", { name: /load older items/i })).toBeInTheDocument();
  });

  it("offers no load older from a daemon that does not page", async () => {
    stubFetch([ASK, NOTIFY]);
    render(<Harness />);
    expect(await screen.findByText("merge #12?")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /load older items/i })).not.toBeInTheDocument();
  });

  it("does not continue a list with its old cursor while a reload is in flight", async () => {
    const calls: string[] = [];
    let holdReload: ((r: Response) => void) | null = null;
    let reloads = 0;
    vi.stubGlobal("fetch", vi.fn((url: string) => {
      calls.push(url);
      if (url.includes("cursor=")) return Promise.resolve(jsonResponse({ items: [OLD_READ], next_cursor: null }));
      if (url.includes("needs_reply=1")) return Promise.resolve(jsonResponse({ items: [] }));
      if (url.startsWith("/inbox?")) {
        reloads += 1;
        if (reloads === 2) return new Promise<Response>((resolve) => { holdReload = resolve; });
        return Promise.resolve(jsonResponse({ items: [ASK, NOTIFY], next_cursor: "c-old" }));
      }
      return Promise.resolve(jsonResponse({ ok: true }));
    }));
    const { rerender } = render(<Harness signal={0} />);
    const button = await screen.findByRole("button", { name: /load older items/i });
    rerender(<Harness signal={1} />);
    await waitFor(() => expect(holdReload).not.toBeNull());
    fireEvent.click(button);
    await act(async () => {
      holdReload!(jsonResponse({ items: [CHOICE, ASK], next_cursor: "c-new" }));
    });
    expect(await screen.findByText("ship it?")).toBeInTheDocument();
    expect(calls.some((u) => u.includes("cursor=c-old"))).toBe(false);
    expect(screen.queryByText("old news")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /load older items/i }));
    expect(await screen.findByText("old news")).toBeInTheDocument();
    expect(calls).toContain("/inbox?limit=100&cursor=c-new");
  });
});


describe("InboxView labels (#832)", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("the sender reads by its label in the list and the item; replying names it the same", async () => {
    const said: InboxItem = { ...NOTIFY, id: "inb-l", from: "orchestrator-claude-code", from_label: "Orchestrator", text: "tag at 15:30" };
    stubFetch([said]);
    render(<Harness />);
    const row = within(await screen.findByRole("list", { name: "Inbox" })).getAllByRole("button")[0];
    expect(row.textContent).toContain("Orchestrator");
    expect(row.textContent).not.toContain("@orchestrator-claude-code");
    fireEvent.click(row);
    expect((await screen.findByRole("heading", { level: 2 })).textContent).toBe("Orchestrator");
    expect(screen.getByLabelText("Reply to Orchestrator")).toBeInTheDocument();
  });

  it("no label, or a blank one: the display name, bare, in the list and the item; @ is for handles", async () => {
    stubFetch([{ ...NOTIFY, from_label: "" }]);
    render(<Harness />);
    const row = within(await screen.findByRole("list", { name: "Inbox" })).getAllByRole("button")[0];
    expect(row.textContent).toContain("orchestrator");
    expect(row.textContent).not.toContain("@");
    fireEvent.click(row);
    expect((await screen.findByRole("heading", { level: 2 })).textContent).toBe("orchestrator");
  });
});

describe("InboxView reply placeholder (app parity)", () => {
  afterEach(() => vi.unstubAllGlobals());
  it("reads Reply to <name>, for an open ask and a message alike: the placeholder doesn't explain asks", async () => {
    for (const item of [ASK, NOTIFY]) {
      stubFetch([item]);
      const { unmount } = render(<Harness />);
      fireEvent.click(within(await screen.findByRole("list", { name: "Inbox" })).getAllByRole("button")[0]);
      expect(await screen.findByPlaceholderText(`Reply to ${item.from}`)).toBeInTheDocument();
      unmount();
      vi.unstubAllGlobals();
    }
  });
});
