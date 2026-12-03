import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import Dashboard from "./page";

class FakeEventSource {
  static instances: FakeEventSource[] = [];
  url: string;
  onopen: (() => void) | null = null;
  onmessage: ((e: { data: string }) => void) | null = null;
  onerror: (() => void) | null = null;
  constructor(url: string) {
    this.url = url;
    FakeEventSource.instances.push(this);
  }
  close() {}
}

function jsonResponse(body: unknown): Response {
  return new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
}

describe("Dashboard inbox", () => {
  afterEach(() => {
    FakeEventSource.instances = [];
    vi.unstubAllGlobals();
  });

  it("rereads the inbox after a reconnect even when no inbox event is replayed", async () => {
    // The ask is answered on another surface while the dashboard is
    // disconnected, and the answer's event is outside the replay window.
    Element.prototype.scrollIntoView = () => {}; // jsdom has no layout
    let readElsewhere = false;
    const inboxFetches: string[] = [];
    vi.stubGlobal("EventSource", FakeEventSource);
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string) => {
        if (url.startsWith("/inbox?")) {
          inboxFetches.push(url);
          const ask = { id: "inb-1", direction: "in", kind: "ask", from: "orchestrator", text: "deploy?", correlation_id: "ask-1",
            created_at: "2026-10-13T10:00:00Z", read: readElsewhere, replied: readElsewhere };
          return jsonResponse({ items: url.includes("needs_reply=1") && readElsewhere ? [] : [ask] });
        }
        if (url.startsWith("/peers")) return jsonResponse({ peers: [] });
        if (url.startsWith("/events")) return jsonResponse([{ id: "ev-1", type: "peer_online", timestamp: "2026-10-13T10:00:00Z" }]);
        return jsonResponse({});
      }),
    );

    render(<Dashboard />);
    // The badge is the needs-you count, as on every surface.
    expect(await screen.findByRole("button", { name: "Inbox, 1 needs you" })).toBeInTheDocument();
    act(() => FakeEventSource.instances[0].onopen?.());
    const before = inboxFetches.length;

    act(() => FakeEventSource.instances[0].onerror?.());
    readElsewhere = true;
    await waitFor(() => expect(FakeEventSource.instances).toHaveLength(2), { timeout: 3000 });
    act(() => FakeEventSource.instances[1].onopen?.());

    await waitFor(() => expect(inboxFetches.length).toBeGreaterThan(before));
    // The top bar's places (the phone's tab bar repeats them).
    const places = (await screen.findAllByRole("navigation", { name: "Places" }))[0];
    expect(await within(places).findByRole("button", { name: "Inbox" })).toBeInTheDocument();
    // Inbox | Conversation | Agents, and the dashboard opens on Conversation.
    expect(within(places).getAllByRole("button").map((b) => b.textContent)).toEqual(["Inbox", "Conversation", "Agents"]);
    expect(within(places).getByRole("button", { name: "Conversation" })).toHaveAttribute("aria-current", "page");
  });
});

