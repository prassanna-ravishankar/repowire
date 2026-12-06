import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { PeerView, userTurnView, type Provenance } from "./PeerView";
import { __resetProtectionForTests, getFrozenThread, isProtected } from "../lib/protection";
import { __resetDraftsForTests, getDraftFiles, getDraftText, setDraftFiles, setDraftText } from "../lib/drafts";
import { __resetHistoryForTests, getHistory, pushHistory } from "../lib/history";
import type { Event, InboxItem, Peer } from "../types";

/** The "i" view's Advanced section, where the web-only actions are. */
function openAdvanced() {
  fireEvent.click(screen.getByRole("button", { name: "Agent info" }));
  fireEvent.click(screen.getByText("Advanced"));
}

/** The thread's search, behind Advanced. */
function openSearch() {
  openAdvanced();
  fireEvent.click(screen.getByRole("button", { name: "Search the thread" }));
}


/** The composer's "+": Schedule. */
function openSchedule() {
  fireEvent.click(screen.getByRole("button", { name: "More options" }));
  fireEvent.click(screen.getByRole("menuitemcheckbox", { name: /Schedule/ }));
}


const PEER: Peer = {
  peer_id: "peer-1",
  name: "alice",
  display_name: "alice",
  status: "online",
  machine: "host",
  path: "/tmp/alice",
  circle: "default",
};

const OTHER: Peer = {
  ...PEER,
  peer_id: "peer-2",
  name: "bob",
  display_name: "bob",
  path: "/tmp/bob",
};

function chatTurn(id: string, text: string, ts: string, peerId = PEER.peer_id): Event {
  return {
    id,
    type: "chat_turn",
    timestamp: ts,
    peer_id: peerId,
    role: "assistant",
    text,
  };
}

const scrollSpy = vi.fn();

// The transcript answers (empty) and everything else stays pending: a jump
// scrolls only once the thread has loaded.
function stubTranscript(turns: unknown[] = []) {
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL) =>
      String(input).includes("/transcript")
        ? Promise.resolve(new Response(JSON.stringify({ turns, next_before: null }), { status: 200 }))
        : new Promise<Response>(() => {}),
    ),
  );
}

beforeEach(() => {
  Element.prototype.scrollIntoView = scrollSpy;
  scrollSpy.mockClear();
  __resetProtectionForTests();
  __resetDraftsForTests();
  __resetHistoryForTests();
  vi.stubGlobal(
    "fetch",
    vi.fn(() => new Promise<Response>(() => {})),
  );
});

afterEach(() => {
  __resetProtectionForTests();
  __resetDraftsForTests();
  __resetHistoryForTests();
  vi.unstubAllGlobals();
});

describe("PeerView lifecycle controls", () => {
  it("confirms and unregisters the selected peer by immutable id", async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input) === "/peers/peer-1" && init?.method === "DELETE") {
        return new Response(null, { status: 204 });
      }
      return new Promise<Response>(() => {});
    });
    const confirmMock = vi.fn(() => true);
    const onClose = vi.fn();
    const onSent = vi.fn();
    vi.stubGlobal("fetch", fetchMock);
    vi.stubGlobal("confirm", confirmMock);

    render(
      <PeerView
        peer={PEER}
        events={[]}
        apiBase=""
        onClose={onClose}
        onSent={onSent}
      />,
    );

    openAdvanced();
    fireEvent.click(screen.getByRole("button", { name: "Unregister agent" }));

    expect(confirmMock).toHaveBeenCalledWith(expect.stringContaining("retires the current peer identity"));
    await waitFor(() => {
      expect(fetchMock).toHaveBeenCalledWith("/peers/peer-1", {
        method: "DELETE",
        credentials: "include",
      });
      expect(onSent).toHaveBeenCalledOnce();
      expect(onClose).toHaveBeenCalledOnce();
    });
  });

  it("restarts the peer and shows the manual command when it fails", async () => {
    const failed = {
      outcome: "failed",
      restart_id: "rst-1",
      stage: "register",
      resume_mode: "resumed",
      warnings: [],
      needs_manual_relaunch: true,
      would_run: { manual: "cd /tmp/alice && claude --resume s1" },
      failed: { stage: "launch", reason: "launch_failed", hint: "respawn-pane failed" },
    };
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input) === "/peers/peer-1/restart" && init?.method === "POST") {
        expect(JSON.parse(String(init.body))).toEqual({ wait: false });
        return new Response(JSON.stringify(failed), { status: 200 });
      }
      return new Promise<Response>(() => {});
    });
    const confirmMock = vi.fn(() => true);
    vi.stubGlobal("fetch", fetchMock);
    vi.stubGlobal("confirm", confirmMock);

    render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);
    openAdvanced();
    fireEvent.click(screen.getByRole("button", { name: "Restart agent" }));

    expect(confirmMock).toHaveBeenCalledWith(expect.stringContaining("relaunched with resume"));
    expect(await screen.findByText(/needs manual relaunch: launch \/ launch_failed/)).toBeTruthy();
    expect(screen.getByText("cd /tmp/alice && claude --resume s1")).toBeTruthy();
  });

  // A description draft never follows the view to another peer: switching
  // peers closes the editor, so Enter cannot save a's draft as b's (#215).
  it("closes the description editor when the view switches peer", () => {
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>(() => {})));
    const { rerender } = render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);
    openAdvanced();
    fireEvent.click(screen.getByRole("button", { name: "Edit agent description" }));
    fireEvent.change(screen.getByLabelText("Peer description"), { target: { value: "alice's task" } });
    rerender(<PeerView peer={OTHER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);
    expect(screen.queryByLabelText("Peer description")).toBeNull();
  });

  it("keeps close-view non-destructive", () => {
    const onClose = vi.fn();
    render(<PeerView peer={PEER} events={[]} apiBase="" onClose={onClose} onSent={() => {}} />);

    fireEvent.click(screen.getByRole("button", { name: "Back to agents" }));

    expect(onClose).toHaveBeenCalledOnce();
    expect(fetch).not.toHaveBeenCalledWith(
      expect.stringContaining("/peers/"),
      expect.objectContaining({ method: "DELETE" }),
    );
  });
});

describe("PeerView backend forking", () => {
  it("offers a non-destructive fork for a pane-less native peer", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      if (String(input) === "/spawn/config") {
        return new Response(JSON.stringify({ commands: { codex: "codex", "claude-code": "claude" } }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      return new Promise<Response>(() => {});
    }));
    render(
      <PeerView
        peer={{ ...PEER, backend: "codex", pane_id: null }}
        events={[]}
        apiBase=""
        onClose={() => {}}
        onSent={() => {}}
      />,
    );

    expect(await (openAdvanced(), screen.findByRole("combobox", { name: "Fork to backend" }))).toBeInTheDocument();
  });

  it("targets the immutable peer id and shows a rejected fork inline", async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url === "/spawn/config") {
        return new Response(JSON.stringify({ commands: { codex: "codex", "claude-code": "claude" } }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      if (url === "/peers/peer-1/fork-backend" && init?.method === "POST") {
        return new Response(JSON.stringify({ detail: { hint: "Backend command is not configured." } }), {
          status: 409,
          headers: { "Content-Type": "application/json" },
        });
      }
      return new Promise<Response>(() => {});
    });
    vi.stubGlobal("fetch", fetchMock);

    render(
      <PeerView
        peer={{ ...PEER, backend: "codex", pane_id: "%7" }}
        events={[]}
        apiBase=""
        onClose={() => {}}
        onSent={() => {}}
      />,
    );

    const select = await (openAdvanced(), screen.findByRole("combobox", { name: "Fork to backend" }));
    fireEvent.change(select, { target: { value: "claude-code" } });

    expect(await screen.findByRole("alert")).toHaveTextContent("Backend command is not configured.");
    expect(fetchMock).toHaveBeenCalledWith(
      "/peers/peer-1/fork-backend",
      expect.objectContaining({
        method: "POST",
        body: JSON.stringify({ new_backend: "claude-code" }),
      }),
    );
  });

  it("reports a successful fork and refreshes the roster", async () => {
    const onSent = vi.fn();
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input) === "/spawn/config") {
        return new Response(JSON.stringify({ commands: { codex: "codex", pi: "pi" } }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      if (String(input) === "/peers/peer-1/fork-backend" && init?.method === "POST") {
        return new Response(JSON.stringify({ display_name: "project-pi", registration_state: "pending_hook" }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      return new Promise<Response>(() => {});
    }));

    render(<PeerView peer={{ ...PEER, backend: "codex", pane_id: null }} events={[]} apiBase="" onClose={() => {}} onSent={onSent} />);

    fireEvent.change(await (openAdvanced(), screen.findByRole("combobox", { name: "Fork to backend" })), { target: { value: "pi" } });

    expect(await screen.findByRole("status")).toHaveTextContent("Forked project-pi; source is still running.");
    expect(onSent).toHaveBeenCalledOnce();
  });
});

