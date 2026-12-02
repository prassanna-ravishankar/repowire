import { act, render, screen, waitFor, within } from "@testing-library/react";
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
