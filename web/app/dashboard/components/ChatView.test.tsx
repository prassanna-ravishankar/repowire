import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ChatView, chatAgents, defaultAgent, totals } from "./ChatView";
import { AgentView } from "./AgentView";
import { OutboxProvider } from "./Outbox";
import { turnLineText } from "./MessageRow";
import type { ConversationRow } from "../lib/conversation";
import type { Peer } from "../types";

const peer = (over: Partial<Peer>): Peer => ({
  peer_id: `p-${over.name}`,
  name: over.name ?? "x",
  display_name: over.name ?? "x",
  status: "online",
  machine: "m",
  path: "/w",
  circle: "1",
  ...over,
});
const row = (p: string, asks: number, unread: number, over: Partial<ConversationRow> = {}): ConversationRow => ({ peer: p, display_name: p.replace(/^p-/, ""), open_asks_count: asks, unread_count: unread, ...over });

const ORCH = peer({ name: "orch", role: "orchestrator", last_seen: "2026-12-06T10:00:00Z" });
const BUILDER = peer({ name: "builder", turn_state: "working" });
const IDLE = peer({ name: "idle" });
const FRESH = peer({ name: "fresh" }); // live, no conversation yet
const GONE = peer({ name: "gone", status: "offline" });

describe("chatAgents", () => {
  it("orders by needs-you, then unread, the orchestrator first, then roster order; lists live agents without a row", () => {
    const rows = [row("*", 3, 4), row("p-idle", 0, 0), row("p-builder", 0, 2), row("p-orch", 0, 0, { role: "orchestrator" }), row("p-gone", 3, 1)];
    const agents = chatAgents(rows, [ORCH, BUILDER, IDLE, FRESH, GONE]);
    expect(agents.map((a) => a.peer)).toEqual(["p-gone", "p-builder", "p-orch", "p-fresh", "p-idle"]);
  });

  it("opens on the orchestrator, else the first in roster order, never by counts", () => {
    expect(defaultAgent(chatAgents([], [IDLE, ORCH]))).toBe("p-orch");
    expect(defaultAgent(chatAgents([], [IDLE]))).toBe("p-idle");
    // idle needs you, builder works: the roster puts builder first.
    expect(defaultAgent(chatAgents([row("p-idle", 4, 4)], [IDLE, BUILDER]))).toBe("p-builder");
    expect(defaultAgent([])).toBeNull();
  });

  it("takes totals from the daemon's every-agent row, else the sum", () => {
    expect(totals([row("*", 5, 7), row("p-a", 1, 1)])).toEqual({ asks: 5, unread: 7 });
    expect(totals([row("p-a", 1, 2), row("p-b", 2, 0)])).toEqual({ asks: 3, unread: 2 });
  });
});

describe("turnLineText", () => {
  const at = (s: number) => new Date(Date.parse("2026-12-06T10:00:00Z") + s * 1000).toISOString();
  const now = Date.parse("2026-12-06T12:00:00Z");
  const clock = (iso: string) => new Date(iso).toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" });
  it("says how long, how many tools and subagents, and when; seconds only under a minute", () => {
    expect(turnLineText({ session_id: "s", turn_id: "t", started_at: at(0), ended_at: at(185), tools: 6, subagents: 1 }, now)).toBe(`Worked 3m · 6 tools · 1 subagent · ${clock(at(185))}`);
    expect(turnLineText({ session_id: "s", turn_id: "t", started_at: at(0), ended_at: at(12), tools: 1, subagents: 0 }, now)).toBe(`Worked 12s · 1 tool · ${clock(at(12))}`);
    expect(turnLineText({ session_id: "s", turn_id: "t", started_at: at(0), ended_at: at(3725), tools: 0, subagents: 2 }, now)).toBe(`Worked 1h 02m · 2 subagents · ${clock(at(3725))}`);
    // Running: no end, no time.
    expect(turnLineText({ session_id: "s", turn_id: "t", started_at: at(0), tools: 3, subagents: 0 }, Date.parse(at(80)))).toBe("Working 1m · 3 tools");
    // Not today: with the date.
    expect(turnLineText({ session_id: "s", turn_id: "t", started_at: at(0), ended_at: at(30), tools: 0, subagents: 0 }, Date.parse("2026-12-08T09:00:00Z"))).toMatch(/^Worked 30s · .+, /);
  });
});

