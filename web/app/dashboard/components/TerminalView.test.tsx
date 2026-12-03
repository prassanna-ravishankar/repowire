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

describe("TerminalView on another machine", () => {
  it("reads the pane there with the header, and its stream with ?machine= (EventSource can't send one)", async () => {
    const streams: string[] = [];
    class FakeSource {
      onopen: (() => void) | null = null;
      onmessage: ((e: MessageEvent) => void) | null = null;
      onerror: (() => void) | null = null;
      constructor(url: string) {
        streams.push(url);
      }
      close() {}
    }
    vi.stubGlobal("EventSource", FakeSource);
    vi.stubGlobal("fetch", vi.fn(async () => json({ pane_id: "%3", cols: 80, rows: 1, captured_at: "2026-12-02T04:00:00Z", text: "ok" })));
    render(<TerminalView peer={PEER} apiBase="" machine="desk" onBack={() => {}} />);
    await screen.findByLabelText("Terminal output");
    const [url, init] = vi.mocked(fetch).mock.calls[0];
    expect(url).toBe("/peers/repow-1-a/pane");
    expect(new Headers(init?.headers).get("X-Repowire-Machine")).toBe("desk");
    expect(streams).toEqual(["/peers/repow-1-a/pane/stream?machine=desk"]);
  });

  it("names the machine when it went away", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => json({ error: "machine_offline" }, 404)));
    render(<TerminalView peer={PEER} apiBase="" machine="desk" onBack={() => {}} />);
    expect(await screen.findByText("Machine offline")).toBeTruthy();
    expect(screen.getByText("desk is offline.")).toBeTruthy();
  });
});

describe("TerminalView aimed through a daemon reached directly", () => {
  it("says the dashboard can't reach that machine, from the daemon's 421", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => json({ error: "machine_mismatch", self: "laptop", machine: "desk" }, 421)));
    render(<TerminalView peer={PEER} apiBase="" machine="desk" onBack={() => {}} />);
    expect(await screen.findByText("Another machine")).toBeTruthy();
    expect(screen.getByText(/open it through the relay to see desk's terminal/)).toBeTruthy();
  });
});

describe("TerminalView without labels (a daemon before #832)", () => {
  it("titles the terminal by the display name, bare, a blank label included; by the label when there is one", () => {
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>(() => {})));
    for (const [peer, title] of [[PEER, "Terminal · alpha"], [{ ...PEER, label: "" }, "Terminal · alpha"], [{ ...PEER, label: "Alpha" }, "Terminal · Alpha"]] as const) {
      const { unmount } = render(<TerminalView peer={peer} apiBase="" onBack={() => {}} />);
      expect(screen.getByRole("heading", { level: 2 }).textContent).toBe(title);
      unmount();
    }
    vi.unstubAllGlobals();
  });
});
