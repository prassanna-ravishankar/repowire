import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ForwardPanel } from "./Forward";

afterEach(() => vi.unstubAllGlobals());

function answer(body: unknown) {
  const posts: unknown[] = [];
  vi.stubGlobal("fetch", vi.fn(async (_url: string, init?: RequestInit) => {
    posts.push(JSON.parse(String(init?.body)));
    return new Response(JSON.stringify({ ok: true, ...(body as object) }), { status: 200 });
  }));
  return posts;
}

const AGENTS = [
  { peer_id: "repow-a", name: "alpha" },
  { peer_id: "repow-b@desk", name: "bravo@desk" },
];

describe("ForwardPanel across machines", () => {
  it("forwards to another machine's agent as peer_id@machine", async () => {
    const posts = answer({ forwarded: "sent" });
    render(<ForwardPanel itemId="inb-1" apiBase="" agents={AGENTS} onDone={() => {}} />);
    fireEvent.change(screen.getByLabelText("Forward to"), { target: { value: "repow-b@desk" } });
    fireEvent.click(screen.getByRole("button", { name: "Forward" }));
    expect((await screen.findByRole("status")).textContent).toBe("forwarded to @bravo@desk");
    expect(posts[0]).toMatchObject({ to: "repow-b@desk", forward: "inb-1" });
  });

  it("an open ask forwarded across machines stays the human's: says a copy went", async () => {
    answer({ forwarded: "sent", kept_ask: "ask-7" });
    render(<ForwardPanel itemId="inb-2" apiBase="" agents={AGENTS} onDone={() => {}} />);
    fireEvent.change(screen.getByLabelText("Forward to"), { target: { value: "repow-b@desk" } });
    fireEvent.click(screen.getByRole("button", { name: "Forward" }));
    await waitFor(() => expect(screen.getByRole("status").textContent).toBe("Copy sent to @bravo@desk; still yours to answer"));
  });
});
