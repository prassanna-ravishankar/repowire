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

describe("Dashboard reads of the agents (#865)", () => {
  afterEach(() => {
    FakeEventSource.instances = [];
    vi.unstubAllGlobals();
  });

  const row = (peer_id: string, name: string, extra: Record<string, unknown> = {}) =>
    ({ peer_id, name, display_name: name, machine: "laptop", status: "online", role: "agent", circle: "default", ...extra });
  const ONE_MACHINE = { machines: [{ id: "laptop", kind: "daemon", backends: [], capabilities: {}, home: true, self: true }], home_id: "laptop", self: "laptop" };

  /** A daemon whose GET /peers?machines=all answers with `answer(n)` for the nth read. */
  function stubPeers(answer: (n: number) => Response | Promise<Response>) {
    Element.prototype.scrollIntoView = () => {};
    const reads = { count: 0 };
    vi.stubGlobal("EventSource", FakeEventSource);
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (url === "/peers?machines=all") return answer(++reads.count);
      if (url === "/machines") return jsonResponse(ONE_MACHINE);
      if (url.startsWith("/inbox")) return jsonResponse({ items: [] });
      if (url.startsWith("/events")) return jsonResponse([]);
      return jsonResponse({});
    }));
    return reads;
  }

  async function openAgents() {
    render(<Dashboard />);
    const places = (await screen.findAllByRole("navigation", { name: "Places" }))[0];
    fireEvent.click(within(places).getByRole("button", { name: "Agents" }));
  }

  // Waits in act: the page's debounce timers (the conversation's, the agents')
  // fire during them, and their updates must land inside act.
  const settle = (ms: number) => act(async () => { await new Promise((r) => setTimeout(r, ms)); });

  const event = (n: number, type: string, extra: Record<string, unknown> = {}) =>
    FakeEventSource.instances[0].onmessage?.({ data: JSON.stringify({ id: `ev-${n}`, type, timestamp: `2026-12-03T10:00:${String(n % 60).padStart(2, "0")}Z`, ...extra }) });

  it("a read that fails keeps the agents already shown: an overloaded relay never empties the list", async () => {
    const reads = stubPeers((n) => n === 1
      ? jsonResponse({ self: "laptop", peers: [row("p1", "alpha")] })
      : new Response(JSON.stringify({ error: "overloaded, not processed" }), { status: 429 }));
    await openAgents();
    expect(await screen.findByRole("button", { name: /^Open alpha:/ })).toBeInTheDocument();
    act(() => FakeEventSource.instances[0].onopen?.());
    act(() => event(1, "peer_online", { peer_id: "p9" })); // one not listed yet: read again
    await waitFor(() => expect(reads.count).toBe(2));
    await settle(20);
    expect(screen.getByRole("button", { name: /^Open alpha:/ })).toBeInTheDocument();
    expect(screen.queryByText("no agents yet")).toBeNull();
  });

  it("one read at a time: before the first lands Agents is reading, not empty, and what asked meanwhile is one read after it", async () => {
    const release: ((r: Response) => void)[] = [];
    const reads = stubPeers(() => new Promise<Response>((resolve) => { release.push(resolve); }));
    await openAgents();
    await waitFor(() => expect(reads.count).toBe(1));
    expect(screen.getByText("reading agents")).toBeInTheDocument();
    expect(screen.queryByText("no agents yet")).toBeNull();
    act(() => FakeEventSource.instances[0].onopen?.());
    act(() => event(1, "peer_online", { peer_id: "p2" }));
    act(() => event(2, "peer_renamed", { peer_id: "p1" }));
    await settle(400); // past the debounce: still the one read in flight
    expect(reads.count).toBe(1);
    await act(async () => release[0](jsonResponse({ self: "laptop", peers: [row("p1", "alpha")] })));
    await waitFor(() => expect(reads.count).toBe(2));
    await act(async () => release[1](jsonResponse({ self: "laptop", peers: [row("p1", "alpha"), row("p2", "bravo")] })));
    expect(await screen.findByRole("button", { name: /^Open bravo:/ })).toBeInTheDocument();
    await settle(20);
    expect(reads.count).toBe(2);
  });

  it("a status change while a read is in flight is applied, and read once more after it (that read may predate it)", async () => {
    const release: ((r: Response) => void)[] = [];
    const reads = stubPeers((n) => n === 1 ? jsonResponse({ self: "laptop", peers: [row("p1", "alpha")] }) : new Promise<Response>((resolve) => { release.push(resolve); }));
    await openAgents();
    expect(await screen.findByRole("button", { name: /^Open alpha:/ })).toBeInTheDocument();
    act(() => FakeEventSource.instances[0].onopen?.());
    act(() => event(1, "peer_renamed", { peer_id: "p1" }));
    await waitFor(() => expect(reads.count).toBe(2));
    act(() => event(2, "peer_status", { peer_id: "p1", status: "busy", turn_state: "working" }));
    expect(within(screen.getByRole("button", { name: /^Open alpha:/ })).getByTestId("badge-working")).toBeInTheDocument();
    // The read in flight answers from before the change; the one after it has it.
    await act(async () => release[0](jsonResponse({ self: "laptop", peers: [row("p1", "alpha")] })));
    await waitFor(() => expect(reads.count).toBe(3));
    await act(async () => release[1](jsonResponse({ self: "laptop", peers: [row("p1", "alpha", { status: "busy", turn_state: "working" })] })));
    expect(await within(screen.getByRole("button", { name: /^Open alpha:/ })).findByTestId("badge-working")).toBeInTheDocument();
  });

  it("a burst of 20 events costs at most 2 reads; status changes and notices cost none", async () => {
    const reads = stubPeers(() => jsonResponse({ self: "laptop", peers: [row("p1", "alpha"), row("p2", "bravo")] }));
    await openAgents();
    expect(await screen.findByRole("button", { name: /^Open alpha:/ })).toBeInTheDocument();
    await waitFor(() => expect(reads.count).toBe(1));
    act(() => FakeEventSource.instances[0].onopen?.());

    // 20 status changes with their turn (a daemon that sends turn_state): busy
    // and back, for both agents. No read; the rows follow.
    act(() => {
      for (let n = 1; n <= 20; n++) {
        const busy = n % 4 < 2;
        event(n, "peer_status", { peer_id: n % 2 ? "p1" : "p2", status: busy ? "busy" : "online", turn_state: busy ? "working" : "idle" });
      }
      event(21, "peer_status", { peer_id: "p1", status: "busy", turn_state: "working" });
    });
    await settle(400);
    expect(reads.count).toBe(1);
    const alpha = screen.getByRole("button", { name: /^Open alpha:/ });
    expect(within(alpha).getByTestId("badge-working")).toBeInTheDocument();
    act(() => event(22, "peer_offline", { peer_id: "p1" }));
    expect(within(screen.getByRole("button", { name: /^Open alpha:/ })).queryByTestId("badge-working")).toBeNull();
    expect(reads.count).toBe(1);

    // Without turn_state (an older daemon) the row keeps its turn, never a
    // guess, and still costs no read.
    // bravo's last turn was working (event 20); idle, then busy with no turn,
    // keeps idle: a guess would have said working.
    act(() => event(23, "peer_status", { peer_id: "p2", status: "online", turn_state: "idle" }));
    act(() => event(24, "peer_status", { peer_id: "p2", status: "busy" }));
    await settle(400);
    expect(reads.count).toBe(1);
    const bravo = screen.getByRole("button", { name: /^Open bravo:/ });
    expect(within(bravo).queryByTestId("badge-working")).toBeNull();
    expect(within(bravo).getByTestId("badge-online")).toBeInTheDocument();

    // Notices (a contradiction, an agent not addressable) cost nothing.
    act(() => {
      event(25, "peer_contradiction", { peer_id: "p1" });
      event(26, "peer_not_addressable", { peer_id: "p2" });
      event(27, "offline_peer_still_has_runtime_evidence", { peer_id: "p1" });
    });
    await settle(400);
    expect(reads.count).toBe(1);

    // 20 changes in who is listed: coalesced into one read (two at most).
    const before = reads.count;
    act(() => {
      for (let n = 30; n < 50; n++) event(n, n % 2 ? "peer_renamed" : "peer_updated", { peer_id: "p2" });
    });
    await waitFor(() => expect(reads.count).toBeGreaterThan(before));
    await settle(400);
    expect(reads.count - before).toBeLessThanOrEqual(2);
  });
});

