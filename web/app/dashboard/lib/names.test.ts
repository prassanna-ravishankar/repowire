import { describe, expect, it } from "vitest";
import { handleOf, nameOf } from "./names";
import { labelOf, peerName } from "../types";
import type { Peer } from "../types";

const desk = { machine: "desk", peer_id: "peer-9" };
const agent = (over: Partial<Peer>): Peer => ({ peer_id: "p", name: "p", display_name: "p", status: "online", circle: "team", path: "/tmp", machine: "host.local", ...over }) as Peer;

describe("nameOf: one rule for every sender and party (names bare; handleOf adds the @)", () => {
  it("a loaded agent's name first: home's by peer_id, another machine's by its parts, as name@machine", () => {
    const loaded = [agent({ peer_id: "repow-a", display_name: "alpha" }), agent({ peer_id: "peer-9", display_name: "bravo@desk", readOn: "desk" })];
    expect(nameOf({ name: "old-alpha", peer_id: "repow-a" }, loaded)).toBe("alpha");
    expect(handleOf({ name: "old-alpha", peer_id: "repow-a" }, loaded)).toBe("@alpha");
    expect(nameOf({ name: "", remote: desk, peer_id: "remote:desk:peer-9" }, loaded)).toBe("bravo@desk");
    expect(handleOf({ name: "", remote: desk, peer_id: "remote:desk:peer-9" }, loaded)).toBe("@bravo@desk");
    // An agent elsewhere is never matched by its opaque id, nor a home agent by a remote's parts.
    expect(nameOf({ name: "", peer_id: "peer-9" }, loaded)).toBe("an agent");
  });

  it("else the recorded name, as given", () => {
    expect(nameOf({ name: "reviewer", peer_id: "repow-r" })).toBe("reviewer");
    expect(handleOf({ name: "reviewer", peer_id: "repow-r" })).toBe("@reviewer");
    expect(nameOf({ name: "peer-9@desk", remote: desk })).toBe("peer-9@desk");
    expect(handleOf({ name: "peer-9@desk", remote: desk })).toBe("@peer-9@desk");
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

describe("labels (#832): the name a person reads, the handle kept for addresses", () => {
  it("the daemon's label first, the loaded agent's before the record's", () => {
    const loaded = [agent({ peer_id: "orch-1", display_name: "orchestrator-claude-code", label: "Orchestrator" })];
    expect(nameOf({ name: "orchestrator-claude-code", peer_id: "orch-1" }, loaded)).toBe("Orchestrator");
    expect(nameOf({ name: "repowire-3-claude-code", label: "Repowire 3", peer_id: "r3" })).toBe("Repowire 3");
    // A record without one keeps its handle: a shared label already fell back daemon-side.
    expect(nameOf({ name: "reviewer", peer_id: "rev" })).toBe("reviewer");
    expect(handleOf({ name: "reviewer", peer_id: "rev" })).toBe("@reviewer");
  });

  it("an agent read from another machine reads with it, as home's daemon names it", () => {
    // As GET /peers?machines=all (or peersOn) gives it: labelled with its machine.
    const bob = agent({ peer_id: "peer-9", display_name: "bob-claude-code@desk", label: "Bob on desk", readOn: "desk" });
    expect(labelOf(bob)).toBe("Bob on desk");
    expect(peerName(bob)).toBe("Bob on desk");
    expect(nameOf({ name: "", remote: desk, peer_id: "remote:desk:peer-9" }, [bob])).toBe("Bob on desk");
    // The record home's daemon labelled already says where.
    expect(nameOf({ name: "bob-claude-code@desk", label: "Bob on desk", remote: desk })).toBe("Bob on desk");
  });

  it("no label: the display name, bare (the @ is the handle's); no name either: an agent", () => {
    expect(peerName(agent({ display_name: "alpha" }))).toBe("alpha");
    expect(nameOf({ name: "", label: "", remote: desk })).toBe("an agent on desk");
    // A blank label is no label: never an empty name.
    expect(nameOf({ name: "reviewer", label: "", peer_id: "rev" })).toBe("reviewer");
    expect(handleOf({ name: "reviewer", label: "", peer_id: "rev" })).toBe("@reviewer");
    expect(nameOf({ name: "x", peer_id: "orch-1" }, [agent({ peer_id: "orch-1", display_name: "orchestrator", label: "" })])).toBe("orchestrator");
    expect(handleOf({ name: "x", peer_id: "orch-1" }, [agent({ peer_id: "orch-1", display_name: "orchestrator", label: "" })])).toBe("@orchestrator");
  });

  it("handleOf never uses the label: outcomes say who was addressed", () => {
    const loaded = [agent({ peer_id: "orch-1", display_name: "orchestrator-claude-code", label: "Orchestrator" })];
    expect(handleOf({ name: "orchestrator-claude-code", label: "Orchestrator", peer_id: "orch-1" }, loaded)).toBe("@orchestrator-claude-code");
  });
});