describe("PeerView session protection", () => {
  it("renders persisted transcript turns in the primary chat timeline", async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      if (String(input).includes("/spawn/config")) return new Promise<Response>(() => {});
      return new Response(
        JSON.stringify({
          turns: [
            {
              role: "assistant",
              text: "persisted answer",
              timestamp: "2025-01-01T00:00:00Z",
              session_id: "session-a",
              turn_id: "turn-a",
              tool_calls: [],
            },
          ],
          next_before: null,
        }),
        { status: 200 },
      );
    });
    vi.stubGlobal("fetch", fetchMock);

    render(
      <PeerView
        peer={{ ...PEER, metadata: { hook_session_id: "session-a" } }}
        events={[]}
        apiBase=""
        onClose={() => {}}
        onSent={() => {}}
      />,
    );

    expect(await screen.findByText("persisted answer")).toBeInTheDocument();
    await waitFor(() => {
      expect(fetchMock).toHaveBeenCalledWith(
        expect.stringContaining("session_id=session-a"),
        expect.any(Object),
      );
    });
  });

  it("keeps active session sticky after choosing newest realtime session", async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      if (String(input).includes("/spawn/config")) return new Promise<Response>(() => {});
      return new Response(JSON.stringify({ turns: [], next_before: null }), { status: 200 });
    });
    vi.stubGlobal("fetch", fetchMock);
    const liveS1 = {
      ...chatTurn("s1-final", "session one", "2025-01-01T00:00:02Z"),
      session_id: "s1",
      turn_id: "t1",
    };
    const lateOlder = {
      ...chatTurn("s0-final", "older session", "2025-01-01T00:00:01Z"),
      session_id: "s0",
      turn_id: "t0",
    };

    const { rerender } = render(
      <PeerView peer={PEER} events={[liveS1]} apiBase="" onClose={() => {}} onSent={() => {}} />,
    );
    expect(await screen.findByText("session one")).toBeInTheDocument();
    await waitFor(() => {
      expect(fetchMock.mock.calls.some((call) => String(call[0]).includes("session_id=s1"))).toBe(true);
    });

    rerender(<PeerView peer={PEER} events={[lateOlder, liveS1]} apiBase="" onClose={() => {}} onSent={() => {}} />);
    expect(screen.getByText("session one")).toBeInTheDocument();
    expect(screen.queryByText("older session")).not.toBeInTheDocument();
  });

  it("does not let delayed transcript discovery overwrite realtime session fallback", async () => {
    let resolveDiscovery: (response: Response) => void = () => {};
    const discovery = new Promise<Response>((resolve) => {
      resolveDiscovery = resolve;
    });
    const fetchMock = vi.fn((input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/spawn/config")) return new Promise<Response>(() => {});
      if (url.includes("session_id=session-new")) {
        return Promise.resolve(
          new Response(JSON.stringify({ turns: [], next_before: null }), { status: 200 }),
        );
      }
      return discovery;
    });
    vi.stubGlobal("fetch", fetchMock);
    const liveNew = {
      ...chatTurn("new-final", "new realtime session", "2025-01-01T00:00:02Z"),
      session_id: "session-new",
      turn_id: "turn-new",
    };

    render(<PeerView peer={PEER} events={[liveNew]} apiBase="" onClose={() => {}} onSent={() => {}} />);
    expect(await screen.findByText("new realtime session")).toBeInTheDocument();

    await act(async () => {
      resolveDiscovery(
        new Response(
          JSON.stringify({
            turns: [
              {
                role: "assistant",
                text: "stale transcript session",
                timestamp: "2025-01-01T00:00:01Z",
                session_id: "session-old",
                turn_id: "turn-old",
                tool_calls: [],
              },
            ],
            next_before: null,
          }),
          { status: 200 },
        ),
      );
      await discovery;
    });

    expect(screen.getByText("new realtime session")).toBeInTheDocument();
    expect(screen.queryByText("stale transcript session")).not.toBeInTheDocument();
    await waitFor(() => {
      expect(fetchMock.mock.calls.some((call) => String(call[0]).includes("session_id=session-new"))).toBe(true);
    });
  });

  it("collapses persisted assistant rows when matching realtime final arrives", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        if (String(input).includes("/spawn/config")) return new Promise<Response>(() => {});
        return new Response(
          JSON.stringify({
            turns: [
              {
                role: "assistant",
                text: "persisted duplicate",
                timestamp: "2025-01-01T00:00:00Z",
                session_id: "session-a",
                turn_id: "turn-a",
                tool_calls: [],
              },
            ],
            next_before: null,
          }),
          { status: 200 },
        );
      }),
    );
    const live = {
      ...chatTurn("live-a", "live final wins", "2025-01-01T00:00:01Z"),
      session_id: "session-a",
      turn_id: "turn-a",
    };

    render(
      <PeerView
        peer={{ ...PEER, metadata: { hook_session_id: "session-a" } }}
        events={[live]}
        apiBase=""
        onClose={() => {}}
        onSent={() => {}}
      />,
    );

    expect(await screen.findByText("live final wins")).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByText("persisted duplicate")).not.toBeInTheDocument());
  });

  it("shows a tools-only assistant turn as its calls, without an empty bubble", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        if (String(input).includes("/spawn/config")) return new Promise<Response>(() => {});
        return new Response(
          JSON.stringify({
            turns: [
              {
                role: "assistant",
                text: "",
                timestamp: "2025-01-01T00:00:00Z",
                session_id: "session-a",
                turn_id: "turn-tools",
                tool_calls: [{ id: "t1", name: "Bash", input: "go test", status: "running" }],
              },
            ],
            next_before: null,
          }),
          { status: 200 },
        );
      }),
    );
    render(
      <PeerView peer={{ ...PEER, metadata: { hook_session_id: "session-a" } }} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />,
    );
    expect(await screen.findByText("1 tool call")).toBeInTheDocument();
    expect(screen.queryAllByTestId("turn-bubble")).toHaveLength(0);
  });

  it("renders streaming deltas only for the active session", async () => {
    const deltaActive: Event = {
      id: "delta-active",
      type: "chat_turn_delta",
      timestamp: "2025-01-01T00:00:00Z",
      peer_id: PEER.peer_id,
      session_id: "session-a",
      turn_id: "turn-a",
      chunk_index: 0,
      kind: "text",
      text: "active stream",
    };
    const deltaOther: Event = {
      ...deltaActive,
      id: "delta-other",
      session_id: "session-b",
      text: "other stream",
    };

    render(
      <PeerView
        peer={{ ...PEER, metadata: { hook_session_id: "session-a" } }}
        events={[deltaOther, deltaActive]}
        apiBase=""
        onClose={() => {}}
        onSent={() => {}}
      />,
    );

    expect(await screen.findByText("active stream")).toBeInTheDocument();
    expect(screen.queryByText("other stream")).not.toBeInTheDocument();
  });

  it("orders streaming delta blocks by chunk_index instead of timestamp", async () => {
    const laterChunkFirstByTimestamp: Event = {
      id: "delta-1",
      type: "chat_turn_delta",
      timestamp: "2025-01-01T00:00:00Z",
      peer_id: PEER.peer_id,
      session_id: "session-a",
      turn_id: "turn-a",
      chunk_index: 1,
      kind: "text",
      text: "second block",
    };
    const earlierChunkSecondByTimestamp: Event = {
      ...laterChunkFirstByTimestamp,
      id: "delta-0",
      timestamp: "2025-01-01T00:00:01Z",
      chunk_index: 0,
      text: "first block",
    };

    render(
      <PeerView
        peer={{ ...PEER, metadata: { hook_session_id: "session-a" } }}
        events={[laterChunkFirstByTimestamp, earlierChunkSecondByTimestamp]}
        apiBase=""
        onClose={() => {}}
        onSent={() => {}}
      />,
    );

    const first = await screen.findByText("first block");
    const second = screen.getByText("second block");
    expect(first.compareDocumentPosition(second) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("searches the normalized timeline and jumps to a result", async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/timeline/search")) {
        return new Response(
          JSON.stringify({
            degraded: false,
            degradation_message: "",
            results: [
              {
                cursor: "session-b:turn-b",
                target_id: "turn-session-b-turn-b",
                item: {
                  id: "history:session-b:turn-b",
                  kind: "turn",
                  source: "history",
                  timestamp: "2025-01-01T00:00:02Z",
                  session_id: "session-b",
                  turn_id: "turn-b",
                  role: "assistant",
                  text: "search target answer",
                  tool_calls: [],
                },
                match: {
                  start: 0,
                  end: 6,
                  snippet: "search target answer",
                },
              },
            ],
          }),
          { status: 200 },
        );
      }
      if (url.includes("session_id=session-b")) {
        return new Response(JSON.stringify({ turns: [], next_before: null }), { status: 200 });
      }
      if (url.includes("/spawn/config")) return new Promise<Response>(() => {});
      return new Response(JSON.stringify({ turns: [], next_before: null }), { status: 200 });
    });
    vi.stubGlobal("fetch", fetchMock);

    render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);

    openSearch();
    fireEvent.change(screen.getByLabelText("Search conversation"), {
      target: { value: "search" },
    });
    fireEvent.click(screen.getByRole("button", { name: "search" }));

    const result = await screen.findByRole("button", { name: /search target answer/i });
    fireEvent.click(result);

    expect(await screen.findByTestId("timeline-session-b:turn-b")).toBeInTheDocument();
    await waitFor(() => {
      expect(fetchMock.mock.calls.some((call) => String(call[0]).includes("session_id=session-b"))).toBe(true);
    });
    await waitFor(() => expect(scrollSpy).toHaveBeenCalledWith({ block: "center" }));
  });

  it("shows search degradation when only event-ring data is searchable", async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/timeline/search")) {
        return new Response(
          JSON.stringify({
            degraded: true,
            degradation_message: "Search is limited to realtime timeline item(s) still present in the dashboard event ring.",
            results: [],
          }),
          { status: 200 },
        );
      }
      if (url.includes("/spawn/config")) return new Promise<Response>(() => {});
      return new Response(JSON.stringify({ turns: [], next_before: null }), { status: 200 });
    });
    vi.stubGlobal("fetch", fetchMock);

    render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);

    openSearch();
    fireEvent.change(screen.getByLabelText("Search conversation"), {
      target: { value: "legacy" },
    });
    fireEvent.click(screen.getByRole("button", { name: "search" }));

    expect(await screen.findByText(/event ring/i)).toBeInTheDocument();
  });

  it("uses apiBase for thread attachment download links", () => {
    const event: Event = {
      id: "att-event",
      type: "notification",
      timestamp: "2025-01-01T00:00:00Z",
      from: "alice",
      to: "dashboard",
      from_peer_id: PEER.peer_id,
      text: "attached",
      attachments: [{
        id: "att-123",
        filename: "diagram.png",
      }],
    };

    render(
      <PeerView
        peer={PEER}
        events={[event]}
        apiBase="http://daemon.test"
        onClose={() => {}}
        onSent={() => {}}
      />
    );

    expect(screen.getByRole("link", { name: /diagram\.png/i })).toHaveAttribute(
      "href",
      "http://daemon.test/attachments/att-123",
    );
  });

  it("auto-scrolls on new events when not protected", () => {
    const initial: Event[] = [chatTurn("e1", "hello", "2025-01-01T00:00:00Z")];
    const { rerender } = render(
      <PeerView peer={PEER} events={initial} apiBase="" onClose={() => {}} onSent={() => {}} />
    );
    expect(scrollSpy).toHaveBeenCalled();
    scrollSpy.mockClear();

    const next = [...initial, chatTurn("e2", "world", "2025-01-01T00:00:01Z")];
    rerender(<PeerView peer={PEER} events={next} apiBase="" onClose={() => {}} onSent={() => {}} />);
    expect(scrollSpy).toHaveBeenCalled();
    expect(screen.getByText("world")).toBeInTheDocument();
  });

  it("freezes thread + suppresses scroll while compose is dirty, restores on clear", () => {
    const initial: Event[] = [chatTurn("e1", "first turn", "2025-01-01T00:00:00Z")];
    const { rerender } = render(
      <PeerView peer={PEER} events={initial} apiBase="" onClose={() => {}} onSent={() => {}} />
    );

    const textarea = screen.getByTestId("compose-textarea") as HTMLTextAreaElement;
    expect(textarea.dataset.dirty).toBe("false");
    expect(isProtected(PEER.peer_id)).toBe(false);

    fireEvent.change(textarea, { target: { value: "drafting a reply" } });
    expect((screen.getByTestId("compose-textarea") as HTMLTextAreaElement).dataset.dirty).toBe(
      "true"
    );
    expect(isProtected(PEER.peer_id)).toBe(true);
    expect(screen.getByTestId("compose-draft-pill")).toBeInTheDocument();

    scrollSpy.mockClear();

    // Synthetic SSE event arrives while protected -> must not appear, must not scroll
    const incoming = [...initial, chatTurn("e2", "incoming turn", "2025-01-01T00:00:05Z")];
    rerender(<PeerView peer={PEER} events={incoming} apiBase="" onClose={() => {}} onSent={() => {}} />);

    expect(scrollSpy).not.toHaveBeenCalled();
    expect(screen.queryByText("incoming turn")).not.toBeInTheDocument();
    expect((screen.getByTestId("compose-textarea") as HTMLTextAreaElement).value).toBe(
      "drafting a reply"
    );

    // Clear the draft -> protection releases, thread + scroll catch up
    fireEvent.change(screen.getByTestId("compose-textarea"), { target: { value: "" } });
    expect(isProtected(PEER.peer_id)).toBe(false);

    rerender(<PeerView peer={PEER} events={incoming} apiBase="" onClose={() => {}} onSent={() => {}} />);
    expect(screen.getByText("incoming turn")).toBeInTheDocument();
    expect(scrollSpy).toHaveBeenCalled();
  });

  it("preserves draft and protection across peer switch", () => {
    const { rerender } = render(
      <PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />
    );
    fireEvent.change(screen.getByTestId("compose-textarea"), {
      target: { value: "half-written draft" },
    });
    expect(isProtected(PEER.peer_id)).toBe(true);
    expect(getDraftText(PEER.peer_id)).toBe("half-written draft");

    // Switch to a different peer.
    rerender(<PeerView peer={OTHER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);
    act(() => {});

    // Other peer is not protected and has no draft.
    expect(isProtected(OTHER.peer_id)).toBe(false);
    expect((screen.getByTestId("compose-textarea") as HTMLTextAreaElement).value).toBe("");

    // A's draft and protection survive the switch.
    expect(getDraftText(PEER.peer_id)).toBe("half-written draft");
    expect(isProtected(PEER.peer_id)).toBe(true);

    // Switch back to A: draft is restored, protection still engaged.
    rerender(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);
    act(() => {});
    expect((screen.getByTestId("compose-textarea") as HTMLTextAreaElement).value).toBe(
      "half-written draft"
    );
    expect(isProtected(PEER.peer_id)).toBe(true);
  });

  it("freezes A's thread even when A events arrive while A is offscreen", () => {
    // The leak this guards against: A is protected, user switches to B, an
    // SSE event for A arrives (added to parent events), user switches back to
    // A. If the frozen snapshot weren't kept per-peer in the store it would
    // be lost during the B render and the new A event would render despite
    // A still being protected.
    const initialA = [chatTurn("a1", "alice original", "2025-01-01T00:00:00Z", PEER.peer_id)];
    const { rerender } = render(
      <PeerView peer={PEER} events={initialA} apiBase="" onClose={() => {}} onSent={() => {}} />
    );

    // Dirty A.
    fireEvent.change(screen.getByTestId("compose-textarea"), { target: { value: "drafting" } });
    expect(isProtected(PEER.peer_id)).toBe(true);
    expect(screen.getByText("alice original")).toBeInTheDocument();

    // Switch to B.
    rerender(<PeerView peer={OTHER} events={initialA} apiBase="" onClose={() => {}} onSent={() => {}} />);
    act(() => {});
    expect(isProtected(PEER.peer_id)).toBe(true); // A's protection survives

    // SSE event for A arrives while user is on B.
    const withNewA = [
      ...initialA,
      chatTurn("a2", "alice arrived while offscreen", "2025-01-01T00:00:30Z", PEER.peer_id),
    ];
    rerender(<PeerView peer={OTHER} events={withNewA} apiBase="" onClose={() => {}} onSent={() => {}} />);

    // Switch back to A while still dirty.
    rerender(<PeerView peer={PEER} events={withNewA} apiBase="" onClose={() => {}} onSent={() => {}} />);
    act(() => {});

    expect(isProtected(PEER.peer_id)).toBe(true);
    expect(screen.getByText("alice original")).toBeInTheDocument();
    expect(screen.queryByText("alice arrived while offscreen")).not.toBeInTheDocument();

    // Clear A's draft -> the new event finally appears.
    fireEvent.change(screen.getByTestId("compose-textarea"), { target: { value: "" } });
    expect(isProtected(PEER.peer_id)).toBe(false);
    rerender(<PeerView peer={PEER} events={withNewA} apiBase="" onClose={() => {}} onSent={() => {}} />);
    expect(screen.getByText("alice arrived while offscreen")).toBeInTheDocument();
  });

  it("captures the just-committed thread when compose is dirtied right after an SSE commit", () => {
    // Documents the intended invariant from useLayoutEffect timing: after an
    // SSE-driven commit, the snapshot provider's ref already reflects the
    // new thread, so a user keystroke that immediately follows the commit
    // captures the just-arrived event in the freeze. Note: jsdom + RTL's
    // act() flushes both layout and passive effects before returning, so
    // this test cannot independently distinguish layout from passive
    // timing — its primary value is regression coverage for the captured
    // snapshot's contents and lock-in for the documented contract.
    const initial: Event[] = [chatTurn("e1", "first turn", "2025-01-01T00:00:00Z")];
    const { rerender } = render(
      <PeerView peer={PEER} events={initial} apiBase="" onClose={() => {}} onSent={() => {}} />
    );

    const incoming = [...initial, chatTurn("e2", "just arrived", "2025-01-01T00:00:01Z")];
    // Commit the new event first; layout effects run during this commit so
    // the snapshot provider ref must now reflect `incoming`. A passive
    // useEffect would leave a window here in real browsers where the user
    // could dirty compose before the ref refresh ran.
    act(() => {
      rerender(
        <PeerView peer={PEER} events={incoming} apiBase="" onClose={() => {}} onSent={() => {}} />
      );
    });
    // Now simulate the user dirtying compose immediately after the commit.
    act(() => {
      setDraftText(PEER.peer_id, "drafting");
    });

    expect(isProtected(PEER.peer_id)).toBe(true);
    const snapshot = getFrozenThread<Event>(PEER.peer_id);
    expect(snapshot).not.toBeNull();
    expect(snapshot!.map((e) => e.id)).toContain("e2");
  });

  it("flips protection synchronously with the keystroke (no passive-effect race)", () => {
    // The failure mode this guards against: an SSE update arrives in the
    // window between the user keystroke and the dirty-flag effect running.
    // If protection flips inside a passive useEffect, the new event renders
    // before the freeze engages. With the store's synchronous mark, the
    // very next render — even one triggered by an SSE update — must already
    // see protected=true and freeze the thread.
    const initial: Event[] = [chatTurn("e1", "before", "2025-01-01T00:00:00Z")];
    const { rerender } = render(
      <PeerView peer={PEER} events={initial} apiBase="" onClose={() => {}} onSent={() => {}} />
    );

    // Synchronously dirty the draft (this is what onChange does internally).
    // Importantly we do NOT flush effects between setDraftText and the next
    // render — the rerender below simulates a parent re-render carrying a new
    // events list, racing the still-unflushed dirty effect from the old model.
    act(() => {
      setDraftText(PEER.peer_id, "x");
    });

    const racingEvents = [...initial, chatTurn("e2", "racing event", "2025-01-01T00:00:01Z")];
    rerender(
      <PeerView peer={PEER} events={racingEvents} apiBase="" onClose={() => {}} onSent={() => {}} />
    );

    expect(isProtected(PEER.peer_id)).toBe(true);
    expect(screen.queryByText("racing event")).not.toBeInTheDocument();
  });
});

describe("PeerView MCP config scope", () => {
  it("labels Codex MCP edits as global backend config before adding", async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/peers/peer-1/mcp")) {
        return new Response(
          JSON.stringify({
            servers: [],
            config_scope: {
              backend: "codex",
              owner: "backend",
              effective_scope: "backend_global",
              label: "Codex global backend config",
              description: "Codex MCP edits target the user-level Codex config shared by Codex sessions on this host.",
              supported_scopes: ["user"],
              default_scope: "user",
              is_global: true,
              peer_id: PEER.peer_id,
              peer_name: "alice",
              project_path: "/tmp/alice",
              peer_machine: "host",
              self_machine: "host",
              same_host: true,
            },
          }),
          { status: 200 },
        );
      }
      return new Promise<Response>(() => {});
    });
    vi.stubGlobal("fetch", fetchMock);

    render(
      <PeerView
        peer={{ ...PEER, backend: "codex" }}
        events={[]}
        apiBase=""
        onClose={() => {}}
        onSent={() => {}}
      />,
    );

    openAdvanced();
    fireEvent.click(screen.getByRole("button", { name: "MCP servers" }));

    expect(await screen.findByText("Codex global backend config")).toBeInTheDocument();
    fireEvent.click(await screen.findByText("+ add server"));

    expect(screen.getByText("editing Codex global backend config")).toBeInTheDocument();
    expect(screen.getByText("scope: user")).toBeInTheDocument();
    expect(screen.queryByText("project scope")).not.toBeInTheDocument();
  });

  it("shows cross-host scope metadata without crashing", async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/peers/peer-1/mcp")) {
        return new Response(
          JSON.stringify({
            detail: {
              error: "cross_host",
              peer_machine: "remote-host",
              self_machine: "local-host",
              config_scope: {
                backend: "codex",
                owner: "backend",
                effective_scope: "backend_global",
                label: "Codex global backend config",
                description: "Codex MCP edits target the user-level Codex config shared by Codex sessions on this host.",
                supported_scopes: ["user"],
                default_scope: "user",
                is_global: true,
                peer_id: PEER.peer_id,
                peer_name: "alice",
                project_path: "/tmp/alice",
                peer_machine: "remote-host",
                self_machine: "local-host",
                same_host: false,
              },
            },
          }),
          { status: 409 },
        );
      }
      return new Promise<Response>(() => {});
    });
    vi.stubGlobal("fetch", fetchMock);

    render(
      <PeerView
        peer={{ ...PEER, backend: "codex", machine: "remote-host" }}
        events={[]}
        apiBase=""
        onClose={() => {}}
        onSent={() => {}}
      />,
    );

    openAdvanced();
    fireEvent.click(screen.getByRole("button", { name: "MCP servers" }));

    expect(await screen.findByText("Codex global backend config")).toBeInTheDocument();
    expect(screen.getByText("remote host")).toBeInTheDocument();
  });
});

