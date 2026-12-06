import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { AgentView, shortName } from "./AgentView";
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

  it("shows each turn as its calls with their state, a subagent's calls under it, and the reply", async () => {
    stub();
    render(<AgentView peer={PEER} apiBase="" signal={0} onBack={() => {}} onMessage={() => {}} onChanged={() => {}} />);
    const turn = await screen.findByTestId("assistant-turn");
    expect(within(turn).getByText("Fixed; one web test left.")).toBeTruthy();
    // 4 own calls + 2 of the subagent; 1 running, 1 failed, 1 subagent.
    expect(turn.textContent).toContain("6 calls");
    expect(turn.textContent).toContain("1 running");
    expect(turn.textContent).toContain("1 failed");
    const calls = within(turn).getAllByTestId("tool-call");
    expect(calls.map((c) => c.getAttribute("data-status"))).toEqual(["done", "done", "running"]);
    expect(calls[0].textContent).toContain("routes_work.go");
    expect(calls[1].textContent).toContain("repowire.notify_peer");
    // A finished subagent is folded to its line; opening shows its calls and reply.
    const sub = within(turn).getByTestId("subagent");
    expect(sub.textContent).toContain("run tests");
    expect(within(sub).queryAllByTestId("tool-call")).toHaveLength(0);
    fireEvent.click(within(sub).getByRole("button", { expanded: false }));
    const inner = within(sub).getAllByTestId("tool-call");
    expect(inner.map((c) => c.getAttribute("data-status"))).toEqual(["done", "failed"]);
    expect(inner[1].textContent).toContain("1 test failed");
    expect(sub.textContent).toContain("go passes; npm fails");
    // One tree per turn: the subagent's calls are a group in its treeitem, so
    // they sit a level below the turn's own calls.
    expect(within(turn).getAllByRole("tree")).toHaveLength(1);
    const group = within(sub).getByRole("group");
    expect(group.closest('[role="treeitem"]')?.contains(sub)).toBe(true);
    expect(within(group).getAllByRole("treeitem")).toHaveLength(2);
    // The user turn names its sender.
    expect(screen.getByTestId("user-turn").textContent).toContain("orchestrator");
  });

  it("reads the work again after a chat event, once per burst and at most once a second; m messages the agent", async () => {
    vi.useFakeTimers();
    try {
      const urls = stub();
      const onMessage = vi.fn();
      const { rerender } = render(<AgentView peer={PEER} apiBase="" signal={0} onBack={() => {}} onMessage={onMessage} onChanged={() => {}} />);
      await act(async () => vi.advanceTimersByTimeAsync(10));
      expect(urls).toEqual(["/peers/p-1/timeline?limit=100"]);
      rerender(<AgentView peer={PEER} apiBase="" signal={1} onBack={() => {}} onMessage={onMessage} onChanged={() => {}} />);
      rerender(<AgentView peer={PEER} apiBase="" signal={2} onBack={() => {}} onMessage={onMessage} onChanged={() => {}} />);
      await act(async () => vi.advanceTimersByTimeAsync(500));
      expect(urls).toHaveLength(1);
      await act(async () => vi.advanceTimersByTimeAsync(500));
      expect(urls).toHaveLength(2);
      fireEvent.keyDown(window, { key: "m" });
      expect(onMessage).toHaveBeenCalled();
    } finally {
      vi.useRealTimers();
    }
  });

  it("names MCP tools by server and tool", () => {
    expect(shortName("mcp__repowire__ack")).toBe("repowire.ack");
    expect(shortName("Bash")).toBe("Bash");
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