describe("Dashboard across machines", () => {
  afterEach(() => {
    FakeEventSource.instances = [];
    vi.unstubAllGlobals();
  });

  const MACHINES = {
    machines: [
      { id: "laptop", kind: "daemon", backends: [], capabilities: {}, home: true, self: true },
      { id: "desk", kind: "daemon", backends: [], capabilities: {} },
    ],
    home_id: "laptop",
    self: "laptop",
  };
  const agent = (peer_id: string, machine: string) =>
    ({ peer_id, name: peer_id, display_name: peer_id, machine, status: "online", role: "agent", circle: "default" });

  // Home's daemon as GET /peers?machines=all answers: its own rows, desk's
  // rows marked desk, desk in partial when it could not read it, nothing
  // from desk when desk went offline.
  function stubMesh(desk: { rows: ReturnType<typeof agent>[] } | "offline" | "unreadable") {
    vi.stubGlobal("EventSource", FakeEventSource);
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string) => {
        if (url === "/machines") return jsonResponse(MACHINES);
        if (url === "/peers?machines=all") {
          const far = typeof desk === "object" ? desk.rows : [];
          return jsonResponse({ self: "laptop", peers: [agent("here-1", "laptop"), ...far], ...(desk === "unreadable" ? { partial: ["desk"] } : {}) });
        }
        if (url.startsWith("/inbox")) return jsonResponse({ items: [] });
        if (url.startsWith("/events")) return jsonResponse([]);
        return jsonResponse({});
      }),
    );
  }

  it("says when a machine still online could not be read, instead of dropping it silently", async () => {
    stubMesh("unreadable");
    render(<Dashboard />);
    expect((await screen.findByTestId("machines-unread")).textContent).toBe(
      "Could not read the agents on desk just now; they show as last read.",
    );
  });

  it("a machine reported offline gives no rows and no notice", async () => {
    stubMesh("offline");
    render(<Dashboard />);
    await waitFor(() => expect(vi.mocked(fetch).mock.calls.some(([url]) => url === "/peers?machines=all")).toBe(true));
    expect(screen.queryByTestId("machines-unread")).toBeNull();
  });

  it("a daemon without /machines is one machine: its agents (rows naming their host) are local", async () => {
    vi.stubGlobal("EventSource", FakeEventSource);
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (url === "/machines") return new Response("404 page not found", { status: 404 });
      if (url.startsWith("/peers")) return jsonResponse({ peers: [agent("here-1", "my-laptop.local"), agent("here-2", "my-laptop.local")] });
      if (url.startsWith("/inbox")) return jsonResponse({ items: [] });
      if (url.startsWith("/events")) return jsonResponse([]);
      return jsonResponse({});
    }));
    render(<Dashboard />);
    const places = (await screen.findAllByRole("navigation", { name: "Places" }))[0];
    fireEvent.click(within(places).getByRole("button", { name: "Agents" }));
    expect((await screen.findAllByText(/here-1/)).length).toBeGreaterThan(0);
    fireEvent.click(await screen.findByRole("button", { name: "More" }));
    fireEvent.click(await screen.findByRole("menuitem", { name: "Broadcast to the mesh…" }));
    const audience = await screen.findByRole("list", { name: "broadcast audience" });
    expect(audience.textContent).toContain("here-1");
    expect(audience.textContent).toContain("here-2");
  });

  it("home's agents are this machine's whatever host name their rows give (a container names its own)", async () => {
    vi.stubGlobal("EventSource", FakeEventSource);
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (url === "/machines") return jsonResponse({ machines: [{ id: "laptop", kind: "daemon", backends: [], capabilities: { conversation: true }, home: true, self: true }], home_id: "laptop", self: "laptop" });
      if (url.startsWith("/peers")) return jsonResponse({ peers: [agent("here-1", "my-laptop.local"), agent("boxed", "3f9c2a1b7d0e")] });
      if (url.startsWith("/inbox")) return jsonResponse({ items: [] });
      if (url.startsWith("/events")) return jsonResponse([]);
      return jsonResponse({});
    }));
    render(<Dashboard />);
    const places = (await screen.findAllByRole("navigation", { name: "Places" }))[0];
    fireEvent.click(within(places).getByRole("button", { name: "Agents" }));
    expect((await screen.findAllByText(/boxed/)).length).toBeGreaterThan(0);
    fireEvent.click(await screen.findByRole("button", { name: "More" }));
    fireEvent.click(await screen.findByRole("menuitem", { name: "Broadcast to the mesh…" }));
    const audience = await screen.findByRole("list", { name: "broadcast audience" });
    expect(audience.textContent).toContain("here-1");
    expect(audience.textContent).toContain("boxed");
  });

  it("with home unreachable, the machines still online are read directly and their agents stay listed", async () => {
    vi.stubGlobal("EventSource", FakeEventSource);
    const homeOffline = { error: "home_offline", home_id: "laptop", home_seen_at: "2026-12-03T10:00:00Z", machines: ["desk"] };
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      const aimed = new Headers(init?.headers).get("X-Repowire-Machine");
      if (url === "/peers" && aimed === "desk") return jsonResponse({ peers: [{ ...agent("far-1", "desk"), label: "Far 1", remote_name: "far-1@desk", remote_label: "Far 1 on desk" }] });
      if (url === "/machines" || url.startsWith("/peers")) return new Response(JSON.stringify(homeOffline), { status: 503 });
      if (url.startsWith("/inbox")) return new Response(JSON.stringify(homeOffline), { status: 503 });
      if (url.startsWith("/events")) return jsonResponse([]);
      return jsonResponse({});
    }));
    render(<Dashboard />);
    const places = (await screen.findAllByRole("navigation", { name: "Places" }))[0];
    fireEvent.click(within(places).getByRole("button", { name: "Agents" }));
    expect((await screen.findAllByText(/Far 1 on desk/)).length).toBeGreaterThan(0);
  });

  it("the broadcast counts only this machine's agents, the ones /broadcast reaches", async () => {
    stubMesh({ rows: [agent("far-1", "desk")] });
    render(<Dashboard />);
    const places = (await screen.findAllByRole("navigation", { name: "Places" }))[0];
    fireEvent.click(within(places).getByRole("button", { name: "Agents" }));
    expect((await screen.findAllByText(/far-1/)).length).toBeGreaterThan(0);
    fireEvent.click(await screen.findByRole("button", { name: "More" }));
    fireEvent.click(await screen.findByRole("menuitem", { name: "Broadcast to the mesh…" }));
    const audience = await screen.findByRole("list", { name: "broadcast audience" });
    expect(audience.textContent).toContain("here-1");
    expect(audience.textContent).not.toContain("far-1");
  });
});