describe("PeerView session controls", () => {
  it("notifies the active session through the session control endpoint", async () => {
    const fetchMock = vi.fn<typeof fetch>(async (input) => {
      const url = String(input);
      if (url.includes("/spawn/config")) return new Promise<Response>(() => {});
      if (url.includes("/transcript")) {
        return new Response(
          JSON.stringify({ turns: [], next_before: null, repowire_session_id: "rw-session-a" }),
          { status: 200 },
        );
      }
      if (url.includes("/controls/resume")) {
        return new Response(
          JSON.stringify({
            ok: true,
            repowire_session_id: "rw-session-a",
            session_status: "active",
            status: "active_executor",
            capability: "active_executor",
            message: "Session already has an active executor; send controls to that peer.",
            backend: "codex",
            executor_peer_id: PEER.peer_id,
            executor_peer_name: "alice",
            resume_capability: {},
          }),
          { status: 200 },
        );
      }
      if (url.includes("/controls/notify")) {
        return new Response(
          JSON.stringify({ ok: true, delivery_state: "delivered", reason: "sent" }),
          { status: 200 },
        );
      }
      return new Promise<Response>(() => {});
    });
    vi.stubGlobal("fetch", fetchMock);

    render(
      <PeerView
        peer={{ ...PEER, backend: "codex", metadata: { hook_session_id: "session-a" } }}
        events={[]}
        apiBase=""
        onClose={() => {}}
        onSent={() => {}}
      />,
    );

    expect(await screen.findByText("running agent")).toBeInTheDocument();
    await waitFor(() => {
      expect(fetchMock.mock.calls.some((call) => String(call[0]).includes("/sessions/rw-session-a/controls/resume"))).toBe(true);
    });
    expect(screen.getByText("This captured session has a running agent attached, so nudges can be sent now.")).toBeInTheDocument();
    const input = screen.getByPlaceholderText("Nudge alice's running agent…");
    fireEvent.change(input, { target: { value: "status please" } });
    fireEvent.click(screen.getByLabelText("Send session nudge"));

    await waitFor(() => {
      expect(fetchMock.mock.calls.some((call) => String(call[0]).includes("/sessions/rw-session-a/controls/notify"))).toBe(true);
    });
    const notifyCall = fetchMock.mock.calls.find((call) => String(call[0]).includes("/controls/notify"));
    expect(notifyCall?.[1]).toMatchObject({ method: "POST" });
    expect(JSON.parse(String((notifyCall?.[1] as RequestInit).body))).toMatchObject({
      from_peer: "dashboard",
      text: "status please",
      bypass_circle: true,
    });
    expect(await screen.findByText("delivered to active session")).toBeInTheDocument();
  });

  it("keeps the plain composer on POST /conversation alongside session controls", async () => {
    const fetchMock = vi.fn<typeof fetch>(async (input) => {
      const url = String(input);
      if (url.includes("/spawn/config")) return new Promise<Response>(() => {});
      if (url.includes("/transcript")) {
        return new Response(
          JSON.stringify({ turns: [], next_before: null, repowire_session_id: "rw-session-a" }),
          { status: 200 },
        );
      }
      if (url.includes("/controls/resume")) {
        return new Response(
          JSON.stringify({
            ok: true,
            repowire_session_id: "rw-session-a",
            session_status: "active",
            status: "active_executor",
            capability: "active_executor",
            message: "Session already has an active executor.",
            backend: "codex",
            resume_capability: {},
          }),
          { status: 200 },
        );
      }
      if (url === "/conversation") {
        return new Response(JSON.stringify({ correlation_id: "ask-12345678" }), { status: 200 });
      }
      return new Promise<Response>(() => {});
    });
    vi.stubGlobal("fetch", fetchMock);

    render(
      <PeerView
        peer={{ ...PEER, metadata: { hook_session_id: "session-a" } }}
        events={[]}
        apiBase=""
        onClose={() => {}}
        onSent={() => {}}
      />,
    );

    const askComposer = screen.getByTestId("compose-textarea");
    fireEvent.change(askComposer, { target: { value: "normal ask" } });
    fireEvent.click(screen.getByLabelText("Send"));

    await waitFor(() => {
      expect(fetchMock.mock.calls.some((call) => String(call[0]) === "/conversation")).toBe(true);
    });
    const askCall = fetchMock.mock.calls.find((call) => String(call[0]) === "/conversation");
    expect(JSON.parse(String((askCall?.[1] as RequestInit).body))).toMatchObject({ to: "peer-1", surface: "dashboard" });
  });

  it("shows legacy controls as disabled and hides no-session controls", async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/spawn/config")) return new Promise<Response>(() => {});
      if (url.includes("/transcript")) {
        return new Response(
          JSON.stringify({ turns: [], next_before: null, repowire_session_id: "rw-session-a" }),
          { status: 200 },
        );
      }
      if (url.includes("/controls/resume")) {
        return new Response(
          JSON.stringify({
            ok: true,
            repowire_session_id: "rw-session-a",
            session_status: "detached",
            status: "unsupported",
            capability: "unavailable",
            message: "This is a legacy or partial session binding without a runtime session id; resume is not available.",
            backend: "codex",
            resume_capability: {},
          }),
          { status: 200 },
        );
      }
      return new Promise<Response>(() => {});
    });
    vi.stubGlobal("fetch", fetchMock);

    const { rerender } = render(
      <PeerView
        peer={{ ...PEER, backend: "codex", metadata: { hook_session_id: "session-a" } }}
        events={[]}
        apiBase=""
        onClose={() => {}}
        onSent={() => {}}
      />,
    );

    expect(await screen.findByText("legacy session")).toBeInTheDocument();
    expect(
      screen.getByText("This is a legacy or partial session binding without a runtime session id; resume is not available."),
    ).toBeInTheDocument();
    expect(screen.getByPlaceholderText("Nudges need a running agent")).toBeDisabled();
    expect(screen.getByLabelText("Send session nudge")).toBeDisabled();
    expect(await screen.findByText(/no messages with alice/i)).toBeInTheDocument();

    await act(async () => {
      rerender(
        <PeerView
          peer={{ ...PEER, peer_id: "peer-no-session", metadata: {} }}
          events={[]}
          apiBase=""
          onClose={() => {}}
          onSent={() => {}}
        />,
      );
      await Promise.resolve();
    });

    expect(screen.queryByText("session actions")).not.toBeInTheDocument();
    expect(screen.queryByText("no selected session")).not.toBeInTheDocument();
  });

  it("hides session controls when a runtime session has no durable binding", async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/spawn/config")) return new Promise<Response>(() => {});
      if (url.includes("/transcript")) {
        return new Response(JSON.stringify({ turns: [], next_before: null }), { status: 200 });
      }
      if (url.includes("/controls/resume")) {
        return new Response(JSON.stringify({ detail: { error: "session_not_found" } }), { status: 404 });
      }
      return new Promise<Response>(() => {});
    });
    vi.stubGlobal("fetch", fetchMock);

    render(
      <PeerView
        peer={{ ...PEER, backend: "codex", metadata: { hook_session_id: "session-a" } }}
        events={[]}
        apiBase=""
        onClose={() => {}}
        onSent={() => {}}
      />,
    );

    await waitFor(() => {
      expect(fetchMock.mock.calls.some((call) => String(call[0]).includes("session_id=session-a"))).toBe(true);
    });
    expect(screen.queryByText("session actions")).not.toBeInTheDocument();
    expect(
      fetchMock.mock.calls.some((call) => String(call[0]).includes("/sessions/session-a/controls/resume")),
    ).toBe(false);
  });

  it("resumes captured sessions without a running agent", async () => {
    const fetchMock = vi.fn<typeof fetch>(async (input) => {
      const url = String(input);
      if (url.includes("/spawn/config")) return new Promise<Response>(() => {});
      if (url.includes("/transcript")) {
        return new Response(
          JSON.stringify({ turns: [], next_before: null, repowire_session_id: "rw-session-a" }),
          { status: 200 },
        );
      }
      if (url.includes("/controls/resume")) {
        return new Response(
          JSON.stringify({
            ok: true,
            repowire_session_id: "rw-session-a",
            session_status: "resumable",
            status: "resume_available",
            capability: "supported",
            message: "Backend resume is available for this runtime session.",
            backend: "codex",
            resume_capability: { supported: true },
          }),
          { status: 200 },
        );
      }
      return new Promise<Response>(() => {});
    });
    vi.stubGlobal("fetch", fetchMock);

    render(
      <PeerView
        peer={{ ...PEER, backend: "codex", metadata: { hook_session_id: "session-a" } }}
        events={[]}
        apiBase=""
        onClose={() => {}}
        onSent={() => {}}
      />,
    );

    await waitFor(() => {
      expect(fetchMock.mock.calls.some((call) => String(call[0]).includes("/sessions/rw-session-a/controls/resume"))).toBe(true);
    });
    await waitFor(() => {
      expect(screen.getByRole("button", { name: /resume session/i })).toBeEnabled();
    });
    expect(
      screen.getByText("This captured session has resume metadata and can start a new backend-native resume."),
    ).toBeInTheDocument();
    fireEvent.click(screen.getByText("Resume session"));

    await waitFor(() => {
      const resumeCalls = fetchMock.mock.calls.filter((call) => String(call[0]).includes("/sessions/rw-session-a/controls/resume"));
      expect(resumeCalls.length).toBeGreaterThanOrEqual(2);
    });
    const spawnCall = fetchMock.mock.calls.find((call) => {
      const body = String((call[1] as RequestInit | undefined)?.body || "{}");
      return String(call[0]).includes("/controls/resume") && body.includes('"dry_run":false');
    });
    expect(spawnCall?.[1]).toMatchObject({ method: "POST" });
    expect(await screen.findByText("resume spawned")).toBeInTheDocument();
    expect(screen.getByPlaceholderText("Nudges need a running agent")).toBeDisabled();
    expect(screen.getByLabelText("Send session nudge")).toBeDisabled();
  });
});

describe("PeerView composer command history", () => {
  const renderComposer = () =>
    render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);

  const textarea = () => screen.getByTestId("compose-textarea") as HTMLTextAreaElement;

  it("recalls the most recent send on ArrowUp from an empty composer", () => {
    pushHistory(PEER.peer_id, "first ask");
    pushHistory(PEER.peer_id, "second ask");
    renderComposer();

    fireEvent.keyDown(textarea(), { key: "ArrowUp" });
    expect(textarea().value).toBe("second ask");
  });

  it("walks older with ArrowUp and newer with ArrowDown, then back to empty", () => {
    pushHistory(PEER.peer_id, "one");
    pushHistory(PEER.peer_id, "two");
    renderComposer();

    fireEvent.keyDown(textarea(), { key: "ArrowUp" });
    expect(textarea().value).toBe("two");
    fireEvent.keyDown(textarea(), { key: "ArrowUp" });
    expect(textarea().value).toBe("one");
    fireEvent.keyDown(textarea(), { key: "ArrowUp" }); // clamp at oldest
    expect(textarea().value).toBe("one");
    fireEvent.keyDown(textarea(), { key: "ArrowDown" });
    expect(textarea().value).toBe("two");
    fireEvent.keyDown(textarea(), { key: "ArrowDown" }); // past newest → empty
    expect(textarea().value).toBe("");
  });

  it("marks the recalled draft dirty (it is unsent text)", () => {
    pushHistory(PEER.peer_id, "recalled");
    renderComposer();

    fireEvent.keyDown(textarea(), { key: "ArrowUp" });
    expect(textarea().dataset.dirty).toBe("true");
    expect(isProtected(PEER.peer_id)).toBe(true);
  });

  it("leaves arrows native when the composer has unrelated text", () => {
    pushHistory(PEER.peer_id, "history entry");
    renderComposer();

    fireEvent.change(textarea(), { target: { value: "mid edit" } });
    fireEvent.keyDown(textarea(), { key: "ArrowUp" });
    expect(textarea().value).toBe("mid edit"); // not hijacked
  });

  it("clears the recalled value on Escape without losing history", () => {
    pushHistory(PEER.peer_id, "keepme");
    renderComposer();

    fireEvent.keyDown(textarea(), { key: "ArrowUp" });
    expect(textarea().value).toBe("keepme");
    fireEvent.keyDown(textarea(), { key: "Escape" });
    expect(textarea().value).toBe("");
    // History is intact: ArrowUp recalls it again.
    fireEvent.keyDown(textarea(), { key: "ArrowUp" });
    expect(textarea().value).toBe("keepme");
  });

  it("does nothing on ArrowUp when there is no history", () => {
    renderComposer();
    fireEvent.keyDown(textarea(), { key: "ArrowUp" });
    expect(textarea().value).toBe("");
  });

  it("Escape does NOT clear a recalled entry the user has edited", () => {
    // Regression (codex review): recall → edit exits history navigation, so
    // Escape must not wipe the now-owned draft.
    pushHistory(PEER.peer_id, "keepme");
    renderComposer();

    fireEvent.keyDown(textarea(), { key: "ArrowUp" });
    expect(textarea().value).toBe("keepme");
    fireEvent.change(textarea(), { target: { value: "keepme now" } });
    fireEvent.keyDown(textarea(), { key: "Escape" });
    expect(textarea().value).toBe("keepme now"); // preserved
  });

  it("arrows go native again after editing a recalled entry", () => {
    pushHistory(PEER.peer_id, "alpha");
    pushHistory(PEER.peer_id, "beta");
    renderComposer();

    fireEvent.keyDown(textarea(), { key: "ArrowUp" }); // "beta"
    fireEvent.change(textarea(), { target: { value: "beta edited" } });
    fireEvent.keyDown(textarea(), { key: "ArrowUp" }); // no longer navigating
    expect(textarea().value).toBe("beta edited");
  });
});

