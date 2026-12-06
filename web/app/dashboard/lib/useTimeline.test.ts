import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { REFETCH_GAP, useTimeline } from "./agentTree";

const reads = () => {
  const fetch = vi.fn(async () => new Response(JSON.stringify({ items: [] })));
  vi.stubGlobal("fetch", fetch);
  return fetch;
};

describe("useTimeline: chat events are throttled on the trailing edge", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  // A streaming turn sends a delta per block, often several a second.
  it("reads about once a second through a burst, and once after its last event", async () => {
    vi.useFakeTimers();
    const fetch = reads();
    const { rerender } = renderHook(({ signal }) => useTimeline("", "p1", undefined, signal), { initialProps: { signal: 0 } });
    await act(async () => vi.advanceTimersByTimeAsync(0));
    expect(fetch).toHaveBeenCalledTimes(1); // the first read is at once

    // 10s of deltas every 100ms: a debounce would never read, one read per
    // delta would be 100.
    for (let i = 1; i < 100; i++) {
      rerender({ signal: i });
      await act(async () => vi.advanceTimersByTimeAsync(100));
    }
    rerender({ signal: 100 });
    const atLast = fetch.mock.calls.length;
    expect(atLast - 1).toBeGreaterThanOrEqual(9);
    expect(atLast - 1).toBeLessThanOrEqual(11);

    // The last event is followed by exactly one read, then nothing more.
    await act(async () => vi.advanceTimersByTimeAsync(REFETCH_GAP));
    expect(fetch.mock.calls.length).toBe(atLast + 1);
    await act(async () => vi.advanceTimersByTimeAsync(10_000));
    expect(fetch.mock.calls.length).toBe(atLast + 1);
  });

  it("a lone event reads once, soon; a new agent reads at once and drops the pending read", async () => {
    vi.useFakeTimers();
    const fetch = reads();
    const { rerender } = renderHook(({ peer, signal }) => useTimeline("", peer, undefined, signal), { initialProps: { peer: "p1", signal: 0 } });
    await act(async () => vi.advanceTimersByTimeAsync(5_000));
    rerender({ peer: "p1", signal: 1 });
    await act(async () => vi.advanceTimersByTimeAsync(400));
    expect(fetch).toHaveBeenCalledTimes(2);

    rerender({ peer: "p1", signal: 2 });
    rerender({ peer: "p2", signal: 2 });
    await act(async () => vi.advanceTimersByTimeAsync(0));
    expect(fetch).toHaveBeenCalledTimes(3);
    expect(String((fetch.mock.calls[2] as unknown[])[0])).toContain("/peers/p2/");
    await act(async () => vi.advanceTimersByTimeAsync(5_000));
    expect(fetch).toHaveBeenCalledTimes(3);
  });
});

describe("useTimeline: older work pages in", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  const item = (n: number) => ({ id: `t${n}`, kind: "turn", source: "history", timestamp: `2026-12-06T10:00:${String(n).padStart(2, "0")}Z`, session_id: "s", turn_id: `t${n}`, role: "assistant", text: `turn ${n}`, tool_calls: [] });
  // The daemon's paging over t0..t9: newest `limit` before the cursor.
  const daemon = () =>
    vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://x");
      const limit = Number(url.searchParams.get("limit"));
      const before = url.searchParams.get("before");
      const all = Array.from({ length: 10 }, (_, n) => item(n)).filter((it) => !before || it.id < before);
      const page = all.slice(Math.max(0, all.length - limit));
      const next = all.length > limit ? page[0].id : null;
      return new Response(JSON.stringify({ items: page, next_before: next }));
    });

  it("prepends the older page, and a re-read keeps what was paged in", async () => {
    vi.useFakeTimers();
    const fetch = daemon();
    vi.stubGlobal("fetch", fetch);
    const { result, rerender } = renderHook(({ signal }) => useTimeline("", "p1", undefined, signal, 4), { initialProps: { signal: 0 } });
    await act(async () => vi.advanceTimersByTimeAsync(0));
    expect(result.current.items.map((it) => it.id)).toEqual(["t6", "t7", "t8", "t9"]);
    expect(result.current.hasOlder).toBe(true);

    await act(async () => result.current.loadOlder());
    expect(String(fetch.mock.calls.at(-1)?.[0])).toContain("before=t6");
    expect(result.current.items.map((it) => it.id)).toEqual(["t2", "t3", "t4", "t5", "t6", "t7", "t8", "t9"]);

    // A chat event re-reads as many as are loaded, so the older page stays.
    rerender({ signal: 1 });
    await act(async () => vi.advanceTimersByTimeAsync(REFETCH_GAP));
    expect(String(fetch.mock.calls.at(-1)?.[0])).toContain("limit=8");
    expect(result.current.items).toHaveLength(8);

    await act(async () => result.current.loadOlder());
    expect(result.current.items.map((it) => it.id)[0]).toBe("t0");
    expect(result.current.hasOlder).toBe(false);
  });

  it("new work arriving does not drop rows already paged in", async () => {
    vi.useFakeTimers();
    let count = 10;
    const fetch = vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://x");
      const limit = Number(url.searchParams.get("limit"));
      const before = url.searchParams.get("before");
      const all = Array.from({ length: count }, (_, n) => item(n)).filter((it) => !before || it.id < before);
      const page = all.slice(Math.max(0, all.length - limit));
      return new Response(JSON.stringify({ items: page, next_before: all.length > limit ? page[0].id : null }));
    });
    vi.stubGlobal("fetch", fetch);
    const { result, rerender } = renderHook(({ signal }) => useTimeline("", "p1", undefined, signal, 4), { initialProps: { signal: 0 } });
    await act(async () => vi.advanceTimersByTimeAsync(0));
    await act(async () => result.current.loadOlder());
    expect(result.current.items.map((it) => it.id)).toEqual(["t2", "t3", "t4", "t5", "t6", "t7", "t8", "t9"]);

    // Two new turns: the window moves forward, and t2 and t3 must stay.
    count = 12;
    rerender({ signal: 1 });
    await act(async () => vi.advanceTimersByTimeAsync(REFETCH_GAP));
    const ids = result.current.items.map((it) => it.id);
    expect(ids[0]).toBe("t2");
    expect(ids.at(-1)).toBe("t11");
    expect(ids).toHaveLength(10);
    expect(new Set(ids).size).toBe(10);
    await act(async () => result.current.loadOlder());
    expect(String(fetch.mock.calls.at(-1)?.[0])).toContain("before=t2");
  });
});
