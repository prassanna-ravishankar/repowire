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
