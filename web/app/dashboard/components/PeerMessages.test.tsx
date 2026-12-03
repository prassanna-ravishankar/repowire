import { afterEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { PeerMessages } from "./PeerMessages";
import type { Peer } from "../types";

const PEER: Peer = {
  peer_id: "repow-dev-bbbb",
  name: "beta",
  display_name: "beta",
  status: "online",
  machine: "host",
  path: "/tmp/beta",
  circle: "dev",
};

const LISTED = {
  message_id: "msg-1a2b3c4d",
  kind: "broadcast",
  from: "alpha",
  preview: "deploy at noon",
  chars: 40,
  created_at: "2026-11-25T12:00:00Z",
  read_at: null,
};

function json(body: unknown, status = 200) {
  return Promise.resolve(new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } }));
}

afterEach(() => vi.unstubAllGlobals());

describe("PeerMessages", () => {
  it("reads another machine's agent's messages on that machine: list, older page and one message", async () => {
    const aimed: [string, string | null][] = [];
    vi.stubGlobal("fetch", vi.fn((url: string, init?: RequestInit) => {
      aimed.push([url.split("?")[0], new Headers(init?.headers).get("X-Repowire-Machine")]);
      if (url.startsWith("/api/messages?") && url.includes("cursor=")) return json({ delivery: "pull", messages: [], next_cursor: null });
      if (url.startsWith("/api/messages?")) return json({ delivery: "pull", messages: [LISTED], next_cursor: "c1" });
      return json({ ...LISTED, text: "deploy at noon" });
    }));
    render(<PeerMessages peer={{ ...PEER, machine: "desk" }} apiBase="/api" target="desk" />);
    expect(await screen.findByText("deploy at noon")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { expanded: false }));
    fireEvent.click(await screen.findByRole("button", { name: /older/i }));
    await waitFor(() => expect(aimed.filter(([u]) => u === "/api/messages")).toHaveLength(2));
    await waitFor(() => expect(aimed.some(([u]) => u === "/api/messages/msg-1a2b3c4d")).toBe(true));
    expect(aimed.every(([, m]) => m === "desk")).toBe(true);
  });

  it("lists the peer's messages and opens one without marking it read", async () => {
    const fetchMock = vi.fn((url: string, _init?: RequestInit) => {
      void _init;
      if (url.startsWith("/api/messages?")) return json({ delivery: "pull", messages: [LISTED] });
      if (url.startsWith("/api/messages/msg-1a2b3c4d?")) return json({ ...LISTED, text: "deploy at noon\nfreeze merges" });
      return json({}, 404);
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<PeerMessages peer={PEER} apiBase="/api" />);

    expect(await screen.findByText("deploy at noon")).toBeTruthy();
    expect(screen.getByText("pull")).toBeTruthy();
    expect(screen.getByLabelText("unread")).toBeTruthy();
    const listURL = fetchMock.mock.calls[0][0] as string;
    expect(listURL).toContain("peer=repow-dev-bbbb");
    expect(listURL).not.toContain("unread=");

    fireEvent.click(screen.getByRole("button", { expanded: false }));
    expect(await screen.findByText(/freeze merges/)).toBeTruthy();
    const opened = fetchMock.mock.calls.map((c) => c[0] as string).find((u) => u.startsWith("/api/messages/msg-1a2b3c4d"));
    // A GET, never POST /messages/{id}/read: the dashboard only looks.
    expect(opened).toContain("peer=repow-dev-bbbb");
    for (const call of fetchMock.mock.calls) {
      expect((call[1] as RequestInit | undefined)?.method ?? "GET").toBe("GET");
      expect(call[0] as string).not.toContain("/read");
    }
  });

  it("filters to unread and says when nothing matches", async () => {
    const fetchMock = vi.fn<(url: string) => Promise<Response>>(() => json({ delivery: "push", messages: [] }));
    vi.stubGlobal("fetch", fetchMock);
    render(<PeerMessages peer={PEER} apiBase="/api" />);
    expect(await screen.findByText(/no messages for/)).toBeTruthy();

    fireEvent.click(screen.getByLabelText("unread only"));
    await waitFor(() => expect(fetchMock.mock.calls.some((c) => (c[0] as string).includes("unread=1"))).toBe(true));
    expect(await screen.findByText(/no unread messages for/)).toBeTruthy();
  });

  it("explains a daemon without a message record", async () => {
    vi.stubGlobal("fetch", vi.fn(() => json({ detail: "unavailable" }, 503)));
    render(<PeerMessages peer={PEER} apiBase="/api" />);
    expect(await screen.findByText("messages are not recorded on this daemon")).toBeTruthy();
  });

  it("keeps the rows on screen when a refresh fails", async () => {
    let fail = false;
    vi.stubGlobal(
      "fetch",
      vi.fn<(url: string) => Promise<Response>>(() => (fail ? json({}, 500) : json({ delivery: "push", messages: [LISTED] }))),
    );
    render(<PeerMessages peer={PEER} apiBase="/api" />);
    expect(await screen.findByText("deploy at noon")).toBeTruthy();
    fail = true;
    fireEvent.click(screen.getByLabelText("Refresh messages"));
    expect(await screen.findByText("Error 500")).toBeTruthy();
    expect(screen.getByText("deploy at noon")).toBeTruthy();
  });

  it("loads older messages from next_cursor", async () => {
    const older = { ...LISTED, message_id: "msg-older", preview: "last week's note", created_at: "2026-11-18T12:00:00Z" };
    const urls: string[] = [];
    vi.stubGlobal("fetch", vi.fn((url: string) => {
      urls.push(url);
      if (url.includes("cursor=m1")) return json({ delivery: "pull", messages: [older], next_cursor: null });
      if (url.startsWith("/api/messages?")) return json({ delivery: "pull", messages: [LISTED], next_cursor: "m1" });
      return json({}, 404);
    }));
    render(<PeerMessages peer={PEER} apiBase="/api" />);
    fireEvent.click(await screen.findByRole("button", { name: /load older messages/i }));
    expect(await screen.findByText(/last week's note/)).toBeInTheDocument();
    expect(screen.getByText(/deploy at noon/)).toBeInTheDocument();
    expect(urls.some((u) => u.includes("cursor=m1") && u.includes("limit=50"))).toBe(true);
    await waitFor(() => expect(screen.queryByRole("button", { name: /load older messages/i })).not.toBeInTheDocument());
  });

  it("says older messages are unavailable from a daemon that does not page", async () => {
    const page = Array.from({ length: 50 }, (_, i) => ({ ...LISTED, message_id: `msg-${i}`, preview: `note ${i}` }));
    vi.stubGlobal("fetch", vi.fn((url: string) => (url.startsWith("/api/messages?") ? json({ delivery: "push", messages: page }) : json({}, 404))));
    render(<PeerMessages peer={PEER} apiBase="/api" />);
    expect(await screen.findByText(/not available from this daemon/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /load older messages/i })).not.toBeInTheDocument();
  });

  it("does not bring back an older page after All, Unread, All", async () => {
    const older = { ...LISTED, message_id: "msg-older", preview: "last week's note" };
    let hold: ((r: Response) => void) | null = null;
    let deferNext = false;
    vi.stubGlobal("fetch", vi.fn((url: string) => {
      if (url.includes("cursor=m1")) {
        if (deferNext) return new Promise<Response>((resolve) => { hold = resolve; });
        return json({ delivery: "pull", messages: [older], next_cursor: null });
      }
      if (url.startsWith("/api/messages?")) return json({ delivery: "pull", messages: [LISTED], next_cursor: "m1" });
      return json({}, 404);
    }));
    render(<PeerMessages peer={PEER} apiBase="/api" />);
    // Settled: load older, then toggle Unread on and off.
    fireEvent.click(await screen.findByRole("button", { name: /load older messages/i }));
    expect(await screen.findByText(/last week's note/)).toBeInTheDocument();
    const toggle = screen.getByRole("checkbox");
    fireEvent.click(toggle);
    fireEvent.click(toggle);
    await waitFor(() => expect(screen.queryByText(/last week's note/)).not.toBeInTheDocument());

    // In flight: the older page answers after the toggles.
    deferNext = true;
    fireEvent.click(await screen.findByRole("button", { name: /load older messages/i }));
    await waitFor(() => expect(hold).not.toBeNull());
    fireEvent.click(toggle);
    fireEvent.click(toggle);
    await screen.findByRole("button", { name: /load older messages/i });
    await act(async () => {
      hold!(new Response(JSON.stringify({ delivery: "pull", messages: [older], next_cursor: null }), { headers: { "Content-Type": "application/json" } }));
    });
    expect(screen.queryByText(/last week's note/)).not.toBeInTheDocument();
  });
});


describe("PeerMessages without labels (a daemon before #832)", () => {
  afterEach(() => vi.unstubAllGlobals());
  it("names the agent by its display name as before, a blank label included", async () => {
    for (const peer of [PEER, { ...PEER, label: "" }]) {
      vi.stubGlobal("fetch", vi.fn(() => json({ delivery: "push", messages: [] })));
      const { unmount } = render(<PeerMessages peer={peer} apiBase="/api" />);
      expect((await screen.findByText(/no messages for/)).textContent).toContain("no messages for beta.");
      unmount();
    }
  });
});