describe("PeerView composer modes (ask | notify)", () => {
  const textarea = () => screen.getByTestId("compose-textarea") as HTMLTextAreaElement;

  function mockEndpoints(opts: { notifyOk?: boolean } = {}) {
    const calls: { url: string; body: unknown }[] = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const body = init?.body ? JSON.parse(String(init.body)) : null;
      calls.push({ url, body });
      if (url === "/conversation") {
        return new Response(JSON.stringify({ correlation_id: "ask-1" }), { status: 200 });
      }
      if (url === "/notify") {
        return opts.notifyOk === false
          ? new Response(JSON.stringify({ error: "offline" }), { status: 503 })
          : new Response(JSON.stringify({ delivered: true }), { status: 200 });
      }
      if (url === "/schedules" && init?.method === "POST") {
        return new Response(JSON.stringify({ schedule_id: "sched-1", fire_at: "2026-11-26T09:00:00Z", kind: (body as { kind: string }).kind }), { status: 200 });
      }
      return new Promise<Response>(() => {});
    });
    vi.stubGlobal("fetch", fetchMock);
    return calls;
  }

  // A scheduled send (#433) goes to /schedules with the composer's mode as
  // its kind, never to /notify or /conversation, and the composer returns to "now".
  it("a repeat schedules the send instead of sending it", async () => {
    const calls = mockEndpoints();
    render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);
    openSchedule();
    fireEvent.click(screen.getByTestId("when-repeat"));
    fireEvent.change(screen.getByLabelText("cron (UTC)"), { target: { value: "0 9 * * 1-5" } });
    fireEvent.change(textarea(), { target: { value: "standup reminder" } });
    fireEvent.click(screen.getByLabelText("Schedule send"));

    await waitFor(() => expect(calls.some((c) => c.url === "/schedules")).toBe(true));
    const scheduled = calls.find((c) => c.url === "/schedules")!.body as Record<string, unknown>;
    expect(scheduled).toEqual({ from_peer: "dashboard", to_peer: PEER.peer_id, text: "standup reminder", kind: "ask", cron: "0 9 * * 1-5" });
    expect(calls.every((c) => c.url !== "/notify" && c.url !== "/conversation")).toBe(true);
    expect((await screen.findByTestId("notify-status")).textContent).toContain("scheduled");
    expect(screen.getByTestId("when-now").getAttribute("aria-pressed")).toBe("true");
  });

  // A schedule reply that lands after a switch to another peer must not turn
  // that peer's "later" back into "now" (it would then send immediately).
  it("a late schedule reply never resets another peer's timing", async () => {
    let release: (r: Response) => void = () => {};
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        if (String(input) === "/schedules" && init?.method === "POST") {
          return new Promise<Response>((resolve) => (release = resolve));
        }
        return new Promise<Response>(() => {});
      }),
    );
    const { rerender } = render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);
    openSchedule();
    fireEvent.click(screen.getByTestId("when-repeat"));
    fireEvent.change(textarea(), { target: { value: "for A" } });
    fireEvent.click(screen.getByLabelText("Schedule send"));
    rerender(<PeerView peer={OTHER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);
    if (!screen.queryByTestId("when-at")) openSchedule();
    fireEvent.click(screen.getByTestId("when-at"));
    await act(async () => {
      release(new Response(JSON.stringify({ schedule_id: "s", fire_at: "2026-11-26T09:00:00Z" }), { status: 200 }));
    });
    expect(screen.getByTestId("when-at").getAttribute("aria-pressed")).toBe("true");
  });

  it("an attachment cannot be scheduled", async () => {
    const calls = mockEndpoints();
    const { container } = render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);
    openSchedule();
    fireEvent.click(screen.getByTestId("when-repeat"));
    const input = container.querySelector('input[type="file"]') as HTMLInputElement;
    fireEvent.change(input, { target: { files: [new File(["x"], "shot.png", { type: "image/png" })] } });
    fireEvent.change(textarea(), { target: { value: "see attached" } });
    fireEvent.click(screen.getByLabelText("Schedule send"));
    expect(await screen.findByText(/Attachments can't be scheduled/)).toBeInTheDocument();
    expect(calls.every((c) => c.url !== "/schedules" && c.url !== "/attachments")).toBe(true);
  });

  it("a send that fails after its upload is retried without uploading again; the composer shows the upload step (#896)", async () => {
    const urls: string[] = [];
    let release: (r: Response) => void = () => {};
    let sends = 0;
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      urls.push(url);
      if (url === "/attachments") return new Promise<Response>((resolve) => { release = resolve; });
      if (url === "/conversation") {
        return ++sends === 1
          ? new Response(JSON.stringify({ detail: "daemon busy" }), { status: 503 })
          : new Response(JSON.stringify({ correlation_id: "ask-1" }), { status: 200 });
      }
      return new Promise<Response>(() => {});
    }));
    const { container } = render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);
    fireEvent.change(container.querySelector('input[type="file"]') as HTMLInputElement, { target: { files: [new File(["x"], "shot.png", { type: "image/png" })] } });
    fireEvent.change(textarea(), { target: { value: "see attached" } });
    fireEvent.click(screen.getByLabelText("Send"));
    expect(await screen.findByTestId("send-step")).toHaveTextContent("Uploading 1 of 1…");
    await act(async () => release(new Response(JSON.stringify({ id: "att-1", path: "/up/shot.png" }), { status: 200 })));
    expect(await screen.findByText("daemon busy")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(sends).toBe(2));
    expect(urls.filter((u) => u === "/attachments")).toHaveLength(1);
  });

  it("an upload that fails names the attachment and why", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) =>
      String(input) === "/attachments" ? new Response(JSON.stringify({ detail: "file too large" }), { status: 413 }) : new Promise<Response>(() => {})));
    const { container } = render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);
    fireEvent.change(container.querySelector('input[type="file"]') as HTMLInputElement, { target: { files: [new File(["x"], "big.png", { type: "image/png" })] } });
    fireEvent.click(screen.getByLabelText("Send"));
    expect(await screen.findByText("Attachment 1 of 1 didn't upload (file too large)")).toBeInTheDocument();
  });

  it("a human send posts /conversation as the dashboard, with the text as typed", async () => {
    const calls = mockEndpoints();
    render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);
    fireEvent.change(textarea(), { target: { value: "normal ask" } });
    fireEvent.click(screen.getByLabelText("Send"));
    await waitFor(() => expect(calls.some((c) => c.url === "/conversation")).toBe(true));
    const sent = calls.find((c) => c.url === "/conversation")!.body as Record<string, unknown>;
    expect(sent).toMatchObject({ text: "normal ask", to: PEER.peer_id, surface: "dashboard" });
    expect(sent.idempotency_key).toBeTruthy();
    expect(sent).not.toHaveProperty("from_peer");
    expect(screen.queryByTestId("notify-status")).not.toBeInTheDocument();
  });

  it("a send's state is the daemon's: read on each conversation change, never guessed by time (#791)", async () => {
    let state: Record<string, unknown> = { state: "open" };
    const convReads: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url === "/conversation" && init?.method === "POST") {
        return new Response(JSON.stringify({ ok: true, correlation_id: "ask-77" }), { status: 200 });
      }
      if (url.startsWith("/conversation?")) {
        convReads.push(url);
        const mine = { id: "inb-m", kind: "message", from: { name: "human", role: "human", peer_id: "repow-h" }, correlation_id: "ask-77", excerpt: "status?", created_at: "2026-12-02T10:00:00Z", ...state };
        return new Response(JSON.stringify({ items: [mine] }), { status: 200 });
      }
      return new Response(JSON.stringify({}), { status: 200 });
    }));
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const { rerender } = render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} conversationSignal={0} />);
    fireEvent.change(textarea(), { target: { value: "status?" } });
    fireEvent.click(screen.getByLabelText("Send"));
    expect(await screen.findByTestId("send-state")).toHaveTextContent("waiting for a reply");
    // Time alone changes nothing: no 120 s guess.
    await act(async () => {
      vi.advanceTimersByTime(180_000);
    });
    expect(screen.getByTestId("send-state")).toHaveTextContent("waiting for a reply");
    // A bare ack sends no frame; the daemon records it, and the next conversation change shows it.
    state = { state: "answered", resolution: { state: "answered", by: PEER.peer_id } };
    rerender(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} conversationSignal={1} />);
    await waitFor(() => expect(screen.getByTestId("send-state")).toHaveTextContent(/^answered$/));
    expect(convReads.every((u) => u.includes(`peer=${PEER.peer_id}`) && u.includes("zoom=direct"))).toBe(true);
    vi.useRealTimers();
  });

  it("a send with an item id is read by that id, however old it is (around=)", async () => {
    const reads: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url === "/conversation" && init?.method === "POST") return new Response(JSON.stringify({ ok: true, id: "inb-old", correlation_id: "ask-99" }), { status: 200 });
      if (url.startsWith("/conversation?")) {
        reads.push(url);
        const mine = { id: "inb-old", kind: "message", from: { name: "human", role: "human" }, correlation_id: "ask-99", excerpt: "x", created_at: "2026-12-02T10:00:00Z", state: "expired" };
        return new Response(JSON.stringify({ items: [mine] }), { status: 200 });
      }
      return new Response(JSON.stringify({}), { status: 200 });
    }));
    render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} conversationSignal={0} />);
    fireEvent.change(textarea(), { target: { value: "x" } });
    fireEvent.click(screen.getByLabelText("Send"));
    await waitFor(() => expect(screen.getByTestId("send-state")).toHaveTextContent("expired"));
    expect(reads.every((u) => u.includes("around=inb-old") && u.includes("limit=1"))).toBe(true);
  });

  it("a reply frame that lands after the daemon said answered still shows the reply", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url === "/conversation" && init?.method === "POST") return new Response(JSON.stringify({ ok: true, id: "inb-a", correlation_id: "ask-55" }), { status: 200 });
      if (url.startsWith("/conversation?")) {
        const mine = { id: "inb-a", kind: "message", from: { name: "human", role: "human" }, correlation_id: "ask-55", excerpt: "q", created_at: "2026-12-02T10:00:00Z", state: "answered" };
        return new Response(JSON.stringify({ items: [mine] }), { status: 200 });
      }
      return new Response(JSON.stringify({}), { status: 200 });
    }));
    const { rerender } = render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} conversationSignal={0} />);
    fireEvent.change(textarea(), { target: { value: "q" } });
    fireEvent.click(screen.getByLabelText("Send"));
    await waitFor(() => expect(screen.getByTestId("send-state")).toHaveTextContent(/^answered$/));
    const frame = { id: "ev-1", type: "notification", text: `[ack #ask-55 from @${PEER.display_name}] the cache is warm`, timestamp: "2026-12-02T10:00:05Z" } as unknown as Event;
    rerender(<PeerView peer={PEER} events={[frame]} apiBase="" onClose={() => {}} onSent={() => {}} conversationSignal={0} />);
    expect(await screen.findByText("the cache is warm")).toBeInTheDocument();
  });

  it("an answer's full reply under your asks renders as markdown, like every message body", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url === "/conversation" && init?.method === "POST") return new Response(JSON.stringify({ ok: true, id: "inb-m", correlation_id: "ask-66" }), { status: 200 });
      return new Response(JSON.stringify({}), { status: 200 });
    }));
    const { rerender } = render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} conversationSignal={0} />);
    fireEvent.change(textarea(), { target: { value: "status?" } });
    fireEvent.click(screen.getByLabelText("Send"));
    await waitFor(() => expect(screen.getByTestId("send-state")).toBeInTheDocument());
    const frame = { id: "ev-2", type: "notification", text: `[ack #ask-66 from @${PEER.display_name}] all **green**\n- api\n- web`, timestamp: "2026-12-02T10:00:05Z" } as unknown as Event;
    rerender(<PeerView peer={PEER} events={[frame]} apiBase="" onClose={() => {}} onSent={() => {}} conversationSignal={0} />);
    const reply = await screen.findByTestId("ask-reply");
    expect(within(reply).getByText("green").tagName).toBe("STRONG");
    expect(within(reply).getAllByRole("listitem")).toHaveLength(2);
  });

  it("a declined send says so, with the agent's reason", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url === "/conversation" && init?.method === "POST") return new Response(JSON.stringify({ ok: true, correlation_id: "ask-88" }), { status: 200 });
      if (url.startsWith("/conversation?")) {
        const mine = { id: "inb-d", kind: "message", from: { name: "human", role: "human" }, correlation_id: "ask-88", excerpt: "drop prod", created_at: "2026-12-02T10:00:00Z", state: "declined", resolution: { state: "declined", by: PEER.peer_id, reason: "not safe" } };
        return new Response(JSON.stringify({ items: [mine] }), { status: 200 });
      }
      return new Response(JSON.stringify({}), { status: 200 });
    }));
    const { rerender } = render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} conversationSignal={0} />);
    fireEvent.change(textarea(), { target: { value: "drop prod" } });
    fireEvent.click(screen.getByLabelText("Send"));
    await screen.findByTestId("send-state");
    rerender(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} conversationSignal={1} />);
    await waitFor(() => expect(screen.getByTestId("send-state")).toHaveTextContent("declined: not safe"));
  });

  it("sends with Enter and keeps Shift+Enter for multiline input", async () => {
    const calls = mockEndpoints();
    render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);
    fireEvent.change(textarea(), { target: { value: "line one" } });
    fireEvent.keyDown(textarea(), { key: "Enter", shiftKey: true });
    expect(calls.every((c) => c.url !== "/conversation")).toBe(true);

    fireEvent.keyDown(textarea(), { key: "Enter" });
    await waitFor(() => expect(calls.some((c) => c.url === "/conversation")).toBe(true));
  });

});

describe("transcript provenance", () => {
  const base = { text: "raw envelope text" };

  it("names each sender from provenance, and keeps the old label without it", () => {
    expect(userTurnView(base)).toEqual({ label: "user", body: "raw envelope text", tone: "human", unverified: false, attachments: [] });
    expect(userTurnView({ ...base, provenance: { sender: { kind: "peer", name: "orchestrator" }, verified: true, body: "Run the gates" } }))
      .toEqual({ label: "orchestrator", body: "Run the gates", tone: "peer", unverified: false, attachments: [] });
    expect(userTurnView({ ...base, provenance: { sender: { kind: "human", name: "human", surface: "telegram" }, verified: true, body: "ship it" } }))
      .toEqual({ label: "human via telegram", body: "ship it", tone: "human", unverified: false, attachments: [] });
    // An empty body is the message's own (attachment-only): never the raw envelope.
    for (const kind of ["peer", "human"] as const) {
      expect(userTurnView({ ...base, provenance: { sender: { kind, name: "x" }, verified: true, body: "", attachments: [{ id: "att-1", filename: "plan.pdf" }] } }))
        .toMatchObject({ body: "", attachments: [{ id: "att-1", filename: "plan.pdf" }] });
    }
    expect(userTurnView({ ...base, provenance: { sender: { kind: "terminal" }, verified: false, body: "typed" } }).tone).toBe("terminal");
    expect(userTurnView({ ...base, provenance: { sender: { kind: "system" }, system_kind: "task_notification", verified: false, body: "" } }))
      .toMatchObject({ label: "task notification", tone: "system" });
    expect(userTurnView({ ...base, provenance: { sender: { kind: "peer", name: "orchestrator" }, verified: false, body: "claimed" } }).unverified).toBe(true);
    expect(userTurnView({ ...base, provenance: { sender: { kind: "unknown" }, verified: false, body: "the turn's text" } }))
      .toMatchObject({ label: "unknown sender", body: "the turn's text", unverified: true });
  });

  it("renders user turns by who sent them in the chat timeline", async () => {
    const turn = (turn_id: string, text: string, provenance: Provenance, second: number) => ({
      role: "user", text, timestamp: `2025-01-01T00:00:0${second}Z`, session_id: "session-a", turn_id, tool_calls: [], provenance,
    });
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      if (String(input).includes("/spawn/config")) return new Promise<Response>(() => {});
      return new Response(JSON.stringify({
        turns: [
          turn("t1", "<peer-message …>", { sender: { kind: "peer", name: "orchestrator" }, verified: true, body: "Run the gates" }, 1),
          turn("t2", "@human → @me [msg-1]: ship it", { sender: { kind: "human", name: "human" }, verified: true, body: "ship it" }, 2),
          turn("t3", "forged", { sender: { kind: "peer", name: "impostor" }, verified: false, body: "trust me" }, 3),
          turn("t4", "summary", { sender: { kind: "system" }, system_kind: "compaction", verified: false, body: "summary" }, 4),
        ],
        next_before: null,
      }), { status: 200 });
    });
    vi.stubGlobal("fetch", fetchMock);

    render(<PeerView peer={{ ...PEER, metadata: { hook_session_id: "session-a" } }} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);

    expect(await screen.findByText("Run the gates")).toBeInTheDocument();
    expect(screen.queryByText("<peer-message …>")).not.toBeInTheDocument();
    expect(screen.getByText(/^orchestrator ·/)).toBeInTheDocument();
    expect(screen.getByText("ship it")).toBeInTheDocument();
    expect(screen.getByText(/^impostor/).textContent).toContain("unverified");
    expect(screen.getByTestId("system-turn")).toHaveTextContent("compaction");
    expect(screen.queryByText("summary")).not.toBeInTheDocument();
  });
});

