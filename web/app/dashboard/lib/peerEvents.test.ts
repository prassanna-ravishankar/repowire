import { describe, expect, it } from "vitest";
import { applyPeerEvent, turnUnknown } from "./peerEvents";
import type { Event, Peer } from "../types";

const peer = (over: Partial<Peer>): Peer => ({ peer_id: "p1", name: "alpha", display_name: "alpha", status: "online", machine: "laptop", path: "/w", circle: "default", ...over }) as Peer;
const ev = (over: Partial<Event> & Record<string, unknown>): Event => ({ id: "ev-1", type: "peer_status", timestamp: "2026-12-03T10:00:00Z", ...over }) as Event;

describe("applyPeerEvent: status changes are applied to the row, anything else reads again", () => {
  it("a status change sets status and last_seen; busy is working, online ends a working turn", () => {
    const rows = [peer({}), peer({ peer_id: "p2", name: "bravo" })];
    const busy = applyPeerEvent(rows, ev({ peer_id: "p1", status: "busy" }))!;
    expect(busy[0]).toMatchObject({ status: "busy", turn_state: "working", last_seen: "2026-12-03T10:00:00Z" });
    expect(busy[1]).toBe(rows[1]);
    expect(applyPeerEvent(busy, ev({ peer_id: "p1", status: "online" }))![0]).toMatchObject({ status: "online", turn_state: "idle" });
    expect(applyPeerEvent(rows, ev({ type: "peer_offline", peer_id: "p1" }))![0].status).toBe("offline");
    expect(applyPeerEvent(rows, ev({ type: "peer_online", peer_id: "p1" }))![0].status).toBe("online");
  });

  it("a turn the event gives wins: an online agent awaiting input", () => {
    expect(applyPeerEvent([peer({ turn_state: "working" })], ev({ peer_id: "p1", status: "online", turn_state: "awaiting_input" }))![0].turn_state).toBe("awaiting_input");
  });

  it("an agent on another machine is found by its parts, never by its id here", () => {
    const far = peer({ peer_id: "p9", readOn: "desk" });
    const here = peer({ peer_id: "p9" });
    const out = applyPeerEvent([here, far], ev({ peer_id: "opaque", remote: { machine: "desk", peer_id: "p9" }, status: "busy" }))!;
    expect(out[0]).toBe(here);
    expect(out[1].status).toBe("busy");
  });

  it("reads again for an agent not listed yet, an unknown status, and any change in who is listed", () => {
    const rows = [peer({})];
    expect(applyPeerEvent(rows, ev({ type: "peer_online", peer_id: "new" }))).toBeNull();
    expect(applyPeerEvent(rows, ev({ peer_id: "p1", status: "error" }))).toBeNull();
    for (const type of ["peer_renamed", "peer_reaped", "peer_updated", "peer_not_addressable", "peer_contradiction"] as const) {
      expect(applyPeerEvent(rows, ev({ type, peer_id: "p1" }))).toBeNull();
    }
  });
});

describe("turnUnknown: online without its turn is idle or awaiting input, which only the daemon knows", () => {
  it("is true only for an online event without turn_state", () => {
    expect(turnUnknown(ev({ peer_id: "p1", status: "online" }))).toBe(true);
    expect(turnUnknown(ev({ type: "peer_online", peer_id: "p1" }))).toBe(true);
    expect(turnUnknown(ev({ peer_id: "p1", status: "online", turn_state: "awaiting_input" }))).toBe(false);
    expect(turnUnknown(ev({ peer_id: "p1", status: "busy" }))).toBe(false);
    expect(turnUnknown(ev({ type: "peer_offline", peer_id: "p1" }))).toBe(false);
  });
});
