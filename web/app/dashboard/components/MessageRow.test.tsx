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