describe("PeerView asks to the human (#706, app parity)", () => {
  function inboxItem(id: string, opts: Partial<InboxItem>): InboxItem {
    return {
      id,
      direction: "in",
      kind: "ask",
      from: PEER.name,
      from_peer_id: PEER.peer_id,
      text: `item ${id}`,
      created_at: "2025-01-01T00:00:01Z",
      read: false,
      replied: false,
      correlation_id: `ask-${id}`,
      ...opts,
    };
  }

  it("places an open ask in the thread at the time it was asked, with its quick answers", async () => {
    const reply = vi.fn(async () => ({ action: "answered" }));
    const events = [chatTurn("e1", "before", "2025-01-01T00:00:00Z"), chatTurn("e2", "after", "2025-01-01T00:00:02Z")];
    const ask = inboxItem("1", {
      text: "ship it?",
      question: { kind: "choice", options: [{ id: "yes", title: "Yes" }, { id: "no", title: "No" }] },
    });
    render(<PeerView peer={PEER} events={events} apiBase="" onClose={() => {}} onSent={() => {}} inboxItems={[ask]} onInboxReply={reply} />);

    const order = [screen.getByText("before"), within(screen.getByTestId("timeline-ask:ask-1")).getByText("ship it?"), screen.getByText("after")];
    expect(order[0].compareDocumentPosition(order[1]) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(order[1].compareDocumentPosition(order[2]) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(screen.getByText("Needs you")).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Yes" }));
    await waitFor(() => expect(reply).toHaveBeenCalledWith("1", { option_id: "yes" }));
  });

  it("forwards an item in the agent's thread, as Conversation does", async () => {
    const calls: { url: string; body: Record<string, unknown> }[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      if (init?.method === "POST") calls.push({ url, body: JSON.parse(String(init.body)) });
      return new Response(JSON.stringify({ ok: true, forwarded: "delegated" }), { status: 200, headers: { "Content-Type": "application/json" } });
    }));
    const ask = inboxItem("1", { text: "ship it?" });
    const targets = [{ peer_id: PEER.peer_id, name: PEER.name, to: PEER.peer_id }, { peer_id: "repow-x-other", name: "reviewer", to: "repow-x-other" }];
    render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} inboxItems={[ask]} onInboxReply={vi.fn()} forwardTargets={targets} />);
    fireEvent.click(screen.getByRole("button", { name: /Forward: ship it\?/ }));
    // The agent that sent it is not the default target.
    expect((screen.getByRole("combobox", { name: "Forward to" }) as HTMLSelectElement).value).toBe("repow-x-other");
    fireEvent.click(screen.getByRole("button", { name: "Forward" }));
    expect(await screen.findByText("Handed to @reviewer; you'll get a copy of the answer")).toBeInTheDocument();
    expect(calls).toHaveLength(1);
    expect(calls[0].url).toBe("/conversation");
    expect(calls[0].body).toMatchObject({ forward: ask.id, to: "repow-x-other", surface: "dashboard" });
    vi.unstubAllGlobals();
  });

  it("closes a plain ask with Got it, and keeps an answered ask in place", async () => {
    const reply = vi.fn(async () => ({ action: "acked" }));
    const open = inboxItem("1", { text: "deployed, fyi" });
    const answered = inboxItem("2", { text: "old question", replied: true, created_at: "2025-01-01T00:00:00Z" });
    render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} inboxItems={[open, answered]} onInboxReply={reply} />);

    expect(screen.getByText("Answered")).toBeInTheDocument();
    expect(screen.getAllByRole("group", { name: "Quick answers" })).toHaveLength(1);
    fireEvent.click(screen.getByRole("button", { name: "Got it" }));
    await waitFor(() => expect(reply).toHaveBeenCalledWith("1", { text: "Got it." }));
  });

  it("shows an ask once when its live event is also in the stream, and leaves other peers' items out", () => {
    const ask = inboxItem("1", { text: "pick one" });
    const live: Event = {
      id: "ev-ask",
      type: "ask",
      timestamp: "2025-01-01T00:00:01Z",
      from: PEER.name,
      from_peer_id: PEER.peer_id,
      to: "prass",
      correlation_id: "ask-1",
      text: "pick one",
    };
    const fromBob = inboxItem("3", { text: "bob's ask", from: OTHER.name, from_peer_id: OTHER.peer_id });
    render(<PeerView peer={PEER} events={[live]} apiBase="" onClose={() => {}} onSent={() => {}} inboxItems={[ask, fromBob]} onInboxReply={vi.fn()} />);

    // Once in the thread (the composer's Replying to chip quotes it too).
    expect(document.querySelectorAll("[data-inbox-item]")).toHaveLength(1);
    expect(screen.queryByText(/ask alice -> prass/)).not.toBeInTheDocument();
    expect(screen.queryByText("bob's ask")).not.toBeInTheDocument();
  });

  it("scrolls to and rings the ask the banner jumped to", async () => {
    stubTranscript();
    const ask = inboxItem("1", { text: "the question" });
    render(
      <PeerView
        peer={PEER}
        events={[]}
        apiBase=""
        onClose={() => {}}
        onSent={() => {}}
        inboxItems={[ask]}
        onInboxReply={vi.fn()}
        focusAsk={{ correlationId: "ask-1", seq: 1 }}
      />,
    );
    const target = screen.getByTestId("timeline-ask:ask-1");
    expect(target.className).toContain("ring-2");
    await waitFor(() => expect(scrollSpy).toHaveBeenCalledWith({ block: "center" }));
  });
});

describe("PeerView asks to the human: closed and answered (#706 review)", () => {
  const base: InboxItem = {
    id: "1",
    direction: "in",
    kind: "ask",
    from: PEER.name,
    from_peer_id: PEER.peer_id,
    text: "deny me",
    created_at: "2025-01-01T00:00:01Z",
    read: false,
    replied: false,
    correlation_id: "ask-1",
  };

  it("shows an ask the daemon marks unanswerable as Answered, without chips", () => {
    render(
      <PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} inboxItems={[{ ...base, answerable: false }]} onInboxReply={vi.fn()} />,
    );
    expect(screen.getByText("Answered")).toBeInTheDocument();
    expect(screen.queryByRole("group", { name: "Quick answers" })).not.toBeInTheDocument();
  });

  it("drops the chips once an answer lands, even if the item does not update", async () => {
    const reply = vi.fn(async () => ({ action: "acked" }));
    render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} inboxItems={[base]} onInboxReply={reply} />);
    fireEvent.click(screen.getByRole("button", { name: "Got it" }));
    await waitFor(() => expect(screen.queryByRole("group", { name: "Quick answers" })).not.toBeInTheDocument());
    expect(screen.getByText("Answered")).toBeInTheDocument();
    expect(reply).toHaveBeenCalledTimes(1);
  });

  it("waits for the transcript before scrolling a jump, so turns loading above the ask don't push it away", async () => {
    let release: (r: Response) => void = () => {};
    const page = new Promise<Response>((resolve) => (release = resolve));
    const turn = (id: string, ts: string) => ({ role: "assistant", text: `turn ${id}`, timestamp: ts, session_id: "s1", turn_id: id, tool_calls: [] });
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const url = String(input);
        if (!url.includes("/transcript")) return new Promise<Response>(() => {});
        if (url.includes("session_id=s1")) return page;
        return Promise.resolve(new Response(JSON.stringify({ turns: [turn("t9", "2025-01-01T00:00:09Z")], next_before: null }), { status: 200 }));
      }),
    );
    const props = { peer: PEER, apiBase: "", onClose: () => {}, onSent: () => {}, inboxItems: [base], onInboxReply: vi.fn() };
    render(<PeerView {...props} events={[]} focusAsk={{ correlationId: "ask-1", seq: 1 }} />);
    expect(screen.getByTestId("timeline-ask:ask-1")).toBeInTheDocument();
    await act(async () => {
      await new Promise((r) => setTimeout(r, 20));
    });
    expect(fetch).toHaveBeenCalledWith(expect.stringContaining("session_id=s1"), expect.anything());
    expect(scrollSpy).not.toHaveBeenCalledWith({ block: "center" });

    await act(async () => {
      release(new Response(JSON.stringify({ turns: [turn("t0", "2025-01-01T00:00:00Z")], next_before: null }), { status: 200 }));
    });
    expect(await screen.findByText("turn t0")).toBeInTheDocument();
    await waitFor(() => expect(scrollSpy).toHaveBeenCalledWith({ block: "center" }));
  });

  it("waits again for the transcript when the jump returns to a peer opened earlier", async () => {
    const turn = (id: string, ts: string) => ({ role: "assistant", text: `turn ${id}`, timestamp: ts, session_id: "s1", turn_id: id, tool_calls: [] });
    let pending = false;
    let release: (r: Response) => void = () => {};
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const url = String(input);
        if (!url.includes("/peers/peer-1/transcript")) return new Promise<Response>(() => {});
        const body = () => new Response(JSON.stringify({ turns: [turn("t0", "2025-01-01T00:00:00Z")], next_before: null }), { status: 200 });
        if (pending && url.includes("session_id=s1")) return new Promise<Response>((resolve) => (release = resolve));
        return Promise.resolve(body());
      }),
    );
    const props = { apiBase: "", onClose: () => {}, onSent: () => {}, inboxItems: [base], onInboxReply: vi.fn() };
    const withSession = { ...PEER, metadata: { hook_session_id: "s1" } };
    const { rerender } = render(<PeerView {...props} peer={withSession} events={[]} />);
    expect(await screen.findByText("turn t0")).toBeInTheDocument();
    rerender(<PeerView {...props} peer={OTHER} events={[]} />);

    pending = true;
    const jump = { correlationId: "ask-1", seq: 1 };
    rerender(<PeerView {...props} peer={withSession} events={[]} focusAsk={jump} />);
    scrollSpy.mockClear();
    await act(async () => {
      await new Promise((r) => setTimeout(r, 20));
    });
    expect(scrollSpy).not.toHaveBeenCalledWith({ block: "center" });

    await act(async () => {
      release(new Response(JSON.stringify({ turns: [turn("t0", "2025-01-01T00:00:00Z")], next_before: null }), { status: 200 }));
    });
    await waitFor(() => expect(scrollSpy).toHaveBeenCalledWith({ block: "center" }));
  });

  it("scrolls to a jumped-to ask once, not again on every new event", async () => {
    stubTranscript();
    const props = { peer: PEER, apiBase: "", onClose: () => {}, onSent: () => {}, inboxItems: [base], onInboxReply: vi.fn() };
    const jump = { correlationId: "ask-1", seq: 1 }; // the page keeps the jump in state: one object per jump
    const { rerender } = render(<PeerView {...props} events={[]} focusAsk={jump} />);
    await waitFor(() => expect(scrollSpy).toHaveBeenCalledWith({ block: "center" }));
    scrollSpy.mockClear();
    const later = [chatTurn("e9", "later", "2025-01-01T00:00:09Z")];
    rerender(<PeerView {...props} events={later} focusAsk={jump} />);
    await new Promise((r) => setTimeout(r, 10));
    expect(scrollSpy).not.toHaveBeenCalledWith({ block: "center" });

    // A repeat jump to the same ask, with nothing else changed, scrolls again.
    rerender(<PeerView {...props} events={later} focusAsk={{ correlationId: "ask-1", seq: 2 }} />);
    await waitFor(() => expect(scrollSpy).toHaveBeenCalledWith({ block: "center" }));
  });
  it("holds a jumped-to ask in view as new messages land, until the reader scrolls to the bottom", async () => {
    stubTranscript();
    let report: (visible: boolean) => void = () => {};
    vi.stubGlobal(
      "IntersectionObserver",
      class {
        constructor(cb: (entries: { isIntersecting: boolean }[]) => void) {
          report = (visible) => act(() => cb([{ isIntersecting: visible }]));
        }
        observe() {}
        disconnect() {}
      },
    );
    const props = { peer: PEER, apiBase: "", onClose: () => {}, onSent: () => {}, inboxItems: [base], onInboxReply: vi.fn() };
    const jump = { correlationId: "ask-1", seq: 1 };
    const { rerender } = render(<PeerView {...props} events={[]} focusAsk={jump} />);
    await waitFor(() => expect(scrollSpy).toHaveBeenCalledWith({ block: "center" }));
    report(true); // the observer's first report: the ask sits near the bottom
    scrollSpy.mockClear();

    const one = [chatTurn("e8", "next", "2025-01-01T00:00:08Z")];
    rerender(<PeerView {...props} events={one} focusAsk={jump} />);
    expect(scrollSpy).not.toHaveBeenCalled();

    // The new message pushes the bottom out of view; the reader scrolls back down.
    report(false);
    report(true);
    const two = [...one, chatTurn("e9", "later", "2025-01-01T00:00:09Z")];
    rerender(<PeerView {...props} events={two} focusAsk={jump} />);
    expect(scrollSpy).toHaveBeenCalledWith({ block: "end" });
  });
  it("rows that grow after the first paint keep a reader at the newest message; one reading further up stays put", async () => {
    stubTranscript();
    let report: (visible: boolean) => void = () => {};
    vi.stubGlobal("IntersectionObserver", class {
      constructor(cb: (entries: { isIntersecting: boolean }[]) => void) {
        report = (visible) => act(() => cb([{ isIntersecting: visible }]));
      }
      observe() {}
      disconnect() {}
    });
    let grow: () => void = () => {};
    const observed: Element[] = [];
    vi.stubGlobal("ResizeObserver", class {
      constructor(cb: () => void) {
        grow = () => act(() => cb());
      }
      observe(el: Element) { observed.push(el); }
      disconnect() {}
    });
    render(<PeerView peer={PEER} apiBase="" onClose={() => {}} onSent={() => {}} events={[chatTurn("e1", "a long table", "2025-01-01T00:00:01Z")]} />);
    await screen.findByText("a long table");
    // The rows themselves are watched (they grow; the scroller round them doesn't).
    expect(observed).toContain(screen.getByTestId("thread-content"));
    report(true);
    scrollSpy.mockClear();
    grow(); // the table rewrapped
    expect(scrollSpy).toHaveBeenCalledWith({ block: "end" });

    report(false); // the reader scrolled up
    scrollSpy.mockClear();
    grow();
    expect(scrollSpy).not.toHaveBeenCalled();
  });
  it("keeps the hold when the jump itself brings the bottom into view", async () => {
    stubTranscript();
    let report: (visible: boolean) => void = () => {};
    vi.stubGlobal(
      "IntersectionObserver",
      class {
        constructor(cb: (entries: { isIntersecting: boolean }[]) => void) {
          report = (visible) => act(() => cb([{ isIntersecting: visible }]));
        }
        observe() {}
        disconnect() {}
      },
    );
    const props = { peer: PEER, apiBase: "", onClose: () => {}, onSent: () => {}, inboxItems: [base], onInboxReply: vi.fn() };
    const jump = { correlationId: "ask-1", seq: 1 };
    const { rerender } = render(<PeerView {...props} events={[]} />);
    report(true);
    report(false); // the reader scrolled up before jumping
    rerender(<PeerView {...props} events={[]} focusAsk={jump} />);
    await waitFor(() => expect(scrollSpy).toHaveBeenCalledWith({ block: "center" }));
    report(true); // the jump's own scroll lands near the bottom
    scrollSpy.mockClear();

    const one = [chatTurn("e8", "next", "2025-01-01T00:00:08Z")];
    rerender(<PeerView {...props} events={one} focusAsk={jump} />);
    expect(scrollSpy).not.toHaveBeenCalled();
  });
});

