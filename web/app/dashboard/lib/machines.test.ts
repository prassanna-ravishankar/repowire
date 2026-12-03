import type { Peer } from "../types";
import { renderHook, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { sendConversation } from "./conversation";
import { capabilitiesOf, fetchOn, isAgent, homeOfflineText, keepUnread, mergePeers, noAddressText, onMachine, peersEverywhere, peersOn, sendAddress, setHome, targetOf, useMachines } from "./machines";

afterEach(() => vi.unstubAllGlobals());

const BODY = {
  machines: [
    { id: "laptop", kind: "daemon", backends: ["claude-code"], capabilities: { spawn: true, inbox: true }, version: "0.22.0", schema: 24, home: true, self: true },
    { id: "desk", kind: "daemon", backends: [], capabilities: {} },
  ],
  home_id: "laptop",
  self: "laptop",
};

describe("useMachines", () => {
  it("reads GET /machines", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify(BODY), { status: 200 })));
    const { result } = renderHook(() => useMachines("", 0));
    await waitFor(() => expect(result.current.available).toBe(true));
    expect(result.current.machines.map((m) => m.id)).toEqual(["laptop", "desk"]);
    expect(result.current.homeId).toBe("laptop");
    expect(result.current.selfId).toBe("laptop");
  });

  it("a daemon without /machines (404) is no machines UI, not an error", async () => {
    const fetchMock = vi.fn(async () => new Response(JSON.stringify({ detail: "Not Found" }), { status: 404 }));
    vi.stubGlobal("fetch", fetchMock);
    const { result } = renderHook(() => useMachines("", 0));
    await waitFor(() => expect(fetchMock).toHaveBeenCalled());
    await waitFor(() => expect(result.current.error).toBeNull());
    expect(result.current.available).toBe(false);
  });
});

describe("setHome", () => {
  it("PUTs the id, and returns the daemon's error text", async () => {
    const calls: { url: string; init?: RequestInit }[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      calls.push({ url, init });
      return calls.length === 1 ? new Response("{}", { status: 200 }) : new Response(JSON.stringify({ error: "no_inbox" }), { status: 409 });
    }));
    expect(await setHome("", "desk")).toBeNull();
    expect(calls[0].url).toBe("/machines/home");
    expect(calls[0].init?.method).toBe("PUT");
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ id: "desk" });
    expect(await setHome("", "desk")).toBe("no_inbox");
  });
});

it("capabilitiesOf lists the set flags in a fixed order", () => {
  expect(capabilitiesOf({ id: "x", kind: "daemon", backends: [], capabilities: { remote: true, spawn: true, push: false } })).toEqual(["spawn", "remote"]);
});

describe("aiming reads at a machine", () => {
  it("onMachine adds ?machine= (or &machine=), and nothing without a machine", () => {
    expect(onMachine("/peers", "desk")).toBe("/peers?machine=desk");
    expect(onMachine("/peers/p/pane/stream?x=1", "my box")).toBe("/peers/p/pane/stream?x=1&machine=my%20box");
    expect(onMachine("/peers", undefined)).toBe("/peers");
  });

  it("targetOf aims at the machine a row was read from, never at the row's hostname", () => {
    expect(targetOf({ readOn: "desk" })).toBe("desk");
    // Home's rows: every one names its host (a container its own), none is elsewhere.
    expect(targetOf({ machine: "Prass-MBP.local" } as { readOn?: string })).toBeUndefined();
  });
});

describe("peersEverywhere", () => {
  it("reads every machine's agents from home in one request and marks the rows that are not home's own", async () => {
    const urls: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      urls.push(url);
      return new Response(JSON.stringify({ self: "laptop", partial: ["box"], peers: [
        { peer_id: "a", name: "a", machine: "laptop", label: "A" },
        { peer_id: "b", name: "b@desk", machine: "desk", label: "B on desk" },
      ] }), { status: 200 });
    }));
    const read = await peersEverywhere("");
    expect(urls).toEqual(["/peers?machines=all"]);
    expect(read?.partial).toEqual(["box"]);
    // The daemon's label is used as given; a row from another machine is aimed there.
    expect(read?.peers.map((p) => [p.peer_id, p.readOn, p.label])).toEqual([["a", undefined, "A"], ["b", "desk", "B on desk"]]);
  });

  it("a daemon without the relay (no self) lists only its own rows; a failed read is null", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ peers: [{ peer_id: "a", name: "a", machine: "host-a" }] }), { status: 200 })));
    expect((await peersEverywhere(""))?.peers.map((p) => p.readOn)).toEqual([undefined]);
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ error: "home_offline" }), { status: 503 })));
    expect(await peersEverywhere("")).toBeNull();
  });

  it("a machine home could not read keeps its rows as last read; one that went offline takes them with it", () => {
    const row = (peer_id: string, readOn?: string) => ({ peer_id, name: peer_id, display_name: peer_id, status: "online", path: "/w", circle: "c", readOn }) as Peer;
    const last = [row("a"), row("b", "desk"), row("c", "box")];
    expect(keepUnread({ peers: [row("a2")], partial: ["box"] }, last).map((p) => p.peer_id)).toEqual(["a2", "c"]);
    expect(keepUnread({ peers: [row("a2")], partial: [] }, last).map((p) => p.peer_id)).toEqual(["a2"]);
  });
});

