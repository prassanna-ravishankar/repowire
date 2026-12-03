import { describe, expect, it } from "vitest";
import { peerEventEffect } from "./peerEvents";
import type { Event, Peer } from "../types";

const peer = (over: Partial<Peer>): Peer => ({ peer_id: "p1", name: "alpha", display_name: "alpha", status: "online", machine: "laptop", path: "/w", circle: "default", ...over }) as Peer;
const ev = (over: Partial<Event> & Record<string, unknown>): Event => ({ id: "ev-1", type: "peer_status", timestamp: "2026-12-03T10:00:00Z", ...over }) as Event;
const patched = (rows: Peer[], event: Event) => {
  const effect = peerEventEffect(rows, event);
  if (!effect || effect === "read") throw new Error(`expected a patch, got ${String(effect)}`);
  return effect.patch;
};

describe("peerEventEffect: the rule web and iOS share", () => {
  it("a status event patches status, turn_state when given, and last_seen on its row only", () => {
    const rows = [peer({ turn_state: "idle" }), peer({ peer_id: "p2", name: "bravo" })];
    const out = patched(rows, ev({ peer_id: "p1", status: "busy", turn_state: "working" }));
    expect(out[0]).toMatchObject({ status: "busy", turn_state: "working", last_seen: "2026-12-03T10:00:00Z" });
    expect(out[1]).toBe(rows[1]);
    expect(patched(rows, ev({ type: "peer_offline", peer_id: "p1" }))[0].status).toBe("offline");
    expect(patched(rows, ev({ type: "status_change", peer_id: "p1", status: "busy" }))[0].status).toBe("busy");
  });

  it("without turn_state the row keeps its turn: never guessed, never cleared", () => {
    expect(patched([peer({ turn_state: "awaiting_input" })], ev({ peer_id: "p1", status: "online" }))[0].turn_state).toBe("awaiting_input");
    expect(patched([peer({ turn_state: "idle" })], ev({ peer_id: "p1", status: "busy" }))[0].turn_state).toBe("idle");
    expect(patched([peer({ turn_state: "working" })], ev({ peer_id: "p1", status: "online" }))[0].turn_state).toBe("working");
  });

  it("peer_online with a status is a status event; without one it reads the list", () => {
    expect(patched([peer({ status: "offline" })], ev({ type: "peer_online", peer_id: "p1", status: "online", turn_state: "idle" }))[0]).toMatchObject({ status: "online", turn_state: "idle" });
    expect(peerEventEffect([peer({})], ev({ type: "peer_online", peer_id: "p1" }))).toBe("read");
  });

  it("another machine's row is matched by remote{} parts, never by its id here", () => {
    const far = peer({ peer_id: "p9", readOn: "desk" });
    const here = peer({ peer_id: "p9" });
    const out = patched([here, far], ev({ peer_id: "opaque", remote: { machine: "desk", peer_id: "p9" }, status: "busy" }));
    expect(out[0]).toBe(here);
    expect(out[1].status).toBe("busy");
  });

  it("a status event for no listed row reads; roster events read; notices do nothing", () => {
    const rows = [peer({})];
    expect(peerEventEffect(rows, ev({ peer_id: "new", status: "busy" }))).toBe("read");
    expect(peerEventEffect(rows, ev({ peer_id: "p1", status: "error" }))).toBeNull();
    for (const type of ["peer_reaped", "peer_renamed", "peer_updated"] as const) expect(peerEventEffect(rows, ev({ type, peer_id: "p1" }))).toBe("read");
    for (const type of ["peer_contradiction", "peer_not_addressable", "offline_peer_still_has_runtime_evidence"] as const) expect(peerEventEffect(rows, ev({ type, peer_id: "p1" }))).toBeNull();
  });
});