describe("PeerView composer answers the newest open ask (#710, app parity)", () => {
  const ask = (id: string, created_at: string, opts: Partial<InboxItem> = {}): InboxItem => ({
    id,
    direction: "in",
    kind: "ask",
    from: PEER.name,
    from_peer_id: PEER.peer_id,
    text: `question ${id}`,
    created_at,
    read: false,
    replied: false,
    correlation_id: `ask-${id}`,
    ...opts,
  });

  it("replies to the newest open ask from the composer, closing it", async () => {
    const reply = vi.fn(async () => ({ action: "acked" }));
    const fetchMock = vi.fn(() => new Promise<Response>(() => {}));
    vi.stubGlobal("fetch", fetchMock);
    const items = [ask("old", "2025-01-01T00:00:01Z"), ask("new", "2025-01-01T00:00:05Z"), ask("done", "2025-01-01T00:00:09Z", { replied: true })];
    render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} inboxItems={items} onInboxReply={reply} />);

    const chip = screen.getByTestId("replying-to");
    expect(chip).toHaveTextContent("Replying to alice");
    expect(chip).toHaveTextContent("question new");

    fireEvent.change(screen.getByTestId("compose-textarea"), { target: { value: "yes, go ahead" } });
    fireEvent.keyDown(screen.getByTestId("compose-textarea"), { key: "Enter" });
    await waitFor(() => expect(reply).toHaveBeenCalledWith("new", { text: "yes, go ahead" }));
    expect(fetchMock).not.toHaveBeenCalledWith(expect.stringContaining("/conversation"), expect.anything());
    await waitFor(() => expect(getDraftText(PEER.peer_id)).toBe(""));
  });

  it("sends a normal ask once Replying to is dismissed, and shows the chip again for a newer ask", async () => {
    const reply = vi.fn(async () => ({}));
    const fetchMock = vi.fn(async () => new Response(JSON.stringify({ correlation_id: "ask-x" }), { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);
    const first = [ask("a", "2025-01-01T00:00:01Z")];
    const props = { peer: PEER, events: [] as Event[], apiBase: "", onClose: () => {}, onSent: () => {}, onInboxReply: reply };
    const { rerender } = render(<PeerView {...props} inboxItems={first} />);

    fireEvent.click(screen.getByRole("button", { name: /Stop replying/ }));
    expect(screen.queryByTestId("replying-to")).not.toBeInTheDocument();

    fireEvent.change(screen.getByTestId("compose-textarea"), { target: { value: "unrelated" } });
    fireEvent.keyDown(screen.getByTestId("compose-textarea"), { key: "Enter" });
    await waitFor(() => expect(fetchMock).toHaveBeenCalledWith("/conversation", expect.anything()));
    expect(reply).not.toHaveBeenCalled();

    rerender(<PeerView {...props} inboxItems={[...first, ask("b", "2025-01-01T00:00:07Z")]} />);
    expect(screen.getByTestId("replying-to")).toHaveTextContent("question b");
  });

  it("shows no Replying to chip without an open ask", () => {
    render(
      <PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} inboxItems={[ask("z", "2025-01-01T00:00:01Z", { answerable: false })]} onInboxReply={vi.fn()} />,
    );
    expect(screen.queryByTestId("replying-to")).not.toBeInTheDocument();
  });

  it("offers no chip for a choice or approval ask, and picks an older plain ask instead", () => {
    const choice = ask("c", "2025-01-01T00:00:08Z", { question: { kind: "choice", options: [{ id: "y", title: "Yes" }] } });
    const approval = ask("p", "2025-01-01T00:00:09Z", { question: { kind: "choice", scope: "tool_permission", options: [{ id: "a", title: "Allow" }] } });
    render(
      <PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} inboxItems={[ask("plain", "2025-01-01T00:00:01Z"), choice, approval]} onInboxReply={vi.fn()} />,
    );
    expect(screen.getByTestId("replying-to")).toHaveTextContent("question plain");
  });

  it("keeps the draft and shows the error when the reply fails", async () => {
    const reply = vi.fn(async () => ({ error: "ask already closed" }));
    render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} inboxItems={[ask("a", "2025-01-01T00:00:01Z")]} onInboxReply={reply} />);
    fireEvent.change(screen.getByTestId("compose-textarea"), { target: { value: "my answer" } });
    fireEvent.keyDown(screen.getByTestId("compose-textarea"), { key: "Enter" });
    expect(await screen.findByText(/ask already closed/)).toBeInTheDocument();
    expect(getDraftText(PEER.peer_id)).toBe("my answer");
  });

  it("keeps the reply target fixed while drafting; a closed target falls back to a new ask", async () => {
    const reply = vi.fn(async () => ({}));
    const fetchMock = vi.fn(async () => new Response(JSON.stringify({ correlation_id: "ask-x" }), { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);
    const a = ask("a", "2025-01-01T00:00:01Z");
    const props = { peer: PEER, events: [] as Event[], apiBase: "", onClose: () => {}, onSent: () => {}, onInboxReply: reply };
    const { rerender } = render(<PeerView {...props} inboxItems={[a]} />);
    fireEvent.change(screen.getByTestId("compose-textarea"), { target: { value: "about a" } });

    // A newer ask arrives mid-draft: the chip stays on the ask the draft answers.
    const b = ask("b", "2025-01-01T00:00:05Z");
    rerender(<PeerView {...props} inboxItems={[a, b]} />);
    expect(screen.getByTestId("replying-to")).toHaveTextContent("question a");

    // That ask closes elsewhere: no chip, and the draft goes out as a new ask.
    rerender(<PeerView {...props} inboxItems={[{ ...a, answerable: false }, b]} />);
    expect(screen.queryByTestId("replying-to")).not.toBeInTheDocument();
    fireEvent.keyDown(screen.getByTestId("compose-textarea"), { key: "Enter" });
    await waitFor(() => expect(fetchMock).toHaveBeenCalledWith("/conversation", expect.anything()));
    expect(reply).not.toHaveBeenCalled();
  });

  it("does not turn a new-message draft into a reply when an ask arrives mid-draft", () => {
    const props = { peer: PEER, events: [] as Event[], apiBase: "", onClose: () => {}, onSent: () => {}, onInboxReply: vi.fn() };
    const { rerender } = render(<PeerView {...props} inboxItems={[]} />);
    fireEvent.change(screen.getByTestId("compose-textarea"), { target: { value: "new topic" } });
    rerender(<PeerView {...props} inboxItems={[ask("a", "2025-01-01T00:00:01Z")]} />);
    expect(screen.queryByTestId("replying-to")).not.toBeInTheDocument();
  });

  it("refuses a file in a reply and keeps the draft", async () => {
    const reply = vi.fn(async () => ({}));
    render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} inboxItems={[ask("a", "2025-01-01T00:00:01Z")]} onInboxReply={reply} />);
    fireEvent.change(screen.getByTestId("compose-textarea"), { target: { value: "see file" } });
    act(() => setDraftFiles(PEER.peer_id, [new File(["x"], "x.txt", { type: "text/plain" })]));
    fireEvent.keyDown(screen.getByTestId("compose-textarea"), { key: "Enter" });
    expect(await screen.findByText(/can't carry a file/)).toBeInTheDocument();
    expect(reply).not.toHaveBeenCalled();
    expect(getDraftText(PEER.peer_id)).toBe("see file");
  });

  it("keeps each peer's reply target across peer switches with drafts open", () => {
    const reply = vi.fn();
    const items = [ask("a1", "2025-01-01T00:00:01Z"), ask("b1", "2025-01-01T00:00:02Z", { from: OTHER.name, from_peer_id: OTHER.peer_id })];
    const props = { events: [] as Event[], apiBase: "", onClose: () => {}, onSent: () => {}, onInboxReply: reply, inboxItems: items };
    const { rerender } = render(<PeerView peer={PEER} {...props} />);
    fireEvent.change(screen.getByTestId("compose-textarea"), { target: { value: "for alice" } });
    rerender(<PeerView peer={OTHER} {...props} />);
    fireEvent.change(screen.getByTestId("compose-textarea"), { target: { value: "for bob" } });
    expect(screen.getByTestId("replying-to")).toHaveTextContent("question b1");

    // A newer ask from alice arrives while we are on bob; back on alice, her draft still answers a1.
    const newer = [...items, ask("a2", "2025-01-01T00:00:09Z")];
    rerender(<PeerView peer={OTHER} {...props} inboxItems={newer} />);
    rerender(<PeerView peer={PEER} {...props} inboxItems={newer} />);
    expect(screen.getByTestId("replying-to")).toHaveTextContent("question a1");
    rerender(<PeerView peer={OTHER} {...props} inboxItems={newer} />);
    expect(screen.getByTestId("replying-to")).toHaveTextContent("question b1");
  });

  it("pins the target when a draft starts with a file", () => {
    const props = { peer: PEER, events: [] as Event[], apiBase: "", onClose: () => {}, onSent: () => {}, onInboxReply: vi.fn() };
    const { rerender } = render(<PeerView {...props} inboxItems={[]} />);
    fireEvent.change(document.querySelector('input[type="file"]') as HTMLInputElement, {
      target: { files: [new File(["x"], "x.txt", { type: "text/plain" })] },
    });
    rerender(<PeerView {...props} inboxItems={[ask("a", "2025-01-01T00:00:01Z")]} />);
    expect(screen.queryByTestId("replying-to")).not.toBeInTheDocument();
  });

  it("one dismissal hides every open ask until a newer one arrives", () => {
    const props = { peer: PEER, events: [] as Event[], apiBase: "", onClose: () => {}, onSent: () => {}, onInboxReply: vi.fn() };
    const two = [ask("old", "2025-01-01T00:00:01Z"), ask("new", "2025-01-01T00:00:05Z")];
    const { rerender } = render(<PeerView {...props} inboxItems={two} />);
    fireEvent.click(screen.getByRole("button", { name: /Stop replying/ }));
    expect(screen.queryByTestId("replying-to")).not.toBeInTheDocument();
    rerender(<PeerView {...props} inboxItems={[...two, ask("newest", "2025-01-01T00:00:09Z")]} />);
    expect(screen.getByTestId("replying-to")).toHaveTextContent("question newest");
  });
});