describe("peersOn", () => {
  it("reads a machine's /peers and marks each row with the machine it was read from", async () => {
    const urls: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      urls.push(`${url} ${new Headers(init?.headers).get("X-Repowire-Machine")}`);
      return new Response(JSON.stringify({ peers: [
        { peer_id: "a", name: "a", display_name: "a", machine: "desk", label: "A", remote_name: "a@desk", remote_label: "A on desk" },
        { peer_id: "b", name: "b", display_name: "b", machine: "laptop", remote_name: "b@desk" },
        { peer_id: "c", name: "c", display_name: "api-codex", label: "api-codex", remote_name: "api-codex@desk", remote_label: "api-codex@desk" },
        // An older daemon gives neither: its handle is built (name@machine), and it has no label.
        { peer_id: "d", name: "d", display_name: "d", label: "D" },
      ] }), { status: 200 });
    }));
    const rows = await peersOn("", "desk");
    expect(urls).toEqual(["/peers desk"]);
    // A row's machine is its host's name, kept as given; readOn is the machine id.
    expect(rows?.map((p) => [p.peer_id, p.machine, p.readOn])).toEqual([["a", "desk", "desk"], ["b", "laptop", "desk"], ["c", undefined, "desk"], ["d", undefined, "desk"]]);
    // Named and labelled as desk's daemon names its agents for a viewer
    // elsewhere (remote_name, remote_label), as given: the shape home gives them.
    expect(rows?.map((p) => [p.display_name, p.label])).toEqual([["a@desk", "A on desk"], ["b@desk", undefined], ["api-codex@desk", "api-codex@desk"], ["d@desk", undefined]]);
  });

  it("an offline machine (404 machine_offline), or a direct daemon that refuses another (421), gives no rows", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ error: "machine_offline" }), { status: 404 })));
    expect(await peersOn("", "desk")).toEqual([]);
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ error: "machine_mismatch" }), { status: 421 })));
    expect(await peersOn("", "desk")).toEqual([]);
  });

  it("a read that fails any other way gives null, not an empty machine", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ error: "unauthorized" }), { status: 401 })));
    expect(await peersOn("", "desk")).toBeNull();
    vi.stubGlobal("fetch", vi.fn(async () => new Response("bad gateway", { status: 502 })));
    expect(await peersOn("", "desk")).toBeNull();
    vi.stubGlobal("fetch", vi.fn(async () => { throw new TypeError("network"); }));
    expect(await peersOn("", "desk")).toBeNull();
  });
});

describe("home offline", () => {
  it("503 home_offline names home and the machines still online, which are then read by name", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ error: "home_offline", home_id: "laptop", home_seen_at: "2026-12-02T10:00:00Z", machines: ["desk", "box"] }), { status: 503 })));
    const { result } = renderHook(() => useMachines("", 0));
    await waitFor(() => expect(result.current.homeOffline).not.toBeNull());
    expect(result.current.homeOffline).toEqual({ homeId: "laptop", seenAt: "2026-12-02T10:00:00Z", online: ["desk", "box"] });
    expect(result.current.others).toEqual(["desk", "box"]);
    expect(result.current.homeId).toBe("laptop");
    // Home stands for the answering machine: its rows stay local, the others' agents are aimed.
    expect(result.current.selfId).toBe("laptop");
    expect(result.current.available).toBe(false);
  });

  it("others are the online machines but the one answering", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify(BODY), { status: 200 })));
    const { result } = renderHook(() => useMachines("", 0));
    await waitFor(() => expect(result.current.available).toBe(true));
    expect(result.current.others).toEqual(["desk"]);
    expect(result.current.homeOffline).toBeNull();
  });
});