describe("Dashboard forward", () => {
  afterEach(() => {
    FakeEventSource.instances = [];
    vi.unstubAllGlobals();
  });

  const NOTE = { id: "inb-9", source: "inbox", kind: "message", type: "message", peer: "orch-1", peer_name: "orchestrator",
    from: { peer_id: "orch-1", name: "orchestrator", role: "agent" }, to: { name: "human", role: "human" },
    excerpt: "the release is tagged", text: "the release is tagged", created_at: "2026-12-03T10:00:00Z", unread: false };

  function stubDaemon(capabilities: Record<string, boolean> | undefined) {
    Element.prototype.scrollIntoView = () => {};
    vi.stubGlobal("EventSource", FakeEventSource);
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string) => {
        if (url.startsWith("/peers")) return jsonResponse({ peers: [
          { peer_id: "orch-1", name: "orchestrator", display_name: "orchestrator", status: "online", role: "agent", circle: "default" },
          { peer_id: "rev-1", name: "reviewer", display_name: "reviewer", status: "online", role: "agent", circle: "default" },
        ] });
        if (url === "/conversations") return jsonResponse({ conversations: [], ...(capabilities ? { capabilities } : {}) });
        if (url.startsWith("/conversation?")) return jsonResponse({ items: [NOTE], older: null, newer: null, open_asks: [] });
        if (url.startsWith("/inbox")) return jsonResponse({ items: [] });
        if (url.startsWith("/events")) return jsonResponse([]);
        return jsonResponse({});
      }),
    );
  }

  it("offers Forward when the daemon says it forwards", async () => {
    stubDaemon({ forward: true, outbound_state: true });
    render(<Dashboard />);
    expect(await screen.findByText("the release is tagged")).toBeInTheDocument();
    expect(await screen.findByRole("button", { name: /^Forward:/ })).toBeInTheDocument();
  });

  it("lists another machine's agent in Forward as its daemon names it, the machine once", async () => {
    Element.prototype.scrollIntoView = () => {};
    vi.stubGlobal("EventSource", FakeEventSource);
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (url === "/peers?machines=all") return jsonResponse({ self: "laptop", peers: [
        { peer_id: "orch-1", name: "orchestrator", display_name: "orchestrator", status: "online", role: "agent", circle: "default", machine: "laptop" },
        { peer_id: "bob-1", name: "bob@desk", display_name: "bob@desk", status: "online", role: "agent", circle: "default", machine: "desk", address: "bob-1@desk" },
      ] });
      if (url === "/conversations") return jsonResponse({ conversations: [], capabilities: { forward: true, outbound_state: true } });
      if (url.startsWith("/conversation?")) return jsonResponse({ items: [NOTE], older: null, newer: null, open_asks: [] });
      if (url.startsWith("/inbox")) return jsonResponse({ items: [] });
      if (url.startsWith("/events")) return jsonResponse([]);
      return jsonResponse({});
    }));
    render(<Dashboard />);
    fireEvent.click(await screen.findByRole("button", { name: /^Forward:/ }));
    const options = Array.from((await screen.findByLabelText("Forward to") as HTMLSelectElement).options).map((o) => o.textContent ?? "");
    // A list names it (bob@desk, its daemon's display name), the machine once.
    expect(options.some((o) => o === "bob@desk")).toBe(true);
    expect(options.some((o) => o.includes("@desk@desk"))).toBe(false);
  });

  it("offers no Forward when the daemon does not forward (forward false, or no capabilities: an older daemon)", async () => {
    for (const caps of [{ forward: false, outbound_state: true }, undefined]) {
      stubDaemon(caps);
      const { unmount } = render(<Dashboard />);
      expect(await screen.findByText("the release is tagged")).toBeInTheDocument();
      // The daemon has answered /conversations: the item is in, Forward stays out.
      await waitFor(() => expect((globalThis.fetch as unknown as { mock: { calls: string[][] } }).mock.calls.some(([u]) => u === "/conversations")).toBe(true));
      await new Promise((r) => setTimeout(r, 20));
      expect(screen.queryByRole("button", { name: /^Forward:/ })).toBeNull();
      unmount();
      vi.unstubAllGlobals();
    }
  });
});