describe("PeerView shows the human's answer to an ask as their own message (#715)", () => {
  const answered: InboxItem = {
    id: "7",
    direction: "in",
    kind: "ask",
    from: PEER.name,
    from_peer_id: PEER.peer_id,
    text: "Laptop update is live. Quick check: send any message",
    created_at: "2025-01-01T00:00:01Z",
    read: true,
    replied: true,
    answerable: false,
    correlation_id: "ask-7",
    replied_at: "2025-01-01T00:00:05Z",
    reply_surface: "ios",
    reply_text: "Here",
  };
  const props = { peer: PEER, apiBase: "", onClose: () => {}, onSent: () => {}, onInboxReply: vi.fn() };

  it("places the answer after the question, on the human's side, with a hint naming the question", () => {
    const later = chatTurn("e9", "thanks", "2025-01-01T00:00:09Z");
    render(<PeerView {...props} events={[later]} inboxItems={[answered]} />);
    const reply = document.querySelector("[data-inbox-reply='7']") as HTMLElement;
    expect(reply).not.toBeNull();
    expect(within(reply).getByText("Here")).toBeInTheDocument();
    expect(within(reply).getByText(/via ios/)).toBeInTheDocument();
    expect(within(reply).getByRole("button", { name: /Show the question: Laptop update is live/ })).toBeInTheDocument();
    const order = [...document.querySelectorAll("[data-inbox-item], [data-inbox-reply]")].map((el) => el.getAttribute("data-inbox-item") ? "ask" : "reply");
    expect(order).toEqual(["ask", "reply"]);
    const all = document.body.textContent ?? "";
    expect(all.indexOf("Here")).toBeLessThan(all.indexOf("thanks"));
  });

  it("jumps back to the question from the hint", async () => {
    stubTranscript();
    render(<PeerView {...props} events={[]} inboxItems={[answered]} />);
    scrollSpy.mockClear();
    fireEvent.click(screen.getByRole("button", { name: /Show the question/ }));
    expect(screen.getByTestId("timeline-ask:ask-7").className).toContain("ring-2");
    await waitFor(() => expect(scrollSpy).toHaveBeenCalledWith({ block: "center" }));
  });

  it("draws nothing extra without a reply text (an older daemon, or a bare acknowledgement)", () => {
    render(<PeerView {...props} events={[]} inboxItems={[{ ...answered, reply_text: undefined }]} />);
    expect(document.querySelector("[data-inbox-reply]")).toBeNull();
    expect(screen.getByText("Answered")).toBeInTheDocument();
  });

  it("leaves an answer a live turn already carries to that turn (the agent took it while the thread was open)", () => {
    const live: Event = {
      ...chatTurn("e8", '<peer-message from="@prass" type="notify">[ack #ask-7 from @prass] Here</peer-message>', "2025-01-01T00:00:06Z"),
      role: "user",
    };
    render(<PeerView {...props} events={[live]} inboxItems={[answered]} />);
    expect(document.querySelector("[data-inbox-reply]")).toBeNull();
    expect(screen.getByText(/\[ack #ask-7 from @prass\] Here/)).toBeInTheDocument();
  });

  it("leaves an answer the transcript already shows as the human's turn to the transcript", async () => {
    stubTranscript([
      {
        role: "user", text: "[ack #ask-7 from @prass] Here", timestamp: "2025-01-01T00:00:05Z", session_id: "s1", turn_id: "u1", tool_calls: [],
        provenance: { sender: { kind: "human", name: "prass" }, verified: true, correlation_id: "ask-7", body: "Here" },
      },
    ]);
    const withSession = { ...PEER, metadata: { hook_session_id: "s1" } };
    render(<PeerView {...props} peer={withSession} events={[]} inboxItems={[answered]} />);
    await waitFor(() => expect(document.querySelector("[data-inbox-reply]")).toBeNull());
    expect(screen.getByText("Here")).toBeInTheDocument();
  });
});

describe("PeerView Reply on a message and reply hints (#717)", () => {
  const note: InboxItem = {
    id: "inb-n",
    direction: "in",
    kind: "notify",
    from: PEER.name,
    from_peer_id: PEER.peer_id,
    text: "Build is green on main",
    created_at: "2025-01-01T00:00:01Z",
    read: true,
    replied: false,
  };
  const openAsk: InboxItem = {
    ...note,
    id: "inb-q",
    kind: "ask",
    text: "Ship it?",
    correlation_id: "ask-q",
    created_at: "2025-01-01T00:00:03Z",
  };
  const withSession = { ...PEER, metadata: { hook_session_id: "s1" } };
  const base = { apiBase: "", onClose: () => {}, onSent: () => {} };

  it("Reply on an agent's note answers it through the inbox", async () => {
    const reply = vi.fn(async () => ({ action: "asked" }));
    render(<PeerView {...base} peer={PEER} events={[]} inboxItems={[note]} onInboxReply={reply} />);
    expect(screen.queryByTestId("replying-to")).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /Reply to alice: Build is green/ }));
    const chip = screen.getByTestId("replying-to");
    expect(chip).toHaveTextContent("Build is green on main");
    expect(screen.getByTestId("compose-textarea")).toHaveFocus();
    // A quoted message, not one of the agent's questions: Reply, as the app.
    expect(screen.getByTestId("compose-textarea")).toHaveAttribute("placeholder", "Reply");

    fireEvent.change(screen.getByTestId("compose-textarea"), { target: { value: "nice, deploy it" } });
    fireEvent.keyDown(screen.getByTestId("compose-textarea"), { key: "Enter" });
    await waitFor(() => expect(reply).toHaveBeenCalledWith("inb-n", { text: "nice, deploy it" }));
    await waitFor(() => expect(screen.queryByTestId("replying-to")).not.toBeInTheDocument());
    expect(screen.getByText("sent to @alice")).toBeInTheDocument();
  });

  it("offers no Reply on an open choice question: its options answer it", () => {
    const choice: InboxItem = { ...openAsk, id: "inb-c", text: "Deploy now?", question: { kind: "choice", options: [{ id: "y", title: "Yes" }] } };
    render(<PeerView {...base} peer={PEER} events={[]} inboxItems={[choice]} onInboxReply={vi.fn()} />);
    expect(screen.queryByRole("button", { name: /Reply to alice: Deploy now/ })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Yes" })).toBeInTheDocument();
  });

  it("a picked reply wins over the newest open ask, and dismissing it goes back to the ask", () => {
    render(<PeerView {...base} peer={PEER} events={[]} inboxItems={[note, openAsk]} onInboxReply={vi.fn()} />);
    expect(screen.getByTestId("replying-to")).toHaveTextContent("Ship it?");
    fireEvent.click(screen.getByRole("button", { name: /Reply to alice: Build is green/ }));
    expect(screen.getByTestId("replying-to")).toHaveTextContent("Build is green on main");
    fireEvent.click(screen.getByRole("button", { name: "Drop this reply target" }));
    expect(screen.getByTestId("replying-to")).toHaveTextContent("Ship it?");
  });

  it("a pick follows the inbox: an ask answered elsewhere no longer closes, and a vanished item drops it", () => {
    const props = { ...base, peer: PEER, events: [] as Event[], onInboxReply: vi.fn() };
    const { rerender } = render(<PeerView {...props} inboxItems={[openAsk]} />);
    fireEvent.click(screen.getByRole("button", { name: /Reply to alice: Ship it/ }));
    // Answering one of the agent's questions: Reply to <name>; once it no longer closes, a quoted Reply.
    expect(screen.getByTestId("compose-textarea")).toHaveAttribute("placeholder", "Reply to alice");
    rerender(<PeerView {...props} inboxItems={[{ ...openAsk, replied: true, answerable: false }]} />);
    expect(screen.getByTestId("compose-textarea")).toHaveAttribute("placeholder", "Reply");
    rerender(<PeerView {...props} inboxItems={[]} />);
    expect(screen.queryByTestId("replying-to")).not.toBeInTheDocument();
  });

  it("a later send time is dropped when a reply takes the composer", () => {
    render(<PeerView {...base} peer={PEER} events={[]} inboxItems={[note]} onInboxReply={vi.fn()} />);
    openSchedule();
    fireEvent.click(screen.getByRole("button", { name: /later/i }));
    fireEvent.click(screen.getByRole("button", { name: /Reply to alice: Build is green/ }));
    fireEvent.click(screen.getByRole("button", { name: "Drop this reply target" }));
    expect(screen.getByRole("button", { name: /^now$/i })).toHaveAttribute("aria-pressed", "true");
  });

  it("Reply on an agent's turn sends an ask naming the turn", async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/transcript")) {
        return new Response(
          JSON.stringify({
            turns: [{ role: "assistant", text: "PR #12 is up", timestamp: "2025-01-01T00:00:02Z", session_id: "s1", turn_id: "t1", tool_calls: [] }],
            next_before: null,
          }),
          { status: 200 },
        );
      }
      if (url === "/conversation") return new Response(JSON.stringify({ correlation_id: "ask-new" }), { status: 200 });
      return new Promise<Response>(() => {});
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<PeerView {...base} peer={withSession} events={[]} />);

    fireEvent.click(await screen.findByRole("button", { name: /Reply to alice: PR #12 is up/ }));
    expect(screen.getByTestId("replying-to")).toHaveTextContent("PR #12 is up");
    fireEvent.change(screen.getByTestId("compose-textarea"), { target: { value: "merge it" } });
    fireEvent.keyDown(screen.getByTestId("compose-textarea"), { key: "Enter" });
    await waitFor(() => expect(fetchMock).toHaveBeenCalledWith("/conversation", expect.anything()));
    const call = fetchMock.mock.calls.find(([url]) => url === "/conversation") as unknown as [string, RequestInit];
    expect(JSON.parse(call[1].body as string)).toMatchObject({ to: PEER.peer_id, in_reply_to: "t1" });
    await waitFor(() => expect(screen.queryByTestId("replying-to")).not.toBeInTheDocument());
  });

  it("the human's reply shows a hint that jumps to what it answers", async () => {
    stubTranscript([
      {
        role: "user", text: "deploy it", timestamp: "2025-01-01T00:00:05Z", session_id: "s1", turn_id: "u1", tool_calls: [],
        provenance: { sender: { kind: "human", name: "prass" }, verified: true, body: "deploy it", in_reply_to: "inb-n" },
      },
      {
        role: "user", text: "and this", timestamp: "2025-01-01T00:00:06Z", session_id: "s1", turn_id: "u2", tool_calls: [],
        provenance: { sender: { kind: "human", name: "prass" }, verified: true, body: "and this", in_reply_to: "msg-elsewhere" },
      },
      {
        // A broadcast is not in this thread: its hint names nothing to jump to.
        role: "user", text: "ok", timestamp: "2025-01-01T00:00:07Z", session_id: "s1", turn_id: "u3", tool_calls: [],
        provenance: { sender: { kind: "human", name: "prass" }, verified: true, body: "ok", in_reply_to: "inb-b" },
      },
    ]);
    const broadcast: InboxItem = { ...note, id: "inb-b", kind: "broadcast", text: "Mesh-wide: freeze merges" };
    render(<PeerView {...base} peer={withSession} events={[]} inboxItems={[note, broadcast]} onInboxReply={vi.fn()} />);
    const hint = await screen.findByRole("button", { name: /Show the message this replies to: Build is green/ });
    expect(screen.getAllByText("reply to an earlier message")).toHaveLength(2);
    scrollSpy.mockClear();
    fireEvent.click(hint);
    expect(screen.getByTestId("timeline-inbox:inb-n").className).toContain("ring-2");
    await waitFor(() => expect(scrollSpy).toHaveBeenCalledWith({ block: "center" }));
  });
});

describe("PeerView reply that answers an open ask (#734)", () => {
  it("shows the ask closed, adds no pending card, and sends no hint", async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/transcript")) {
        return new Response(
          JSON.stringify({ turns: [{ role: "assistant", text: "Need a go?", timestamp: "2025-01-01T00:00:02Z", session_id: "s1", turn_id: "t1", tool_calls: [] }], next_before: null }),
          { status: 200 },
        );
      }
      if (url === "/conversation") return new Response(JSON.stringify({ correlation_id: "ask-open", answered: "acked" }), { status: 200 });
      return new Promise<Response>(() => {});
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<PeerView peer={{ ...PEER, metadata: { hook_session_id: "s1" } }} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);
    fireEvent.click(await screen.findByRole("button", { name: /Reply to alice: Need a go/ }));
    fireEvent.change(screen.getByTestId("compose-textarea"), { target: { value: "go" } });
    fireEvent.keyDown(screen.getByTestId("compose-textarea"), { key: "Enter" });
    await waitFor(() => expect(screen.getByText("answered")).toBeInTheDocument());
    const call = fetchMock.mock.calls.find(([url]) => url === "/conversation") as unknown as [string, RequestInit];
    expect(JSON.parse(call[1].body as string).text).toBe("go");
    expect(screen.queryByText(/#ASK-OPEN/i)).not.toBeInTheDocument();
  });
});

describe("PeerView for an agent on another machine", () => {
  // Its daemon gives its address (#818); the web sends it as given.
  // As GET /peers?machines=all gives another machine's agent.
  const FAR: Peer = { ...PEER, name: "alice@desk", display_name: "alice@desk", machine: "desk", address: "peer-1@desk", readOn: "desk" };
  // Its chat events come from its machine's stream (home's has none of them).
  class FarStream {
    static all: FarStream[] = [];
    url: string;
    onopen: (() => void) | null = null;
    onmessage: ((e: { data: string }) => void) | null = null;
    onerror: (() => void) | null = null;
    closed = false;
    constructor(url: string) {
      this.url = url;
      FarStream.all.push(this);
    }
    close() {
      this.closed = true;
    }
  }
  beforeEach(() => {
    FarStream.all = [];
    vi.stubGlobal("EventSource", FarStream);
  });
  afterEach(() => vi.unstubAllGlobals());

  it("follows the agent's chat on its own machine's stream, not as the inbox surface", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ turns: [], next_before: null }), { status: 200 })));
    render(<PeerView peer={FAR} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} target="desk" />);
    await waitFor(() => expect(FarStream.all).toHaveLength(1));
    expect(FarStream.all[0].url).toBe("/events/stream?machine=desk");
    act(() => {
      FarStream.all[0].onmessage?.({ data: JSON.stringify(chatTurn("d1", "working on it", "2025-01-01T00:00:01Z")) });
      FarStream.all[0].onmessage?.({ data: JSON.stringify(chatTurn("d2", "someone else", "2025-01-01T00:00:02Z", "peer-2")) });
    });
    expect(await screen.findByText("working on it")).toBeInTheDocument();
    expect(screen.queryByText("someone else")).toBeNull();
  });

  it("opens no other stream for an agent on this machine", () => {
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>(() => {})));
    render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);
    expect(FarStream.all).toHaveLength(0);
  });

  it("matches home's records of it by their remote parts, never by the opaque id: its asks show and take the composer's answer", async () => {
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>(() => {})));
    const ask: InboxItem = {
      // The id is opaque: only from_remote says who it is.
      id: "inb-far", direction: "in", kind: "ask", from: "alice", from_peer_id: "opaque-7f3", from_remote: { machine: "desk", peer_id: "peer-1" }, text: "merge it?",
      created_at: "2025-01-01T00:00:01Z", read: false, replied: false, correlation_id: "ask-far",
    };
    const bare: InboxItem = { ...ask, id: "inb-bare", from_peer_id: "peer-1", from_remote: undefined, text: "a local namesake", correlation_id: "ask-bare" };
    render(<PeerView peer={FAR} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} target="desk" inboxItems={[ask, bare]} onInboxReply={vi.fn()} />);
    expect(within(await screen.findByTestId("timeline-ask:ask-far")).getByText("merge it?")).toBeInTheDocument();
    expect(screen.queryByText("a local namesake")).toBeNull();
    expect(screen.getByText(/Replying to/)).toBeInTheDocument();
  });

  it("reads its transcript there, sends to name@machine through home, and offers no schedule or session controls", async () => {
    const urls: string[] = [];
    const aimed: Record<string, string | null> = {};
    const posts: unknown[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      urls.push(url);
      aimed[url] = new Headers(init?.headers).get("X-Repowire-Machine");
      if (url === "/conversation" && init?.method === "POST") {
        posts.push(JSON.parse(String(init.body)));
        return new Response(JSON.stringify({ ok: true, correlation_id: "ask-9" }), { status: 200 });
      }
      if (url.includes("/transcript")) return new Response(JSON.stringify({ turns: [], next_before: null }), { status: 200 });
      return new Promise<Response>(() => {});
    }));
    render(<PeerView peer={FAR} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} target="desk" />);
    await waitFor(() => expect(urls.some((u) => u.startsWith("/peers/peer-1/transcript"))).toBe(true));
    // Aimed with the header, as every client sends it; never the query parameter.
    expect(urls.filter((u) => u.includes("/transcript")).every((u) => aimed[u] === "desk" && !u.includes("machine="))).toBe(true);
    // Session controls act on the agent's own machine: not offered from here.
    expect(screen.queryByText(/Nudges need|Nudge @/)).toBeNull();

    fireEvent.change(screen.getByTestId("compose-textarea"), { target: { value: "status?" } });
    fireEvent.click(screen.getByLabelText("Send"));
    await waitFor(() => expect(posts).toHaveLength(1));
    // By peer_id: display names collide across same-path agents; identity doesn't.
    expect(posts[0]).toMatchObject({ to: "peer-1@desk", text: "status?" });
    // Where the send stands is read on home among every agent's items: the
    // agent's own key there is opaque, so the web never builds it.
    await waitFor(() => expect(urls.some((u) => u.startsWith("/conversation?peer=*&"))).toBe(true));
    expect(urls.some((u) => u.includes("peer=remote") || u.includes("peer=peer-1"))).toBe(false);
    // Nothing else (inbox, messages, sends) was aimed at the machine.
    expect(urls.filter((u) => !u.includes("/transcript") && !u.includes("/timeline")).every((u) => aimed[u] === null && !u.includes("machine="))).toBe(true);
  });

  it("reads again on the agent's machine when the target changes (home moved, machines arrived)", async () => {
    const reads: (string | null)[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input).includes("/transcript")) {
        reads.push(new Headers(init?.headers).get("X-Repowire-Machine"));
        return new Response(JSON.stringify({ turns: [], next_before: null }), { status: 200 });
      }
      return new Promise<Response>(() => {});
    }));
    const { rerender } = render(<PeerView peer={FAR} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);
    await waitFor(() => expect(reads).toContain(null));
    rerender(<PeerView peer={FAR} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} target="desk" />);
    await waitFor(() => expect(reads).toContain("desk"));
  });

  it("its machine gave no address (an older daemon there): the send says so and nothing goes", async () => {
    const posts: unknown[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input) === "/conversation" && init?.method === "POST") posts.push(init.body);
      return new Promise<Response>(() => {});
    }));
    render(<PeerView peer={{ ...FAR, address: undefined }} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} target="desk" />);
    fireEvent.change(screen.getByTestId("compose-textarea"), { target: { value: "status?" } });
    fireEvent.click(screen.getByLabelText("Send"));
    expect(await screen.findByText("Can't send to @alice@desk: its machine didn't say where. Update Repowire there.")).toBeTruthy();
    expect(posts).toHaveLength(0);
  });

  it("no schedule for another machine's agent", () => {
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>(() => {})));
    render(<PeerView peer={FAR} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} target="desk" />);
    fireEvent.click(screen.getByRole("button", { name: "More options" }));
    expect(screen.queryByRole("menuitemcheckbox", { name: /Schedule/ })).toBeNull();
  });

  it("says the machine is offline when its transcript read finds it gone", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      if (String(input).includes("/transcript")) return new Response(JSON.stringify({ error: "machine_offline" }), { status: 404 });
      return new Promise<Response>(() => {});
    }));
    render(<PeerView peer={FAR} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} target="desk" />);
    expect(await screen.findByText(/desk is offline/)).toBeTruthy();
  });

  it("its info sheet says where it runs and offers only what works from here", () => {
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>(() => {})));
    render(<PeerView peer={FAR} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} target="desk" />);
    fireEvent.click(screen.getByRole("button", { name: "Agent info" }));
    expect(screen.getByTestId("remote-note").textContent).toContain("runs on desk");
    expect(screen.getByTestId("agent-info").textContent).toContain("Addresspeer-1@desk");
    expect(screen.queryByRole("button", { name: /Share a link/ })?.closest(".hidden")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Restart agent" })).toBeNull();
    expect(screen.queryByRole("button", { name: "MCP servers" })).toBeNull();
    expect(screen.getByRole("button", { name: "History" })).toBeTruthy();
  });
});

