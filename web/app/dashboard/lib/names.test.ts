import { describe, expect, it } from "vitest";
import { nameOf } from "./names";
import type { Peer } from "../types";

const desk = { machine: "desk", peer_id: "peer-9" };
const agent = (over: Partial<Peer>): Peer => ({ peer_id: "p", name: "p", display_name: "p", status: "online", circle: "team", path: "/tmp", machine: "host.local", ...over }) as Peer;

describe("nameOf: one rule for every sender and party", () => {
  it("a loaded agent's name first: home's by peer_id, another machine's by its parts, as name@machine", () => {
    const loaded = [agent({ peer_id: "repow-a", display_name: "alpha" }), agent({ peer_id: "peer-9", display_name: "bravo", readOn: "desk" })];
    expect(nameOf({ name: "old-alpha", peer_id: "repow-a" }, loaded)).toBe("@alpha");
    expect(nameOf({ name: "", remote: desk, peer_id: "remote:desk:peer-9" }, loaded)).toBe("@bravo@desk");
    // An agent elsewhere is never matched by its opaque id, nor a home agent by a remote's parts.
    expect(nameOf({ name: "", peer_id: "peer-9" }, loaded)).toBe("an agent");
  });

  it("else the recorded name, as given", () => {
    expect(nameOf({ name: "reviewer", peer_id: "repow-r" })).toBe("@reviewer");
    expect(nameOf({ name: "peer-9@desk", remote: desk })).toBe("@peer-9@desk");
  });

  it("else an agent on its machine; never an id", () => {
    expect(nameOf({ name: "", remote: desk, peer_id: "remote:desk:peer-9" })).toBe("an agent on desk");
    expect(nameOf({ remote: desk })).toBe("an agent on desk");
    expect(nameOf({ name: "", peer_id: "repow-x" })).toBe("an agent");
  });
});

describe("a closer named by the same rule", () => {
  it("an ask withdrawn by a nameless agent on another machine reads by an agent on its machine", async () => {
    const { resolutionLabel } = await import("./peerAsks");
    const item = { id: "inb-1", direction: "in", kind: "ask", from: "", from_peer_id: "remote:desk:peer-9", from_remote: desk, text: "x", created_at: "2026-12-02T10:00:00Z", read: false, replied: false, resolution: "withdrawn", resolved_by: "remote:desk:peer-9" } as Parameters<typeof resolutionLabel>[0];
    expect(resolutionLabel(item)).toBe("Withdrawn by an agent on desk");
  });
});