/** One page-owned response supplies the picker and Forward capability (#855). */
describe("Dashboard conversations ownership", () => {
  afterEach(() => {
    FakeEventSource.instances = [];
    vi.unstubAllGlobals();
  });

  const NOTE = { id: "inb-shared", source: "inbox", kind: "message", type: "message", peer: "p1",
    from: { peer_id: "p1", name: "alpha", role: "agent" }, to: { name: "human", role: "human" },
    excerpt: "shared response", created_at: "2026-12-04T10:00:00Z", unread: false };
  const response = (name: string, forward: boolean) => jsonResponse({
    conversations: [{ peer: "remote-opaque", display_name: name,
      remote: { machine: "desk", peer_id: "p-remote", address: "p-remote@desk" }, unread_count: 0, open_asks_count: 0 }],
    capabilities: { forward },
  });

  function stubConversations(answer: (n: number) => Response | Promise<Response>) {
    Element.prototype.scrollIntoView = () => {};
    const reads = { count: 0 };
    vi.stubGlobal("EventSource", FakeEventSource);
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (url === "/conversations") return answer(++reads.count);
      if (url.startsWith("/conversation?")) return jsonResponse({ items: [NOTE], older: null, newer: null, open_asks: [] });
      if (url.startsWith("/peers")) return jsonResponse({ peers: [
        { peer_id: "p1", name: "alpha", role: "agent", status: "online", addressable: true },
      ] });
      if (url === "/machines") return jsonResponse({ machines: [] });
      if (url.startsWith("/inbox")) return jsonResponse({ items: [] });
      if (url.startsWith("/events")) return jsonResponse([]);
      throw new Error(`Unexpected request: ${url}`);
    }));
    return reads;
  }

  async function picker() {
    if (!screen.queryByRole("listbox", { name: "Talking to" })) fireEvent.click(screen.getByTestId("talking-to"));
    return screen.findByRole("listbox", { name: "Talking to" });
  }
  const event = (id: string) => FakeEventSource.instances[0].onmessage?.({ data: JSON.stringify({
    id, type: "conversation_item", timestamp: "2026-12-04T10:00:00Z",
  }) });

  it("reads once for picker and capability, keeping its owner across tab switches", async () => {
    const reads = stubConversations(() => response("remote-alpha", true));
    render(<Dashboard />);
    expect(await screen.findByRole("button", { name: /^Forward:/ })).toBeInTheDocument();
    expect((await picker()).textContent).toContain("remote-alpha");
    expect(reads.count).toBe(1);
    const places = screen.getAllByRole("navigation", { name: "Places" })[0];
    fireEvent.click(within(places).getByRole("button", { name: "Agents" }));
    fireEvent.click(within(places).getByRole("button", { name: "Conversation" }));
    expect((await picker()).textContent).toContain("remote-alpha");
    expect(reads.count).toBe(1);
  });

  it("rereads once per conversation refresh and fences an older response for both consumers", async () => {
    const pending: ((r: Response) => void)[] = [];
    const reads = stubConversations(() => new Promise<Response>((resolve) => pending.push(resolve)));
    render(<Dashboard />);
    await waitFor(() => expect(reads.count).toBe(1));
    act(() => event("refresh-1"));
    await waitFor(() => expect(reads.count).toBe(2));
    await act(async () => pending[1](response("new-remote", true)));
    expect(await screen.findByRole("button", { name: /^Forward:/ })).toBeInTheDocument();
    expect((await picker()).textContent).toContain("new-remote");
    await act(async () => pending[0](response("old-remote", false)));
    expect((await picker()).textContent).not.toContain("old-remote");
    expect(screen.getByRole("button", { name: /^Forward:/ })).toBeInTheDocument();
    expect(reads.count).toBe(2);
    act(() => event("refresh-2"));
    await waitFor(() => expect(reads.count).toBe(3));
    await act(async () => pending[2](response("latest-remote", false)));
    expect((await picker()).textContent).toContain("latest-remote");
    expect(screen.queryByRole("button", { name: /^Forward:/ })).toBeNull();
  });

  it("reconnect refreshes once and failed reads retain last successful rows and capability", async () => {
    const reads = stubConversations((n) => n === 1 ? response("last-good", true)
      : new Response("unavailable", { status: 503 }));
    render(<Dashboard />);
    expect(await screen.findByRole("button", { name: /^Forward:/ })).toBeInTheDocument();
    expect((await picker()).textContent).toContain("last-good");
    act(() => FakeEventSource.instances[0].onopen?.());
    act(() => FakeEventSource.instances[0].onerror?.());
    await waitFor(() => expect(FakeEventSource.instances).toHaveLength(2), { timeout: 3000 });
    await act(async () => FakeEventSource.instances[1].onopen?.());
    await waitFor(() => expect(reads.count).toBe(2));
    expect((await picker()).textContent).toContain("last-good");
    expect(screen.getByRole("button", { name: /^Forward:/ })).toBeInTheDocument();
  });
});
