import { render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { TerminalView } from "./TerminalView";
import type { Peer } from "../types";

const PEER: Peer = { peer_id: "repow-1-a", name: "alpha", display_name: "alpha", status: "online", machine: "m", path: "/w", circle: "1" };

function json(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

afterEach(() => vi.unstubAllGlobals());

describe("TerminalView", () => {
  it("shows the pane's text read-only", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => json({ pane_id: "%3", cols: 80, rows: 2, captured_at: "2026-12-02T04:00:00Z", text: "$ go test ./...\nok" })));
    render(<TerminalView peer={PEER} apiBase="" onBack={() => {}} />);
    expect((await screen.findByLabelText("Terminal output")).textContent).toContain("$ go test ./...");
    expect(vi.mocked(fetch)).toHaveBeenCalledWith("/peers/repow-1-a/pane");
  });

  it("says why when the agent has no terminal", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => json({ error: "missing_pane", hint: "This agent runs without a terminal pane." }, 404)));
    render(<TerminalView peer={PEER} apiBase="" onBack={() => {}} />);
    expect(await screen.findByText("No terminal")).toBeTruthy();
    expect(screen.getByText("This agent runs without a terminal pane.")).toBeTruthy();
  });
});

describe("TerminalView on an older daemon", () => {
  it("says to update rather than loading forever", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response("404 page not found", { status: 404 })));
    render(<TerminalView peer={PEER} apiBase="" onBack={() => {}} />);
    expect(await screen.findByText("Update Repowire")).toBeTruthy();
  });
});