describe("ChatView", () => {
  afterEach(() => vi.unstubAllGlobals());

  const APPROVAL = {
    id: "inb-1", source: "inbox", kind: "ask", type: "ask", peer: "p-orch", state: "open", correlation_id: "ask-1",
    question_scope: "tool_permission", options: [{ id: "allow", title: "Allow Bash" }], from: { peer_id: "p-orch", name: "orch", role: "agent" }, to: { name: "human", role: "human" },
    excerpt: "Allow Bash? go test", text: "Allow Bash? go test", created_at: "2026-12-06T10:00:00Z", unread: true,
  };
  const QUESTION = { ...APPROVAL, id: "inb-2", correlation_id: "ask-2", question_scope: undefined, question_kind: "choice", options: [{ id: "merge", title: "Merge" }, { id: "wait", title: "Wait" }], excerpt: "Merge #905?", text: "Merge #905?" };

  function stub(items: unknown[]) {
    const calls: { url: string; body?: unknown }[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string, init?: RequestInit) => {
        calls.push({ url, body: init?.body ? JSON.parse(String(init.body)) : undefined });
        if (url.startsWith("/conversation?")) return new Response(JSON.stringify({ items, older: null, newer: null, open_asks: [] }));
        return new Response(JSON.stringify({ ok: true }));
      }),
    );
    return calls;
  }

  it("shows questions and approvals inline, answerable there, and needs-you elsewhere in the title", async () => {
    const calls = stub([QUESTION, APPROVAL]);
    const rows = [row("*", 5, 1), row("p-orch", 2, 1, { role: "orchestrator" }), row("p-builder", 3, 0)];
    render(<ChatView apiBase="" signal={0} agents={chatAgents(rows, [ORCH, BUILDER])} rows={rows} peer="p-orch" onPeer={() => {}} onMarkRead={() => {}} />);
    const approval = await screen.findByTestId("open-approval");
    expect(within(approval).getByRole("button", { name: /Allow/ })).toBeInTheDocument();
    expect(within(approval).getByRole("button", { name: /Deny/ })).toBeInTheDocument();
    expect(within(screen.getByTestId("open-ask")).getByRole("button", { name: "Merge" })).toBeInTheDocument();
    expect(screen.getByTestId("needs-you-elsewhere").textContent).toBe("3 need you elsewhere");
    fireEvent.click(within(approval).getByRole("button", { name: /Allow/ }));
    await waitFor(() => expect(calls.find((c) => c.url === "/inbox/inb-1/reply")?.body).toMatchObject({ option_id: "allow" }));
  });

  it("switches agent from the switcher by typing and Enter, with each agent's counts", async () => {
    stub([]);
    const rows = [row("p-orch", 0, 0, { role: "orchestrator" }), row("p-builder", 2, 1)];
    const onPeer = vi.fn();
    render(<ChatView apiBase="" signal={0} agents={chatAgents(rows, [ORCH, BUILDER])} rows={rows} peer="p-orch" onPeer={onPeer} onMarkRead={() => {}} />);
    await screen.findByText("Nothing here yet");
    fireEvent.click(screen.getByTestId("talking-to"));
    const list = screen.getByRole("listbox", { name: "Agents" });
    // Bare badges, as the app's: the number alone.
    expect(within(within(list).getAllByRole("option")[0]).getByTestId("count-asks").textContent).toBe("2");
    fireEvent.change(screen.getByLabelText("Find an agent"), { target: { value: "build" } });
    fireEvent.keyDown(screen.getByLabelText("Find an agent"), { key: "Enter" });
    expect(onPeer).toHaveBeenCalledWith("p-builder");
  });

  it("sends to the agent talked to; Enter sends, the open ask is answered by default", async () => {
    const calls = stub([]);
    const rows = [row("p-orch", 0, 0, { role: "orchestrator" })];
    render(<ChatView apiBase="" signal={0} agents={chatAgents(rows, [ORCH])} rows={rows} peer="p-orch" onPeer={() => {}} onMarkRead={() => {}} />);
    await screen.findByText("Nothing here yet");
    const composer = screen.getByLabelText("Message orch");
    fireEvent.change(composer, { target: { value: "ship it" } });
    fireEvent.keyDown(composer, { key: "Enter" });
    await waitFor(() => expect(calls.find((c) => c.url === "/conversation")?.body).toMatchObject({ text: "ship it", to: "p-orch" }));
    expect(await screen.findByText("Sent")).toBeTruthy();
  });

  it("shows a pending bubble, keeps the next draft and retries the same send only once", async () => {
    const rows = [row("p-orch", 0, 0)];
    const items: unknown[] = [];
    const posts: { text: string; idempotency_key: string }[] = [];
    let finish!: (response: Response) => void;
    vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
      if (url !== "/conversation") return Response.json({ items, open_asks: [] });
      posts.push(JSON.parse(String(init?.body)));
      return new Promise<Response>(resolve => { finish = resolve; });
    });
    render(<ChatView apiBase="" signal={0} agents={chatAgents(rows, [ORCH])} rows={rows} peer="p-orch" onPeer={() => {}} onMarkRead={() => {}} />);
    await screen.findByText("Nothing here yet");
    const composer = screen.getByTestId("composer");
    fireEvent.change(composer, { target: { value: "First draft" } });
    fireEvent.click(screen.getByLabelText("Send"));
    expect(composer).toHaveValue("");
    expect(screen.getByRole("list", { name: "Conversation" })).toHaveTextContent("First draft");
    expect(screen.getByText("Sending…")).toBeVisible();
    fireEvent.change(composer, { target: { value: "Next draft" } });
    fireEvent.keyDown(composer, { key: "Enter" });
    expect(posts).toHaveLength(1);
    await act(async () => finish(Response.json({ detail: "Offline" }, { status: 503 })));
    expect(screen.getByRole("alert")).toHaveTextContent("Offline");
    fireEvent.click(screen.getByText("Retry"));
    expect(posts[1]).toEqual(posts[0]);
    expect(posts[1].idempotency_key).toBeTruthy();
    items.push({ id: "inb-4", kind: "message", from: { role: "human" }, text: "First draft", excerpt: "First draft", created_at: new Date().toISOString() });
    await act(async () => finish(Response.json({ ok: true, id: "inb-4" })));
    expect(screen.getAllByText("First draft")).toHaveLength(1);
    expect(screen.queryByText("Sending…")).toBeNull();
    expect(composer).toHaveValue("Next draft");
  });

  it("keeps a delayed upload's failed send and retry key only with its original agent across views", async () => {
    const remote = { machine: "desk", peer_id: "p-orch", address: "p-orch@desk" };
    const rows = [row("opaque", 0, 0, { remote }), row("p-builder", 0, 0)];
    let finish!: (response: Response) => void;
    let uploads = 0;
    const posts: Record<string, unknown>[] = [];
    vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
      if (url === "/attachments") {
        uploads++;
        return new Promise<Response>(resolve => { finish = resolve; });
      }
      if (url === "/conversation") {
        posts.push(JSON.parse(String(init?.body)));
        return posts.length === 1 ? Response.json({ detail: "Offline" }, { status: 503 }) : Response.json({ ok: true, id: "inb-7" });
      }
      return Response.json({ items: [], open_asks: [] });
    });
    const chat = (peer: string, scopeKey = "home") => <OutboxProvider>
      <ChatView apiBase="" scopeKey={scopeKey} signal={0} agents={chatAgents(rows, [BUILDER])} rows={rows}
        peer={peer} onPeer={() => {}} onMarkRead={() => {}} />
    </OutboxProvider>;
    const expanded = (target: string) => <OutboxProvider>
      <AgentView apiBase="" scopeKey="home" peer={{ ...ORCH, address: "p-orch@" + target }} target={target}
        signal={0} onBack={() => {}} onMessage={() => {}} onChanged={() => {}} />
    </OutboxProvider>;
    const { rerender } = render(chat("opaque"));
    await screen.findByText("Nothing here yet");
    const composer = screen.getByTestId("composer");
    fireEvent.change(composer, { target: { value: "Only for desk" } });
    fireEvent.paste(composer, { clipboardData: { files: [new File(["abc"], "private.txt")] } });
    fireEvent.click(screen.getByLabelText("Send"));
    expect(screen.getByText("Uploading 1 of 1…")).toBeVisible();
    rerender(chat("p-builder"));
    const attachment = { id: "file-1", name: "private.txt" };
    await act(async () => finish(Response.json(attachment)));
    expect(posts[0]).toMatchObject({ to: remote.address, text: "Only for desk", attachments: [attachment] });
    expect(posts[0].idempotency_key).toBeTruthy();
    expect(screen.queryByText("Only for desk")).toBeNull();
    expect(screen.queryByText("private.txt")).toBeNull();
    expect(screen.queryByText("Retry")).toBeNull();
    await act(async () => rerender(chat("opaque", "other-home")));
    expect(screen.queryByText("Retry")).toBeNull();
    await act(async () => rerender(expanded("laptop")));
    expect(screen.queryByText("Retry")).toBeNull();
    await act(async () => rerender(chat("opaque")));
    expect(screen.getByText("Only for desk")).toBeVisible();
    expect(screen.getByText("private.txt")).toBeVisible();
    expect(screen.getByRole("alert")).toHaveTextContent("Offline");
    await act(async () => rerender(expanded("desk")));
    fireEvent.click(screen.getByText("Retry"));
    expect(await screen.findByText("Sent")).toBeVisible();
    expect(uploads).toBe(1);
    expect(posts).toEqual([posts[0], posts[0]]);
  });

  it("retires a confirmed bubble when its server row later leaves the loaded page", async () => {
    const rows = [row("p-orch", 0, 0)];
    let items: unknown[] = [];
    vi.stubGlobal("fetch", async (url: string) => {
      if (url !== "/conversation") return Response.json({ items, open_asks: [] });
      items = [{ id: "inb-1", kind: "message", from: { role: "human" }, text: "Delivered", excerpt: "Delivered", created_at: new Date().toISOString() }];
      return Response.json({ ok: true, id: "inb-1" });
    });
    const view = (signal: number) => <ChatView apiBase="" signal={signal} agents={chatAgents(rows, [ORCH])} rows={rows} peer="p-orch" onPeer={() => {}} onMarkRead={() => {}} />;
    const { rerender } = render(view(0));
    await screen.findByText("Nothing here yet");
    fireEvent.change(screen.getByTestId("composer"), { target: { value: "Delivered" } });
    fireEvent.click(screen.getByLabelText("Send"));
    await waitFor(() => expect(document.querySelector('[data-item-id="inb-1"]')).toBeTruthy());
    items = [];
    rerender(view(1));
    await screen.findByText("Nothing here yet");
    expect(screen.queryByText("Delivered")).toBeNull();
  });

  it("keeps an uncertain receipt visible without offering another send", async () => {
    const rows = [row("p-orch", 0, 0)];
    vi.stubGlobal("fetch", async (url: string) => Response.json(url === "/conversation"
      ? { ok: true, id: "inb-9", warning: "Delivery uncertain" }
      : { items: [], open_asks: [] }));
    render(<ChatView apiBase="" signal={0} agents={chatAgents(rows, [ORCH])} rows={rows} peer="p-orch" onPeer={() => {}} onMarkRead={() => {}} />);
    await screen.findByText("Nothing here yet");
    fireEvent.change(screen.getByTestId("composer"), { target: { value: "Hello" } });
    fireEvent.click(screen.getByLabelText("Send"));
    expect(await screen.findByText(/Delivery uncertain/)).toBeVisible();
    expect(screen.getByText("Hello")).toBeVisible();
    expect(screen.queryByText("Retry")).toBeNull();
  });

  it("shows the agent's turn as one line under its last message, which opens Expanded there", async () => {
    const turn = { session_id: "s1", turn_id: "a1", started_at: "2026-12-06T10:00:00Z", ended_at: "2026-12-06T10:03:10Z", tools: 6, subagents: 1 };
    const said = (id: string, text: string, at: string, extra = {}) => ({ id, source: "inbox", kind: "message", type: "notify", peer: "p-orch", from: { peer_id: "p-orch", name: "orch", role: "agent" }, to: { name: "human", role: "human" }, excerpt: text, text, created_at: at, ...extra });
    stub([said("inb-a", "tests running", "2026-12-06T10:01:00Z"), said("inb-b", "review done", "2026-12-06T10:03:00Z", { turn })]);
    const rows = [row("p-orch", 0, 0, { role: "orchestrator" })];
    const onOpenAgent = vi.fn();
    render(<ChatView apiBase="" signal={0} agents={chatAgents(rows, [ORCH])} rows={rows} peer="p-orch" onPeer={() => {}} onMarkRead={() => {}} onOpenAgent={onOpenAgent} />);
    const line = await screen.findByTestId("turn-line");
    expect(screen.getAllByTestId("turn-line")).toHaveLength(1);
    expect(line.textContent).toMatch(/^Worked 3m · 6 tools · 1 subagent · /);
    expect(line.closest("li")?.getAttribute("data-item-id")).toBe("inb-b");
    fireEvent.click(line);
    expect(onOpenAgent).toHaveBeenCalledWith("p-orch", turn);
  });

  it("ticks a running turn's line: seconds, then minutes", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      vi.setSystemTime(new Date("2026-12-06T10:00:50Z"));
      const turn = { session_id: "s1", turn_id: "a2", started_at: "2026-12-06T10:00:00Z", tools: 3, subagents: 0 };
      stub([{ id: "inb-c", source: "inbox", kind: "message", type: "notify", peer: "p-orch", from: { peer_id: "p-orch", name: "orch", role: "agent" }, to: { name: "human", role: "human" }, excerpt: "on it", text: "on it", created_at: "2026-12-06T10:00:30Z", turn }]);
      const rows = [row("p-orch", 0, 0, { role: "orchestrator" })];
      render(<ChatView apiBase="" signal={0} agents={chatAgents(rows, [ORCH])} rows={rows} peer="p-orch" onPeer={() => {}} onMarkRead={() => {}} />);
      const line = await screen.findByTestId("turn-line");
      expect(line.textContent).toBe("Working 50s · 3 tools");
      // Not a button without a live agent to open.
      expect(line.tagName).toBe("P");
      for (let i = 0; i < 12; i++) await act(async () => vi.advanceTimersByTimeAsync(1000));
      expect(line.textContent).toBe("Working 1m · 3 tools");
    } finally {
      vi.useRealTimers();
    }
  });

  it("is the Simplified view; Expanded opens the agent's work", async () => {
    stub([]);
    const rows = [row("p-orch", 0, 0, { role: "orchestrator" })];
    const onOpenAgent = vi.fn();
    render(<ChatView apiBase="" signal={0} agents={chatAgents(rows, [ORCH])} rows={rows} peer="p-orch" onPeer={() => {}} onMarkRead={() => {}} onOpenAgent={onOpenAgent} />);
    await screen.findByText("Nothing here yet");
    expect(screen.getByRole("radio", { name: "Simplified" }).getAttribute("aria-checked")).toBe("true");
    fireEvent.click(screen.getByRole("radio", { name: "Simplified" }));
    expect(onOpenAgent).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("radio", { name: "Expanded" }));
    expect(onOpenAgent).toHaveBeenCalledWith("p-orch");
  });

  it("says unread elsewhere when nothing elsewhere needs you", async () => {
    stub([]);
    const rows = [row("*", 0, 3), row("p-orch", 0, 1, { role: "orchestrator" }), row("p-builder", 0, 2)];
    render(<ChatView apiBase="" signal={0} agents={chatAgents(rows, [ORCH, BUILDER])} rows={rows} peer="p-orch" onPeer={() => {}} onMarkRead={() => {}} />);
    await screen.findByText("Nothing here yet");
    expect(screen.queryByTestId("needs-you-elsewhere")).toBeNull();
    expect(screen.getByTestId("unread-elsewhere").textContent).toBe("2 unread elsewhere");
  });

  it("shows open asks older than the page above the composer, answerable, read by around", async () => {
    const old = { ...QUESTION, id: "inb-old", correlation_id: "ask-old", created_at: "2026-12-01T10:00:00Z", excerpt: "Ship #900?", text: "Ship #900?" };
    const NOTE = { ...APPROVAL, id: "inb-n", kind: "message", type: "message", state: undefined, question_scope: undefined, options: undefined, excerpt: "hi", text: "hi" };
    const urls: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string) => {
        urls.push(url);
        if (url.includes("around=inb-old")) return new Response(JSON.stringify({ items: [old], older: null, newer: null, open_asks: [] }));
        if (url.startsWith("/conversation?")) return new Response(JSON.stringify({ items: [NOTE], older: "c1", newer: null, open_asks: [{ id: "inb-old", peer: "p-orch", correlation_id: "ask-old", excerpt: "Ship #900?", created_at: old.created_at, question_kind: "choice" }] }));
        return new Response(JSON.stringify({ ok: true }));
      }),
    );
    const rows = [row("p-orch", 1, 0, { role: "orchestrator" })];
    render(<ChatView apiBase="" signal={0} agents={chatAgents(rows, [ORCH])} rows={rows} peer="p-orch" onPeer={() => {}} onMarkRead={() => {}} />);
    const earlier = await screen.findByTestId("earlier-asks");
    expect(earlier.textContent).toContain("Earlier question");
    expect(within(earlier).getByRole("button", { name: "Merge" })).toBeTruthy();
    expect(urls.some((u) => u.includes("around=inb-old") && u.includes("zoom=direct"))).toBe(true);
  });

  it("reads nothing until the machines are known", async () => {
    const calls = stub([]);
    const rows = [row("p-orch", 0, 0, { role: "orchestrator" })];
    render(<ChatView apiBase="" signal={0} agents={chatAgents(rows, [ORCH])} rows={rows} peer="p-orch" onPeer={() => {}} onMarkRead={() => {}} scopeKey={null} />);
    expect(screen.getByText("Reading the conversation")).toBeTruthy();
    expect(calls).toHaveLength(0);
  });
});