describe("mergePeers", () => {
  it("home's rows first, then each machine's, each agent once", () => {
    const row = (peer_id: string, machine: string) => ({ peer_id, name: peer_id, display_name: peer_id, status: "online", machine, path: "/w", circle: "c" }) as Peer;
    const merged = mergePeers([row("a", "home")], [[row("b", "desk"), row("a", "desk")], [row("c", "box")]]);
    expect(merged.map((p) => [p.peer_id, p.machine])).toEqual([["a", "home"], ["b", "desk"], ["c", "box"]]);
    // A machine that went away contributes nothing, whatever it showed before.
    expect(mergePeers([row("a", "home")], []).map((p) => p.peer_id)).toEqual(["a"]);
  });
});

describe("fetchOn", () => {
  it("aims a request with the X-Repowire-Machine header, keeping the caller's headers; nothing without a machine", async () => {
    const seen: [string, string | null, string | null][] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      const h = new Headers(init?.headers);
      seen.push([url, h.get("X-Repowire-Machine"), h.get("Content-Type")]);
      return new Response("{}", { status: 200 });
    }));
    await fetchOn("/spawn", "desk", { method: "POST", headers: { "Content-Type": "application/json" } });
    await fetchOn("/peers", undefined);
    expect(seen).toEqual([["/spawn", "desk", "application/json"], ["/peers", null, null]]);
  });
});

describe("home offline, said once", () => {
  it("a send refused because home is offline reads as the banner does, from home_id and home_seen_at", async () => {
    const seen = new Date(Date.now() - 5 * 60_000).toISOString();
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({
      error: "home_offline",
      detail: "Home machine laptop is offline (last seen 2026-12-02T10:00:00Z). Move home with repowire machines home ID.",
      home_id: "laptop",
      home_seen_at: seen,
    }), { status: 503 })));
    const result = await sendConversation("", { text: "hi", to: "repow-b@desk" });
    expect(result.ok).toBe(false);
    expect(result.error).toBe(homeOfflineText("laptop", seen));
    expect(result.error).toMatch(/^Your home machine, laptop, is offline \(last seen .+\)\. Your inbox and messages wait there until it is back\.$/);
  });
});

describe("a send another machine can't take, in the daemon's words", () => {
  it("shows the daemon's sentence (a miss names the machine), not a generic fallback", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ detail: "Unknown peer: nosuch on desk" }), { status: 404 })));
    expect(await sendConversation("", { text: "hi", to: "nosuch@desk" })).toEqual({ ok: false, error: "Unknown peer: nosuch on desk" });
    const words = "Peer bravo@desk has no live connection.";
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ detail: words }), { status: 503 })));
    expect((await sendConversation("", { text: "hi", to: "repow-b@desk" })).error).toBe(words);
  });

  it("a send held for an offline agent there is a send like any other", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ ok: true, id: "inb-9", correlation_id: "ask-9" }), { status: 200 })));
    expect(await sendConversation("", { text: "hi", to: "repow-b@desk" })).toMatchObject({ ok: true, correlation_id: "ask-9" });
  });
});

describe("an agent on another machine in home's records", () => {
  const ref = { machine: "desk", peer_id: "peer-1" };
  it("is matched by its parts, never by the opaque id", () => {
    expect(isAgent("opaque-7f3", ref, "peer-1", "desk")).toBe(true);
    expect(isAgent("opaque-7f3", { machine: "box", peer_id: "peer-1" }, "peer-1", "desk")).toBe(false);
    // No parts: not another machine's agent, whatever the id looks like.
    expect(isAgent("remote:desk:peer-1", undefined, "peer-1", "desk")).toBe(false);
    // A local agent is its peer_id.
    expect(isAgent("peer-1", undefined, "peer-1")).toBe(true);
    expect(isAgent("opaque-7f3", ref, "peer-1")).toBe(false);
  });

  it("is sent to at the address its daemon gives, never one the web builds", () => {
    // A /peers row's address wins; else the record's remote.address.
    expect(sendAddress("peer-1", { address: "peer-1@desk", remote: { ...ref, address: "other@desk" } })).toBe("peer-1@desk");
    expect(sendAddress("opaque-7f3", { remote: { ...ref, address: "peer-1@desk" } })).toBe("peer-1@desk");
    // Elsewhere with no address: none (no peer_id@machine built from the parts).
    expect(sendAddress("opaque-7f3", { remote: ref })).toBeNull();
    expect(sendAddress("peer-1", { elsewhere: true })).toBeNull();
    // A local agent: its address when given (relay on), else its id.
    expect(sendAddress("peer-1", { address: "peer-1@laptop" })).toBe("peer-1@laptop");
    expect(sendAddress("peer-1")).toBe("peer-1");
    expect(noAddressText("@bravo@desk")).toBe("Can't send to @bravo@desk: its machine didn't say where. Update Repowire there.");
  });
});

