import { act, renderHook, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useCommandActivity } from "./useCommandActivity";
import { observation } from "./commandActivity.fixtures";
import toolFixtures from "./toolActivity.fixtures.json";
import type { Event } from "../types";
const binding = { turns: [], runtime_session_id: "runtime", repowire_session_id: "durable", binding_status: "active", history_backend: "codex" };
const opts = { apiBase: "", peerId: "p", selectedRuntime: null, metadataRuntime: null, events: [] as Event[] };
const json = (v: unknown) => new Response(JSON.stringify(v));
afterEach(() => { vi.unstubAllGlobals(); });

describe("retained command reads", () => {
  it("uses unrequested empty-turn active binding and machine-scoped reads", async () => {
    const fetch = vi.fn(async (url: string) => json(url.includes("transcript") ? binding : [observation()]));
    vi.stubGlobal("fetch", fetch);
    const { result } = renderHook(() => useCommandActivity({ ...opts, machine: "box" }));
    await waitFor(() => expect(result.current.rows).toHaveLength(1));
    expect(fetch.mock.calls[0][0]).toBe("/peers/p/transcript?limit=1");
    const init = (fetch.mock.calls[0] as unknown[])[1] as RequestInit;
    expect(new Headers(init.headers).get("X-Repowire-Machine")).toBe("box");
  });
  it("does not let a delayed old peer response publish into a new peer", async () => {
    let resolve!: (value: Response) => void;
    vi.stubGlobal("fetch", vi.fn((url: string) => url.includes("/p/") ? new Promise<Response>((r) => { resolve = r; }) : Promise.resolve(json({ ...binding, binding_status: "lost" }))));
    const { result, rerender } = renderHook(({ peerId }) => useCommandActivity({ ...opts, peerId }), { initialProps: { peerId: "p" } });
    rerender({ peerId: "other" });
    await act(async () => { resolve(json(binding)); });
    expect(result.current.rows).toEqual([]);
  });
  it("merges a live terminal result arriving during a retained-window request", async () => {
    let resolve!: (value: Response) => void;
    vi.stubGlobal("fetch", vi.fn((url: string) => url.includes("transcript") ? Promise.resolve(json(binding)) : new Promise<Response>((r) => { resolve = r; })));
    const { result, rerender } = renderHook(({ events }) => useCommandActivity({ ...opts, events }), { initialProps: { events: [] as Event[] } });
    await waitFor(() => expect(resolve).toBeTypeOf("function"));
    rerender({ events: [observation("completed") as unknown as Event] });
    await act(async () => { resolve(json([observation()])); });
    expect(result.current.rows[0]).toMatchObject({ lifecycle: "ended", outcome: "succeeded" });
  });
  it.each([401, 403])("clears protected observations on auth loss %i and coalesces focus events", async (status) => {
    let auth = false;
    const fetch = vi.fn(async (url: string) => auth ? new Response("", { status }) : json(url.includes("transcript") ? binding : [observation()]));
    vi.stubGlobal("fetch", fetch);
    const { result } = renderHook(() => useCommandActivity(opts));
    await waitFor(() => expect(result.current.rows).toHaveLength(1));
    auth = true;
    act(() => { window.dispatchEvent(new window.Event("focus")); document.dispatchEvent(new window.Event("visibilitychange")); });
    await waitFor(() => expect(result.current.rows).toEqual([]));
    expect(result.current.note).toMatch(/authentication required/);
    expect(fetch).toHaveBeenCalledTimes(3);
  });
});

it("preserves same-scope observations on a transient read failure without claiming fresh retention", async () => {
  let failed = false;
  vi.stubGlobal("fetch", vi.fn(async (url: string) => failed ? new Response("", { status: 503 }) : json(url.includes("transcript") ? binding : [observation("completed")])));
  const { result } = renderHook(() => useCommandActivity(opts));
  await waitFor(() => expect(result.current.rows).toHaveLength(1));
  failed = true;
  act(() => window.dispatchEvent(new window.Event("focus")));
  await waitFor(() => expect(result.current.note).toMatch(/server retention not rechecked/));
  expect(result.current.rows[0].outcome).toBe("succeeded");
});