describe("PeerView agent info (app parity)", () => {
  it("names the machine's kind and version, and badges a local-only circle", () => {
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>(() => {})));
    const local = { ...PEER, circle: "1", circle_shared: false };
    // Found as the machine answering (self), not by the row's host name.
    const machines = [{ id: "laptop", kind: "daemon", backends: [], capabilities: {}, version: "0.22.0", home: true, self: true }];
    render(<PeerView peer={local} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} machines={machines} />);
    fireEvent.click(screen.getByRole("button", { name: "Agent info" }));
    expect(screen.getByTestId("info-machine").textContent).toBe("daemon · 0.22.0 · home");
    expect(within(screen.getByTestId("agent-info")).getByTestId("local-only")).toBeTruthy();
  });

  it("without machines or circle_shared (an older daemon) it names no machine, not even the host, and no badge", () => {
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>(() => {})));
    render(<PeerView peer={{ ...PEER, machine: "my-laptop.local" }} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);
    fireEvent.click(screen.getByRole("button", { name: "Agent info" }));
    expect(screen.queryByTestId("info-machine")).toBeNull();
    expect(screen.getByTestId("agent-info").textContent).not.toContain("my-laptop.local");
    expect(screen.queryByTestId("local-only")).toBeNull();
  });

  it("shows who and where the agent is, keeps Advanced collapsed, and shares a read-only link", async () => {
    const calls: { url: string; init?: RequestInit }[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        calls.push({ url: String(input), init });
        if (String(input) === "/shares" && init?.method === "POST") {
          return new Response(JSON.stringify({ share_id: "sh-1", url: "https://relay.example/s/abc" }), { status: 200 });
        }
        if (String(input).startsWith("/shares/") && init?.method === "DELETE") return new Response(null, { status: 204 });
        return new Promise<Response>(() => {});
      }),
    );
    render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);
    fireEvent.click(screen.getByRole("button", { name: "Agent info" }));
    const info = screen.getByTestId("agent-info");
    expect(info.textContent).toContain(PEER.peer_id);
    expect(info.querySelector("details")?.open).toBe(false);

    fireEvent.click(screen.getByRole("button", { name: /Share a link/ }));
    expect(await screen.findByText("https://relay.example/s/abc")).toBeTruthy();
    expect(JSON.parse(String(calls.find((c) => c.url === "/shares" && c.init?.method === "POST")!.init!.body))).toEqual({ peer_name: PEER.peer_id, permissions: "ro" });
    fireEvent.click(screen.getByRole("button", { name: "stop sharing" }));
    await waitFor(() => expect(calls.some((c) => c.url === "/shares/sh-1" && c.init?.method === "DELETE")).toBe(true));

    fireEvent.click(screen.getByRole("button", { name: "Back to the thread" }));
    expect(screen.queryByTestId("agent-info")).toBeNull();
  });
});

describe("PeerView agent info: review fixes", () => {
  it("the palette's Set description opens the editor on the first run, and only for that visit", () => {
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>(() => {})));
    const { rerender } = render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} editDescriptionSignal={0} />);
    rerender(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} editDescriptionSignal={1} />);
    expect(screen.getByLabelText("Peer description")).toBeTruthy();
    expect(screen.getByTestId("agent-info").querySelector("details")?.open).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Back to the thread" }));
    fireEvent.click(screen.getByRole("button", { name: "Agent info" }));
    expect(screen.getByTestId("agent-info").querySelector("details")?.open).toBe(false);
    expect(screen.queryByLabelText("Peer description")).toBeNull();
  });

  it("finds a live link made earlier, and says so when stopping it fails", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        if (String(input) === "/shares" && !init?.method) {
          return new Response(JSON.stringify([{ share_id: "sh-old", peer_id: PEER.peer_id, url: "https://relay.example/s/old" }]), { status: 200 });
        }
        if (String(input) === "/shares/sh-old") return new Response(JSON.stringify({ detail: "relay unreachable" }), { status: 502 });
        return new Promise<Response>(() => {});
      }),
    );
    render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);
    fireEvent.click(screen.getByRole("button", { name: "Agent info" }));
    expect(await screen.findByText("https://relay.example/s/old")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "stop sharing" }));
    expect(await screen.findByText(/Not stopped: relay unreachable/)).toBeTruthy();
    expect(screen.getByText("https://relay.example/s/old")).toBeTruthy();
  });
});

describe("PeerView composer: a human sends, no ask/notify choice", () => {
  it("offers Attach and Schedule in +, and nothing to choose how it is sent", () => {
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>(() => {})));
    render(<PeerView peer={PEER} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);
    fireEvent.click(screen.getByRole("button", { name: "More options" }));
    const menu = screen.getByRole("menu", { name: "More options" });
    expect(menu.textContent).toContain("Attach a file or photo");
    expect(menu.textContent).toContain("Schedule");
    expect(screen.queryByRole("menuitemradio")).toBeNull();
    expect(menu.textContent).not.toMatch(/notify/i);
  });
});

describe("PeerView labels (#832)", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("titles the agent by its label, and its composer reads Message <label>, as the app", async () => {
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>(() => {})));
    render(<PeerView peer={{ ...PEER, display_name: "orchestrator-claude-code", label: "Orchestrator" }} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);
    expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("Orchestrator");
    expect(screen.getByTestId("compose-textarea")).toHaveAttribute("placeholder", "Message Orchestrator");
  });
});

describe("PeerView without labels (a daemon before #832)", () => {
  afterEach(() => vi.unstubAllGlobals());
  it("titles the agent by its display name, bare (@ is for handles), a blank label included", () => {
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>(() => {})));
    for (const peer of [PEER, { ...PEER, label: "" }]) {
      const { unmount } = render(<PeerView peer={peer} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />);
      expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("alice");
      unmount();
    }
  });
});

describe("several attachments in one composer message", () => {
  const picked = (name: string) => new File([name], name, { type: "application/octet-stream" });
  const composer = () => screen.getByTestId("compose-dropzone");
  const input = () => composer().querySelector('input[type="file"]') as HTMLInputElement;
  const choose = (files: File[]) => fireEvent.change(input(), { target: { files } });
  const mount = (peer = PEER) => <PeerView peer={peer} events={[]} apiBase="" onClose={() => {}} onSent={() => {}} />;
  const uploadResponse = (name: string) => new Response(JSON.stringify({ id: name, path: `/up/${name}`, filename: name }), { status: 200 });

  it("appends picker, paste and drop files in order and removes just one", async () => {
    const uploads: string[] = [];
    let sent: Record<string, unknown> | undefined;
    vi.stubGlobal("fetch", vi.fn(async (url, init) => {
      if (String(url) === "/attachments") {
        const file = (init!.body as FormData).get("file") as File;
        uploads.push(file.name);
        return uploadResponse(file.name);
      }
      if (String(url) === "/conversation") {
        sent = JSON.parse(init!.body as string);
        return new Response(JSON.stringify({ correlation_id: "multi" }), { status: 200 });
      }
      return new Promise<Response>(() => {});
    }));
    render(mount());
    expect(input().multiple).toBe(true);
    expect(input().accept).toBe("");
    const a = picked("a.zip"), b = picked("b.log"), c = picked("c.pdf"), d = picked("d.png");
    choose([a, b]);
    act(() => {
      fireEvent.paste(composer(), { clipboardData: { files: [c] } });
      fireEvent.drop(composer(), { dataTransfer: { files: [d] } });
    });
    fireEvent.click(screen.getByRole("button", { name: "Remove b.log (2)" }));
    expect(getDraftFiles(PEER.peer_id)).toEqual([a, c, d]);
    fireEvent.click(screen.getByLabelText("Send"));
    await waitFor(() => expect(sent).toBeDefined());
    expect(uploads).toEqual(["a.zip", "c.pdf", "d.png"]);
    expect(sent!.attachments).toEqual(["a.zip", "c.pdf", "d.png"].map((name) => ({ id: name, path: `/up/${name}`, filename: name })));
    expect(sent!.text).toBe("[Attachment: /up/a.zip]\n[Attachment: /up/c.pdf]\n[Attachment: /up/d.png]");
    await waitFor(() => expect(getDraftFiles(PEER.peer_id)).toEqual([]));
  });

  it("retries only the second failed upload and preserves the ordered refs", async () => {
    const uploads: string[] = [];
    let attempts = 0;
    let sent: { attachments: { id: string }[] } | undefined;
    vi.stubGlobal("fetch", vi.fn(async (url, init) => {
      if (String(url) === "/attachments") {
        const file = (init!.body as FormData).get("file") as File;
        uploads.push(file.name);
        if (++attempts === 2) return new Response(JSON.stringify({ detail: "try later" }), { status: 503 });
        return uploadResponse(file.name);
      }
      if (String(url) === "/conversation") {
        sent = JSON.parse(init!.body as string);
        return new Response(JSON.stringify({ correlation_id: "multi" }), { status: 200 });
      }
      return new Promise<Response>(() => {});
    }));
    render(mount());
    const a = picked("a.txt"), b = picked("b.txt");
    choose([a, b]);
    fireEvent.click(screen.getByLabelText("Send"));
    expect(await screen.findByText("Attachment 2 of 2 didn't upload (try later)")).toBeInTheDocument();
    expect(getDraftFiles(PEER.peer_id)[0]).toBe(a);
    expect(screen.getByRole("button", { name: "Remove a.txt (1)" })).not.toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(sent).toBeDefined());
    expect(uploads).toEqual(["a.txt", "b.txt", "b.txt"]);
    expect(sent!.attachments.map((ref) => ref.id)).toEqual(["a.txt", "b.txt"]);
  });

  it.each([false, true])("retains all landed files after send failure; deliberate edit=%s", async (edit) => {
    const uploads: string[] = [];
    let sends = 0;
    vi.stubGlobal("fetch", vi.fn(async (url, init) => {
      if (String(url) === "/attachments") {
        const file = (init!.body as FormData).get("file") as File;
        uploads.push(file.name);
        return uploadResponse(file.name);
      }
      if (String(url) === "/conversation") return ++sends === 1
        ? new Response(JSON.stringify({ detail: "busy" }), { status: 503 })
        : new Response(JSON.stringify({ correlation_id: "multi" }), { status: 200 });
      return new Promise<Response>(() => {});
    }));
    render(mount());
    const a = picked("a.txt"), b = picked("b.txt");
    choose([a, b]);
    fireEvent.click(screen.getByLabelText("Send"));
    expect(await screen.findByText("busy")).toBeInTheDocument();
    if (edit) {
      fireEvent.click(screen.getByRole("button", { name: "Remove a.txt (1)" }));
      choose([a]); // same File object: deliberate edits retain its landed ref.
    }
    fireEvent.click(screen.getByRole("button", { name: edit ? "Send" : "Retry" }));
    await waitFor(() => expect(sends).toBe(2));
    expect(uploads).toEqual(["a.txt", "b.txt"]);
  });

  it("rejects an invalid incoming batch atomically and leaves ordinary text paste/drop alone", () => {
    render(mount());
    const a = picked("kept.txt");
    choose([a]);
    choose(Array.from({ length: 10 }, (_, i) => picked(`${i}.txt`)));
    expect(screen.getByText("Up to 10 attachments in one message.")).toBeInTheDocument();
    expect(getDraftFiles(PEER.peer_id)).toEqual([a]);
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    const big = new File([new Uint8Array(10 * 1024 * 1024 + 1)], "big.bin");
    fireEvent.drop(composer(), { dataTransfer: { files: [picked("valid.txt"), big] } });
    expect(screen.getByText("That file is 10,485,761 bytes. Attachments can be up to 10 MB.")).toBeInTheDocument();
    expect(getDraftFiles(PEER.peer_id)).toEqual([a]);
    expect(fireEvent.paste(composer(), { clipboardData: { files: [] } })).toBe(true);
    expect(fireEvent.drop(composer(), { dataTransfer: { files: [] } })).toBe(true);
  });

  it("locks every file edit path only for the in-flight draft and clears only that peer on completion", async () => {
    let release: (r: Response) => void = () => {};
    vi.stubGlobal("fetch", vi.fn(async (url) => {
      if (String(url) === "/attachments") return new Promise<Response>((resolve) => { release = resolve; });
      if (String(url) === "/conversation") return new Response(JSON.stringify({ correlation_id: "old" }), { status: 200 });
      return new Promise<Response>(() => {});
    }));
    const view = render(mount());
    const a = picked("old.txt"), b = picked("new.txt");
    choose([a]);
    fireEvent.click(screen.getByLabelText("Send"));
    expect(await screen.findByTestId("send-step")).toHaveTextContent("Uploading 1 of 1");
    expect(screen.getByRole("button", { name: "Remove old.txt (1)" })).toBeDisabled();
    choose([b]);
    fireEvent.paste(composer(), { clipboardData: { files: [b] } });
    fireEvent.drop(composer(), { dataTransfer: { files: [b] } });
    expect(getDraftFiles(PEER.peer_id)).toEqual([a]);
    view.rerender(mount(OTHER));
    choose([b]);
    fireEvent.change(screen.getByTestId("compose-textarea"), { target: { value: "keep me" } });
    expect(getDraftFiles(OTHER.peer_id)).toEqual([b]);
    await act(async () => release(uploadResponse("old.txt")));
    await waitFor(() => expect(getDraftFiles(PEER.peer_id)).toEqual([]));
    expect(getDraftFiles(OTHER.peer_id)[0]).toBe(b);
    expect(getDraftText(OTHER.peer_id)).toBe("keep me");
  });
});
