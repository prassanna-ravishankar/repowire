import { fireEvent, render, screen, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { AgentsView, agentSections, circleTitle } from "./AgentsView";
import type { InboxItem, Peer } from "../types";

const peer = (over: Partial<Peer>): Peer => ({
  peer_id: `repow-${over.name}`,
  name: over.name ?? "x",
  display_name: over.name ?? "x",
  status: "online",
  machine: "m",
  path: "/work/x",
  circle: "1",
  backend: "claude-code",
  ...over,
});

const ORCH = peer({ name: "orchestrator", role: "orchestrator", circle: "1" });
const BUSY = peer({ name: "builder", turn_state: "working", description: "rebasing #749" });
const IDLE = peer({ name: "idle", description: "standing by" });
const GONE = peer({ name: "gone", status: "offline", last_seen: "2026-12-01T00:00:00Z" });
const ASKER = peer({ name: "asker" });

const ASK: InboxItem = {
  id: "inb-1",
  direction: "in",
  kind: "ask",
  from: "asker",
  from_peer_id: ASKER.peer_id,
  text: "merge #12?",
  created_at: "2026-12-02T03:00:00Z",
  read: false,
  replied: false,
  correlation_id: "ask-1",
};

function view(peers: Peer[], items: InboxItem[] = [], handlers: Partial<Record<"onOpen" | "onJobs" | "onSettings" | "onSpawn" | "onBroadcast", () => void>> = {}) {
  return render(
    <AgentsView
      peers={peers}
      inboxItems={items}
      onOpen={handlers.onOpen ?? (() => {})}
      onJobs={handlers.onJobs ?? (() => {})}
      onSettings={handlers.onSettings ?? (() => {})}
      onSpawn={handlers.onSpawn ?? (() => {})}
      onBroadcast={handlers.onBroadcast ?? (() => {})}
    />,
  );
}

describe("agentSections", () => {
  it("pins the orchestrator, orders working first and offline last, and calls one circle All agents", () => {
    const sections = agentSections([GONE, IDLE, ORCH, BUSY]);
    expect(sections.map((s) => s.title)).toEqual(["Orchestrator", "All agents"]);
    expect(sections[1].peers.map((p) => p.name)).toEqual(["builder", "idle", "gone"]);
    expect(sections[1].collapsible).toBe(false);
  });

  it("gives each circle a collapsible section, a bare number reading as a session", () => {
    const sections = agentSections([IDLE, peer({ name: "other", circle: "research" })]);
    expect(sections.map((s) => s.title)).toEqual(["research", "Session 1"]);
    expect(sections.every((s) => s.collapsible)).toBe(true);
    expect(circleTitle("")).toBe("Default");
  });
});

describe("AgentsView", () => {
  it("shows each agent's state and status line, the waiting ask first", () => {
    view([ORCH, BUSY, IDLE, GONE, ASKER], [ASK]);
    const row = (name: string) => screen.getByRole("button", { name: new RegExp(`^Open @${name}:`) });
    expect(within(row("builder")).getByTestId("badge-working")).toBeTruthy();
    expect(row("builder").textContent).toContain("Working · rebasing #749");
    expect(within(row("asker")).getByTestId("badge-asking")).toBeTruthy();
    expect(row("asker").textContent).toContain("Waiting for you: merge #12?");
    expect(within(row("idle")).getByTestId("badge-online")).toBeTruthy();
    expect(row("idle").textContent).toContain("standing by");
    expect(row("gone").textContent).toContain("Last seen");
    expect(row("idle").textContent).toContain("claude-code");
  });

  it("searches by name, description and circle, and opens an agent", () => {
    const onOpen = vi.fn();
    view([ORCH, BUSY, IDLE], [], { onOpen });
    fireEvent.change(screen.getByLabelText("Search agents"), { target: { value: "rebasing" } });
    expect(screen.queryByRole("button", { name: /^Open @idle:/ })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /^Open @builder:/ }));
    expect(onOpen).toHaveBeenCalledWith(BUSY);
  });

  it("carries Jobs and Settings in its header, and spawn and broadcast in More", () => {
    const handlers = { onJobs: vi.fn(), onSettings: vi.fn(), onSpawn: vi.fn(), onBroadcast: vi.fn() };
    view([IDLE], [], handlers);
    fireEvent.click(screen.getByRole("button", { name: "Jobs" }));
    fireEvent.click(screen.getByRole("button", { name: "Settings" }));
    fireEvent.click(screen.getByRole("button", { name: "More" }));
    fireEvent.click(screen.getByRole("menuitem", { name: /Spawn/ }));
    fireEvent.click(screen.getByRole("button", { name: "More" }));
    fireEvent.click(screen.getByRole("menuitem", { name: /Broadcast/ }));
    expect(handlers.onJobs).toHaveBeenCalled();
    expect(handlers.onSettings).toHaveBeenCalled();
    expect(handlers.onSpawn).toHaveBeenCalled();
    expect(handlers.onBroadcast).toHaveBeenCalled();
  });

  it("collapses a circle", () => {
    view([IDLE, peer({ name: "other", circle: "research" })]);
    fireEvent.click(screen.getByRole("button", { name: /Session 1/ }));
    expect(screen.queryByRole("button", { name: /^Open @idle:/ })).toBeNull();
    expect(screen.getByRole("button", { name: /^Open @other:/ })).toBeTruthy();
  });
});
