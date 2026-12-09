import { afterEach, describe, expect, it, vi } from "vitest";
import { changesEverywhere, noChanges } from "./changes";
import type { Peer } from "../types";

const peer = (id: string, readOn?: string) => ({ peer_id: id, name: id, display_name: id, status: "online", machine: "m", path: "/w", circle: "1", readOn }) as Peer;
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });

afterEach(() => vi.unstubAllGlobals());

describe("changesEverywhere", () => {
  it("reads home, then each other machine through the tunnel, one at a time", async () => {
    const order: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (_url: string, init?: RequestInit) => {
        const machine = new Headers(init?.headers).get("X-Repowire-Machine") ?? "home";
        order.push(machine);
        return json({ changes: { [`p-${machine}`]: { session_id: "s", added: 1, removed: 2, files: 1 } } });
      }),
    );
    const got = await changesEverywhere("", ["desk"], [], {});
    expect(order).toEqual(["home", "desk"]);
    expect(Object.keys(got).sort()).toEqual(["p-desk", "p-home"]);
  });

  it("keeps what a machine said last when it can't say now; an older daemon (404) has none", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async (_url: string, init?: RequestInit) => (new Headers(init?.headers).get("X-Repowire-Machine") === "desk" ? json({ detail: "busy" }, 429) : json({}, 404))),
    );
    const last = { "p-desk": { session_id: "s", added: 5, removed: 1, files: 2 }, "p-home": { session_id: "h", added: 9, removed: 9, files: 1 } };
    const got = await changesEverywhere("", ["desk"], [peer("p-home"), peer("p-desk", "desk")], last);
    expect(got).toEqual({ "p-desk": last["p-desk"] });
  });

  it("calls no edits nothing to show", () => {
    expect(noChanges({ added: 0, removed: 0 })).toBe(true);
    expect(noChanges(undefined)).toBe(true);
    expect(noChanges({ added: 0, removed: 3 })).toBe(false);
  });
});
