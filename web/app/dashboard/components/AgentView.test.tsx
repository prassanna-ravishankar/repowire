import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { AgentView } from "./AgentView";
import type { Peer } from "../types";

const PEER: Peer = { peer_id: "p-1", name: "builder", display_name: "builder", status: "online", turn_state: "working", machine: "m", path: "/w", circle: "1", backend: "claude-code" };

const TIMELINE = {
  history_status: "available",
  items: [
    { id: "u1", kind: "turn", source: "history", timestamp: "2026-12-06T10:00:00Z", session_id: "s", turn_id: "u1", role: "user", text: "fix jobs grouping", tool_calls: [],
      provenance: { sender: { kind: "peer", name: "orchestrator" }, verified: true, body: "fix jobs grouping" } },
    {
      id: "a1", kind: "turn", source: "history", timestamp: "2026-12-06T10:00:05Z", session_id: "s", turn_id: "a1", role: "assistant", text: "Fixed; one web test left.",
      tool_calls: [
        { id: "t1", name: "Read", input: '{"file_path":"/r/daemon-go/hub/routes_work.go"}', status: "done", started_at: "2026-12-06T10:00:01Z", ended_at: "2026-12-06T10:00:02Z" },
        {
          id: "t2", name: "Agent", input: '{"description":"run tests"}', status: "done", started_at: "2026-12-06T10:00:02Z", ended_at: "2026-12-06T10:00:40Z",
          subagent: { id: "sa", type: "general-purpose", description: "run tests", status: "done", text: "go passes; npm fails", tool_calls: [
            { id: "s1", name: "Bash", input: '{"command":"go test ./hub"}', status: "done" },
            { id: "s2", name: "Bash", input: '{"command":"npm test"}', status: "failed", error: "1 test failed" },
          ] },
        },
        { id: "t3", name: "mcp__repowire__notify_peer", input: '{"peer_name":"orchestrator"}' },
        { id: "t4", name: "Bash", input: '{"command":"npm test -- --run"}', status: "running", started_at: "2026-12-06T10:00:41Z" },
      ],
    },
  ],
};

