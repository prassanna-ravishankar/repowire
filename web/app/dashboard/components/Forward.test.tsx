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

// to: the address each agent's daemon gives; the web sends it as given.
const AGENTS = [
  { peer_id: "repow-a", name: "alpha", to: "repow-a@laptop" },
  { peer_id: "repow-b", name: "bravo@desk", to: "repow-b@desk" },
];

describe("ForwardPanel across machines", () => {
  it("forwards to another machine's agent at the address its daemon gives", async () => {
    const posts = answer({ forwarded: "sent" });
    render(<ForwardPanel itemId="inb-1" apiBase="" agents={AGENTS} onDone={() => {}} />);
    fireEvent.change(screen.getByLabelText("Forward to"), { target: { value: "repow-b" } });
    fireEvent.click(screen.getByRole("button", { name: "Forward" }));
    expect((await screen.findByRole("status")).textContent).toBe("Forwarded to @bravo@desk");
    expect(posts[0]).toMatchObject({ to: "repow-b@desk", forward: "inb-1" });
  });

  it("an open ask forwarded across machines stays the human's: says a copy went", async () => {
    answer({ forwarded: "sent", kept_ask: "ask-7" });
    render(<ForwardPanel itemId="inb-2" apiBase="" agents={AGENTS} onDone={() => {}} />);
    fireEvent.change(screen.getByLabelText("Forward to"), { target: { value: "repow-b" } });
    fireEvent.click(screen.getByRole("button", { name: "Forward" }));
    await waitFor(() => expect(screen.getByRole("status").textContent).toBe("Copy sent to @bravo@desk; still yours to answer"));
  });
});

describe("ForwardPanel: an agent whose machine gave no address", () => {
  it("is listed with the reason and can't be picked; the default is one that can", async () => {
    const posts = answer({ forwarded: "sent" });
    const agents = [
      // Its label is how the list names it; the sentence about where to send names the handle.
      { peer_id: "repow-c", name: "charlie@box", label: "Charlie on box", to: null },
      { peer_id: "repow-a", name: "alpha", to: "repow-a" },
    ];
    render(<ForwardPanel itemId="inb-3" apiBase="" agents={agents} onDone={() => {}} />);
    const pick = screen.getByLabelText("Forward to") as HTMLSelectElement;
    const charlie = [...pick.options].find((o) => o.value === "repow-c")!;
    expect(charlie.disabled).toBe(true);
    expect(charlie.textContent).toBe("Can't send to @charlie@box: its machine didn't say where. Update Repowire there.");
    expect(pick.value).toBe("repow-a");
    fireEvent.click(screen.getByRole("button", { name: "Forward" }));
    await waitFor(() => expect(posts).toHaveLength(1));
    expect(posts[0]).toMatchObject({ to: "repow-a", forward: "inb-3" });
  });
});

describe("ForwardPanel labels (#832)", () => {
  it("lists agents by label and says where it went by handle", async () => {
    answer({ forwarded: "sent" });
    const agents = [
      { peer_id: "repow-a", name: "alpha", to: "repow-a@laptop" },
      { peer_id: "repow-r", name: "repowire-3-claude-code", label: "Repowire 3", to: "repow-r@laptop" },
    ];
    render(<ForwardPanel itemId="inb-1" apiBase="" agents={agents} onDone={() => {}} />);
    const options = Array.from((screen.getByLabelText("Forward to") as HTMLSelectElement).options).map((o) => o.textContent);
    expect(options).toEqual(["alpha", "Repowire 3"]);
    fireEvent.change(screen.getByLabelText("Forward to"), { target: { value: "repow-r" } });
    fireEvent.click(screen.getByRole("button", { name: "Forward" }));
    expect((await screen.findByRole("status")).textContent).toBe("Forwarded to @repowire-3-claude-code");
  });
});
