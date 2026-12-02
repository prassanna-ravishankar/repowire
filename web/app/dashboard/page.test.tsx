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
        if (url === "/peers") return jsonResponse({ peers: [] });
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

  function stubMesh(desk: () => Response) {
    vi.stubGlobal("EventSource", FakeEventSource);
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string, init?: RequestInit) => {
        const aimed = new Headers(init?.headers).get("X-Repowire-Machine");
        if (url === "/machines") return jsonResponse(MACHINES);
        if (url === "/peers") return aimed === "desk" ? desk() : jsonResponse({ peers: [agent("here-1", "laptop")] });
        if (url.startsWith("/inbox")) return jsonResponse({ items: [] });
        if (url.startsWith("/events")) return jsonResponse([]);
        return jsonResponse({});
      }),
    );
  }

  it("says when a machine still online could not be read, instead of dropping it silently", async () => {
    stubMesh(() => new Response(JSON.stringify({ error: "boom" }), { status: 500 }));
    render(<Dashboard />);
    expect((await screen.findByTestId("machines-unread")).textContent).toBe(
      "Could not read the agents on desk just now; they show as last read.",
    );
  });

  it("a machine reported offline gives no rows and no notice", async () => {
    stubMesh(() => new Response(JSON.stringify({ error: "machine_offline" }), { status: 404 }));
    render(<Dashboard />);
    await waitFor(() => expect(vi.mocked(fetch).mock.calls.some(([, init]) => new Headers(init?.headers).get("X-Repowire-Machine") === "desk")).toBe(true));
    expect(screen.queryByTestId("machines-unread")).toBeNull();
  });

  it("a daemon without /machines is one machine: its agents (rows naming their host) are local", async () => {
    vi.stubGlobal("EventSource", FakeEventSource);
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (url === "/machines") return new Response("404 page not found", { status: 404 });
      if (url === "/peers") return jsonResponse({ peers: [agent("here-1", "my-laptop.local"), agent("here-2", "my-laptop.local")] });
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
      if (url === "/peers") return jsonResponse({ peers: [agent("here-1", "my-laptop.local"), agent("boxed", "3f9c2a1b7d0e")] });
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

  it("the broadcast counts only this machine's agents, the ones /broadcast reaches", async () => {
    stubMesh(() => jsonResponse({ peers: [agent("far-1", "desk")] }));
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

