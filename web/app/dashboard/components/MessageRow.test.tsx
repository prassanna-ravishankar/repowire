import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { MessageRow } from "./MessageRow";
import type { ConvItem } from "../lib/conversation";

const human = { name: "human", role: "human" };
const agent = { peer_id: "p-1", name: "builder", role: "agent" };
const item = (over: Partial<ConvItem>): ConvItem =>
  ({ id: "inb-1", source: "inbox", kind: "message", type: "notify", peer: "p-1", excerpt: "rebase please", text: "rebase please", created_at: "2026-12-08T10:00:00Z", ...over }) as ConvItem;

afterEach(() => vi.unstubAllGlobals());

describe("MessageRow: mail (Read, Done)", () => {
  it("shows your send's state quietly under it: sent, then read", () => {
    const { rerender } = render(<MessageRow item={item({ from: human, to: agent, state: "sent" })} apiBase="" onReply={() => {}} />);
    expect(screen.getByTestId("send-state").textContent).toBe("sent");
    rerender(<MessageRow item={item({ from: human, to: agent, state: "read", read_at: "2026-12-08T10:01:00Z" })} apiBase="" onReply={() => {}} />);
    expect(screen.getByTestId("send-state").textContent).toBe("read");
    expect(screen.getByTestId("send-state").getAttribute("title")).toBe("2026-12-08T10:01:00Z");
    rerender(<MessageRow item={item({ from: human, to: agent, state: "failed" })} apiBase="" onReply={() => {}} />);
    expect(screen.getByTestId("send-state").textContent).toBe("not delivered");
  });

  it("shows an uncertain send's warning from the record, with no retry (#1435)", () => {
    const warning = "delivery to bob@beta is uncertain; do not resend";
    render(<MessageRow item={item({ from: human, to: agent, state: "sent", delivery: "uncertain", delivery_warning: warning })} apiBase="" onReply={() => {}} />);
    expect(screen.getByTestId("delivery-warning").textContent).toBe(warning);
    expect(screen.queryByRole("button", { name: /retry|resend/i })).toBeNull();
  });

  it("keeps an older daemon's open send as waiting for a reply", () => {
    render(<MessageRow item={item({ from: human, to: agent, kind: "ask", state: "open" })} apiBase="" onReply={() => {}} />);
    expect(screen.getByTestId("send-state").textContent).toBe("waiting for a reply");
  });

  it("offers Done on an agent's question, which closes it with an empty reply", async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(JSON.stringify({ action: "answered" }), { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);
    render(<MessageRow item={item({ id: "inb-q", from: agent, to: human, kind: "ask", state: "open", excerpt: "ship it?", text: "ship it?" })} apiBase="" onReply={() => {}} />);
    expect(screen.getByText("question")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Done" }));
    await waitFor(() => expect(fetchMock).toHaveBeenCalled());
    const [url, init] = fetchMock.mock.calls[0];
    expect(url).toBe("/inbox/inb-q/reply");
    expect(JSON.parse(init.body)).toEqual({ surface: "dashboard", text: "" });
  });

  it("shows an empty answer as Done", () => {
    render(<MessageRow item={item({ from: agent, to: human, kind: "ask", state: "answered", answer: { text: "" } } as Partial<ConvItem>)} apiBase="" onReply={() => {}} />);
    expect(screen.getByText("Done")).toBeTruthy();
  });
});

describe("MessageRow: a finished turn's done card", () => {
  const turn = { session_id: "s", turn_id: "t", started_at: "2026-12-08T10:00:00Z", tools: 6, subagents: 0 };
  const result = {
    changes: { added: 120, removed: 34, files: 5 },
    tests: { command: "go test -race ./...", passed: true },
    pr: "https://github.com/o/r/pull/1072",
  };

  it("shows what it changed, its last test run and the PR, under the turn line", () => {
    render(<MessageRow item={item({ from: agent, to: human, turn: { ...turn, ended_at: "2026-12-08T10:03:00Z", result } })} apiBase="" onReply={() => {}} />);
    const card = screen.getByTestId("turn-result");
    expect(card.textContent).toContain("+120 −34 in 5 files");
    expect(card.textContent).toContain("Tests passed: go test -race ./...");
    const pr = screen.getByTestId("turn-pr");
    expect(pr.textContent).toBe("Pull request #1072");
    expect(pr.getAttribute("href")).toBe(result.pr);
    expect(pr.getAttribute("target")).toBe("_blank");
    // Each word is one unit: the command breaks only at its spaces.
    const words = Array.from(screen.getByTestId("turn-command").querySelectorAll(".inline-block")).map((w) => w.textContent);
    expect(words).toEqual(["go", "test", "-race", "./..."]);
    expect(screen.getByTestId("turn-command").textContent).toBe("go test -race ./...");
  });

  it("says failed, or ran when its result isn't known; 1 file", () => {
    const { rerender } = render(
      <MessageRow item={item({ from: agent, turn: { ...turn, ended_at: "2026-12-08T10:03:00Z", result: { tests: { command: "npm test", passed: false } } } })} apiBase="" onReply={() => {}} />,
    );
    expect(screen.getByTestId("turn-result").textContent).toBe("Tests failed: npm test");
    rerender(
      <MessageRow
        item={item({ from: agent, turn: { ...turn, ended_at: "2026-12-08T10:03:00Z", result: { changes: { added: 1, removed: 0, files: 1 }, tests: { command: "npm test | tail", passed: null } } } })}
        apiBase=""
        onReply={() => {}}
      />,
    );
    expect(screen.getByTestId("turn-result").textContent).toContain("in 1 file");
    expect(screen.getByTestId("turn-result").textContent).toContain("Tests ran: npm test | tail");
    expect(screen.queryByTestId("turn-pr")).toBeNull();
  });

  it("shows none while the turn runs, or without a result", () => {
    const { rerender } = render(<MessageRow item={item({ from: agent, turn: { ...turn, result } })} apiBase="" onReply={() => {}} />);
    expect(screen.queryByTestId("turn-result")).toBeNull();
    rerender(<MessageRow item={item({ from: agent, turn: { ...turn, ended_at: "2026-12-08T10:03:00Z" } })} apiBase="" onReply={() => {}} />);
    expect(screen.queryByTestId("turn-result")).toBeNull();
  });
});