describe("AgentView", () => {
  afterEach(() => vi.unstubAllGlobals());

  function stub(body: unknown = TIMELINE) {
    const urls: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      urls.push(url);
      return new Response(JSON.stringify(body));
    }));
    return urls;
  }

  /** The timeline for the agent's work; the conversation page (open asks) for /conversation; POSTs recorded. */
  function stubWithAsks(openAsks: unknown[]) {
    const posts: Record<string, unknown>[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      if (init?.method === "POST") {
        posts.push(JSON.parse(String(init.body)));
        return new Response(JSON.stringify({ ok: true }));
      }
      if (url.startsWith("/conversation?")) return new Response(JSON.stringify({ peer: "p-1", items: [], older: null, newer: null, open_asks: openAsks }));
      return new Response(JSON.stringify(TIMELINE));
    }));
    return posts;
  }

  it("has Simplified's composer, sending to the agent; it leaves the view's keys live", async () => {
    const posts = stubWithAsks([]);
    const onBack = vi.fn();
    render(<AgentView peer={PEER} apiBase="" signal={0} onBack={onBack} onMessage={() => {}} onChanged={() => {}} />);
    // The header names the runtime, not its id.
    expect(screen.getByTestId("agent-runtime").textContent).toBe("Claude Code");
    await screen.findByTestId("assistant-turn");
    const composer = screen.getByLabelText("Message builder");
    // Not focused on open: Esc still goes back.
    expect(document.activeElement).not.toBe(composer);
    fireEvent.keyDown(window, { key: "Escape" });
    expect(onBack).toHaveBeenCalledTimes(1);
    fireEvent.change(composer, { target: { value: "run the web tests too" } });
    fireEvent.keyDown(composer, { key: "Enter" });
    await waitFor(() => expect(posts[0]).toMatchObject({ text: "run the web tests too", to: "p-1" }));
    expect(posts[0].in_reply_to).toBeUndefined();
    expect(await screen.findByText("Sent")).toBeTruthy();
  });

  it("does not carry a failed send or the next draft to another agent", async () => {
    vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
      if (init?.method === "POST") return Response.json({ detail: "Offline" }, { status: 503 });
      return Response.json(url.includes("/conversation") ? { items: [], open_asks: [] } : TIMELINE);
    });
    const view = (peer: Peer) => <AgentView peer={peer} apiBase="" signal={0} onBack={() => {}} onMessage={() => {}} onChanged={() => {}} />;
    const { rerender } = render(view(PEER));
    const composer = screen.getByTestId("composer");
    fireEvent.change(composer, { target: { value: "Private to builder" } });
    fireEvent.keyDown(composer, { key: "Enter" });
    await screen.findByText("Retry");
    fireEvent.change(composer, { target: { value: "Next draft" } });
    await act(async () => rerender(view({ ...PEER, peer_id: "p-2", name: "review", display_name: "review" })));
    expect(screen.queryByText("Retry")).toBeNull();
    expect(screen.queryByText("Private to builder")).toBeNull();
    expect(screen.getByTestId("composer")).toHaveValue("");
  });

  it("answers the agent's newest open ask, as Simplified does", async () => {
    const posts = stubWithAsks([
      { id: "inbox-1", peer: "p-1", correlation_id: "c1", excerpt: "Which branch?", created_at: "2026-12-06T10:00:00Z" },
      { id: "inbox-2", peer: "p-1", correlation_id: "c2", excerpt: "Merge now?", created_at: "2026-12-06T10:01:00Z" },
    ]);
    render(<AgentView peer={PEER} apiBase="" signal={0} onBack={() => {}} onMessage={() => {}} onChanged={() => {}} />);
    expect((await screen.findByTestId("replying-to")).textContent).toContain("Merge now?");
    const composer = screen.getByLabelText("Reply to builder");
    fireEvent.change(composer, { target: { value: "yes" } });
    fireEvent.keyDown(composer, { key: "Enter" });
    await waitFor(() => expect(posts[0]).toMatchObject({ text: "yes", in_reply_to: "inbox-2" }));
    expect(posts[0].to).toBeUndefined();
  });

  it("does not send to an agent on another machine that gave no address", async () => {
    const posts = stubWithAsks([]);
    render(<AgentView peer={PEER} apiBase="" target="m2" signal={0} onBack={() => {}} onMessage={() => {}} onChanged={() => {}} />);
    await screen.findByTestId("assistant-turn");
    const composer = screen.getByLabelText("Message builder");
    fireEvent.change(composer, { target: { value: "hi" } });
    fireEvent.keyDown(composer, { key: "Enter" });
    expect(await screen.findByText(/its machine didn't say where/)).toBeTruthy();
    expect(posts).toHaveLength(0);
  });

  it("opens at a turn: reads around it, brings it into view and marks it", async () => {
    const urls = stub();
    render(<AgentView peer={PEER} apiBase="" signal={0} anchor={{ session_id: "s", turn_id: "a1" }} onBack={() => {}} onMessage={() => {}} onChanged={() => {}} />);
    const turn = await screen.findByTestId("assistant-turn");
    expect(urls.some((u) => u.startsWith("/peers/p-1/timeline?limit=100&around=s%3Aa1"))).toBe(true);
    await waitFor(() => expect(turn.closest("li")?.getAttribute("data-marked")).toBe("true"));
  });

  it("opens at the newest work when the turn is too old to reach", async () => {
    const urls: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      urls.push(url);
      if (url.includes("around=")) return new Response(JSON.stringify({ detail: "not in the newest 500" }), { status: 404 });
      return new Response(JSON.stringify(url.startsWith("/conversation") ? { items: [], open_asks: [] } : TIMELINE));
    }));
    render(<AgentView peer={PEER} apiBase="" signal={0} anchor={{ session_id: "s", turn_id: "old" }} onBack={() => {}} onMessage={() => {}} onChanged={() => {}} />);
    await screen.findByTestId("assistant-turn");
    expect(urls.filter((u) => u.startsWith("/peers/"))).toEqual(["/peers/p-1/timeline?limit=100&around=s%3Aold", "/peers/p-1/timeline?limit=100"]);
  });

  it("shows a waiting choice or approval with its chips above the composer, answered there", async () => {
    const choice = { id: "inbox-c", peer: "p-1", correlation_id: "c1", excerpt: "Merge #905?", created_at: "2026-12-06T10:00:00Z", question_kind: "choice" };
    const approval = { id: "inbox-p", peer: "p-1", correlation_id: "c2", excerpt: "Allow Bash? go test", created_at: "2026-12-06T10:01:00Z", question_kind: "choice", question_scope: "tool_permission" };
    const text = { id: "inbox-t", peer: "p-1", correlation_id: "c3", excerpt: "Which branch?", created_at: "2026-12-06T10:02:00Z", question_kind: "text" };
    const item = (a: typeof choice, options: { id: string; title: string }[], scope?: string) => ({
      id: a.id, source: "inbox", kind: "ask", type: "ask", peer: "p-1", state: "open", correlation_id: a.correlation_id, question_kind: "choice", question_scope: scope, options,
      from: { peer_id: "p-1", name: "builder", role: "agent" }, to: { name: "human", role: "human" }, excerpt: a.excerpt, text: a.excerpt, created_at: a.created_at,
    });
    const items: Record<string, unknown> = { "inbox-c": item(choice, [{ id: "merge", title: "Merge" }, { id: "wait", title: "Wait" }]), "inbox-p": item(approval, [{ id: "allow", title: "Allow Bash" }], "tool_permission") };
    const posts: { url: string; body: Record<string, unknown> }[] = [];
    let open = [choice, approval, text];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      if (init?.method === "POST") {
        posts.push({ url, body: JSON.parse(String(init.body)) });
        open = open.filter((a) => !url.includes(a.id));
        return new Response(JSON.stringify({ ok: true }));
      }
      if (url.startsWith("/conversation?")) {
        const around = new URL(url, "http://x").searchParams.get("around");
        return new Response(JSON.stringify({ peer: "p-1", items: around ? [items[around]] : [], older: null, newer: null, open_asks: open }));
      }
      return new Response(JSON.stringify(TIMELINE));
    }));
    render(<AgentView peer={PEER} apiBase="" signal={0} onBack={() => {}} onMessage={() => {}} onChanged={() => {}} />);
    const needs = await screen.findByTestId("needs-you");
    await waitFor(() => expect(within(needs).getAllByRole("listitem")).toHaveLength(2));
    expect(needs.textContent).toContain("2 need you");
    expect(within(needs).getByRole("button", { name: /Deny/ })).toBeTruthy();
    // The text ask is the composer's, not a card.
    expect(needs.textContent).not.toContain("Which branch?");
    expect(screen.getByTestId("replying-to").textContent).toContain("Which branch?");
    fireEvent.click(within(needs).getByRole("button", { name: "Merge" }));
    await waitFor(() => expect(posts.find((p) => p.url === "/inbox/inbox-c/reply")?.body).toMatchObject({ option_id: "merge" }));
    // Answered: read again, it leaves; the approval stays.
    await waitFor(() => expect(screen.getByTestId("needs-you").textContent).toContain("Needs you"));
    expect(screen.getByTestId("needs-you").textContent).not.toContain("Merge #905?");
  });

  it("shows each turn as its calls with their state, a subagent's calls under it, and the reply", async () => {
    stub();
    render(<AgentView peer={PEER} apiBase="" signal={0} onBack={() => {}} onMessage={() => {}} onChanged={() => {}} />);
    const turn = await screen.findByTestId("assistant-turn");
    expect(within(turn).getByText("Fixed; one web test left.")).toBeTruthy();
    // Its own 4 calls, one of which started a subagent (whose 2 are not
    // counted), as the summary line in Simplified counts them; 1 running and
    // 1 failed across the tree.
    expect(within(turn).getByTestId("turn-counts").textContent).toBe("4 tools · 1 subagent");
    expect(turn.textContent).toContain("1 running");
    expect(turn.textContent).toContain("1 failed");
    const calls = within(turn).getAllByTestId("tool-call");
    expect(calls.map((c) => c.getAttribute("data-status"))).toEqual(["done", "done", "running"]);
    expect(calls[0].textContent).toContain("routes_work.go");
    // An MCP call reads as its tool in words with its server; its spanner is
    // tinted by the server. A built-in tool's spanner is plain.
    expect(calls[1].textContent).toContain("Notify peer");
    expect(calls[1].textContent).not.toContain("mcp__");
    expect(within(calls[1]).getByTestId("tool-server").textContent).toBe("repowire");
    expect(within(calls[1]).getByTestId("tool-icon").getAttribute("data-server-slot")).toBe("0");
    expect(within(calls[0]).getByTestId("tool-icon").getAttribute("data-server-slot")).toBeNull();
    // A finished subagent is folded to its line; opening shows its calls and reply.
    const sub = within(turn).getByTestId("subagent");
    expect(sub.textContent).toContain("run tests");
    expect(within(sub).queryAllByTestId("tool-call")).toHaveLength(0);
    fireEvent.click(within(sub).getByRole("button", { expanded: false }));
    const inner = within(sub).getAllByTestId("tool-call");
    expect(inner.map((c) => c.getAttribute("data-status"))).toEqual(["done", "failed"]);
    expect(inner[1].textContent).toContain("1 test failed");
    expect(sub.textContent).toContain("go passes; npm fails");
    // It is the Expanded view; Simplified goes to the conversation.
    expect(screen.getByRole("radio", { name: "Expanded" }).getAttribute("aria-checked")).toBe("true");
    // The user turn names its sender.
    expect(screen.getByTestId("user-turn").textContent).toContain("orchestrator");
  });

  it("reads the work again after a chat event, once per burst and at most once a second; m messages the agent", async () => {
    vi.useFakeTimers();
    try {
      const all = stub();
      // The work's reads; the composer reads the open asks on its own signal.
      const work = () => all.filter((u) => u.startsWith("/peers/"));
      const onMessage = vi.fn();
      const { rerender } = render(<AgentView peer={PEER} apiBase="" signal={0} onBack={() => {}} onMessage={onMessage} onChanged={() => {}} />);
      await act(async () => vi.advanceTimersByTimeAsync(10));
      expect(work()).toEqual(["/peers/p-1/timeline?limit=100"]);
      rerender(<AgentView peer={PEER} apiBase="" signal={1} onBack={() => {}} onMessage={onMessage} onChanged={() => {}} />);
      rerender(<AgentView peer={PEER} apiBase="" signal={2} onBack={() => {}} onMessage={onMessage} onChanged={() => {}} />);
      await act(async () => vi.advanceTimersByTimeAsync(500));
      expect(work()).toHaveLength(1);
      await act(async () => vi.advanceTimersByTimeAsync(500));
      expect(work()).toHaveLength(2);
      fireEvent.keyDown(window, { key: "m" });
      expect(onMessage).toHaveBeenCalledTimes(1);
      fireEvent.click(screen.getByRole("radio", { name: "Simplified" }));
      expect(onMessage).toHaveBeenCalledTimes(2);
    } finally {
      vi.useRealTimers();
    }
  });

  it("leaves m and Esc to a dialog open over it", async () => {
    stub();
    const onMessage = vi.fn();
    const onBack = vi.fn();
    render(<AgentView peer={PEER} apiBase="" signal={0} onBack={onBack} onMessage={onMessage} onChanged={() => {}} keys={false} />);
    await screen.findByTestId("assistant-turn");
    fireEvent.keyDown(window, { key: "m" });
    fireEvent.keyDown(window, { key: "Escape" });
    expect(onMessage).not.toHaveBeenCalled();
    expect(onBack).not.toHaveBeenCalled();
  });
});