it("reconciles an empty retained window on focus rather than resurrecting old event props", async () => {
  let empty = false;
  const live = observation("completed") as unknown as Event;
  vi.stubGlobal("fetch", vi.fn(async (url: string) => json(url.includes("transcript") ? binding : empty ? [] : [live])));
  const { result, rerender } = renderHook(({ events }) => useCommandActivity({ ...opts, events }), { initialProps: { events: [live] } });
  await waitFor(() => expect(result.current.rows).toHaveLength(1));
  empty = true;
  act(() => window.dispatchEvent(new window.Event("focus")));
  await waitFor(() => expect(result.current.rows).toHaveLength(0));
  rerender({ events: [live, { id: "unrelated", type: "status_change", timestamp: "t" } as Event] });
  expect(result.current.rows).toHaveLength(0);
});

it("clears changed binding before a failed window and accepts new binding recovery", async () => {
  let rebound = false;
  let finish!: (value: Response) => void;
  const next = { ...binding, runtime_session_id: "runtime2", repowire_session_id: "durable2" };
  const event = observation("completed", { runtime_session_id: "runtime2", repowire_session_id: "durable2", session_id: "durable2" });
  event.observation.runtime_session_id = "runtime2";
  vi.stubGlobal("fetch", vi.fn((url: string) => url.includes("transcript") ? Promise.resolve(json(rebound ? next : binding)) : rebound ? new Promise<Response>((r) => { finish = r; }) : Promise.resolve(json([observation()]))));
  const { result, rerender } = renderHook(({ events }) => useCommandActivity({ ...opts, events }), { initialProps: { events: [] as Event[] } });
  await waitFor(() => expect(result.current.rows).toHaveLength(1));
  rebound = true;
  act(() => window.dispatchEvent(new window.Event("focus")));
  await waitFor(() => expect(finish).toBeTypeOf("function"));
  expect(result.current.rows).toEqual([]);
  await act(async () => { finish(new Response("", { status: 503 })); });
  expect(result.current.rows).toEqual([]);
  rerender({ events: [event as unknown as Event] });
  await waitFor(() => expect(result.current.rows[0]).toMatchObject({ lifecycle: "ended", outcome: "succeeded" }));
  act(() => window.dispatchEvent(new window.Event("focus")));
  await act(async () => { await Promise.resolve(); });
  await act(async () => { finish(json([event])); });
  expect(result.current.rows).toHaveLength(1);
  expect(result.current.note).toMatch(/Locally observed snapshot/);
});

it("folds mixed metadata/live facts through the same two reads without another subscription", async () => {
  const make = (name: string) => { const e = structuredClone(toolFixtures.examples.find((x) => x.case === name)!.synthetic_event); Object.assign(e, { peer_id: "p", runtime_session_id: "runtime", session_id: "durable", repowire_session_id: "durable" }); if (e.observation) e.observation.runtime_session_id = "runtime"; return e; };
  const mcp = make("mcp-completed-result-not-success"); const dynamic = make("dynamic-explicit-success");
  const fetch = vi.fn(async (url: string) => json(url.includes("transcript") ? binding : [observation(), mcp]));
  vi.stubGlobal("fetch", fetch);
  const { result, rerender } = renderHook(({ events }) => useCommandActivity({ ...opts, events }), { initialProps: { events: [] as Event[] } });
  await waitFor(() => expect(result.current.rows).toHaveLength(2));
  rerender({ events: [dynamic as unknown as Event] });
  await waitFor(() => expect(result.current.rows).toHaveLength(3));
  expect(fetch).toHaveBeenCalledTimes(2);
  expect(result.current.rows.map((r) => r.kind).sort()).toEqual(["command", "dynamic", "mcp"]);
});