describe("Dashboard first load of the agents (#865)", () => {
  afterEach(() => {
    FakeEventSource.instances = [];
    vi.unstubAllGlobals();
  });

  it("keeps a read's agents when a newer read fails: an overloaded relay never leaves the list empty", async () => {
    Element.prototype.scrollIntoView = () => {};
    let releaseFirst: (r: Response) => void = () => {};
    let peerReads = 0;
    vi.stubGlobal("EventSource", FakeEventSource);
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (url === "/peers?machines=all") {
        peerReads += 1;
        // The first read is slow; the one a replayed event starts meanwhile is refused (crossmachine 429).
        if (peerReads === 1) return new Promise<Response>((resolve) => { releaseFirst = resolve; });
        return new Response(JSON.stringify({ error: "overloaded, not processed" }), { status: 429 });
      }
      if (url === "/machines") return jsonResponse({ machines: [{ id: "laptop", kind: "daemon", backends: [], capabilities: {}, home: true, self: true }], home_id: "laptop", self: "laptop" });
      if (url.startsWith("/inbox")) return jsonResponse({ items: [] });
      if (url.startsWith("/events")) return jsonResponse([]);
      return jsonResponse({});
    }));
    render(<Dashboard />);
    const places = (await screen.findAllByRole("navigation", { name: "Places" }))[0];
    fireEvent.click(within(places).getByRole("button", { name: "Agents" }));
    await waitFor(() => expect(peerReads).toBe(1));
    act(() => FakeEventSource.instances[0].onopen?.());
    act(() => FakeEventSource.instances[0].onmessage?.({ data: JSON.stringify({ id: "ev-1", type: "peer_online", timestamp: "2026-12-03T10:00:00Z" }) }));
    await waitFor(() => expect(peerReads).toBe(2));
    await act(async () => releaseFirst(jsonResponse({ self: "laptop", peers: [{ peer_id: "p1", name: "alpha", display_name: "alpha", machine: "laptop", status: "online", role: "agent", circle: "default" }] })));
    expect(await screen.findByRole("button", { name: /^Open alpha:/ })).toBeInTheDocument();
    expect(screen.queryByText("no agents yet")).toBeNull();
  });

  it("an older read that lands after a newer one does not overwrite it; before any lands, Agents is reading, not empty", async () => {
    Element.prototype.scrollIntoView = () => {};
    const release: ((r: Response) => void)[] = [];
    vi.stubGlobal("EventSource", FakeEventSource);
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (url === "/peers?machines=all") return new Promise<Response>((resolve) => { release.push(resolve); });
      if (url === "/machines") return jsonResponse({ machines: [{ id: "laptop", kind: "daemon", backends: [], capabilities: {}, home: true, self: true }], home_id: "laptop", self: "laptop" });
      if (url.startsWith("/inbox")) return jsonResponse({ items: [] });
      if (url.startsWith("/events")) return jsonResponse([]);
      return jsonResponse({});
    }));
    const row = (peer_id: string, name: string) => ({ peer_id, name, display_name: name, machine: "laptop", status: "online", role: "agent", circle: "default" });
    render(<Dashboard />);
    const places = (await screen.findAllByRole("navigation", { name: "Places" }))[0];
    fireEvent.click(within(places).getByRole("button", { name: "Agents" }));
    await waitFor(() => expect(release).toHaveLength(1));
    expect(screen.getByText("reading agents")).toBeInTheDocument();
    expect(screen.queryByText("no agents yet")).toBeNull();
    act(() => FakeEventSource.instances[0].onopen?.());
    act(() => FakeEventSource.instances[0].onmessage?.({ data: JSON.stringify({ id: "ev-1", type: "peer_online", timestamp: "2026-12-03T10:00:00Z" }) }));
    await waitFor(() => expect(release).toHaveLength(2));
    // The newer read lands first, with bravo; the older one, with alpha only, lands after it.
    await act(async () => release[1](jsonResponse({ self: "laptop", peers: [row("p1", "alpha"), row("p2", "bravo")] })));
    expect(await screen.findByRole("button", { name: /^Open bravo:/ })).toBeInTheDocument();
    await act(async () => release[0](jsonResponse({ self: "laptop", peers: [row("p1", "alpha")] })));
    await new Promise((r) => setTimeout(r, 20));
    expect(screen.getByRole("button", { name: /^Open bravo:/ })).toBeInTheDocument();
  });
});
