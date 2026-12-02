import { renderHook, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { capabilitiesOf, setHome, useMachines } from "./machines";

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
