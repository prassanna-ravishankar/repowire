import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { RETRY_MS, useConversations } from "./conversation";

const rows = (asks: number) => new Response(JSON.stringify({ conversations: [{ peer: "*", display_name: "Every agent", open_asks_count: asks, unread_count: 0 }] }));

describe("useConversations: a read that failed is read again", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  // The event stream can outlive an outage: the reads its events ask for
  // fail, and no reconnect comes to read again. The counts must not stick.
  it("when the browser is back online, and after a backoff, until it lands", async () => {
    vi.useFakeTimers();
    let up = true;
    let asks = 4;
    const fetch = vi.fn(async () => (up ? rows(asks) : Promise.reject(new TypeError("Failed to fetch"))));
    vi.stubGlobal("fetch", fetch);
    const { result, rerender } = renderHook(({ signal }) => useConversations("", signal), { initialProps: { signal: 0 } });
    await act(async () => vi.advanceTimersByTimeAsync(0));
    expect(result.current.rows[0].open_asks_count).toBe(4);

    // Offline: an event asks for a read, which fails; the last rows stay.
    up = false;
    asks = 3;
    rerender({ signal: 1 });
    await act(async () => vi.advanceTimersByTimeAsync(0));
    expect(result.current.error).not.toBeNull();
    expect(result.current.rows[0].open_asks_count).toBe(4);

    // Back online: read again at once.
    up = true;
    await act(async () => {
      window.dispatchEvent(new Event("online"));
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(result.current.rows[0].open_asks_count).toBe(3);
    expect(result.current.error).toBeNull();

    // Failing again with no online event: the backoff reads again.
    up = false;
    rerender({ signal: 2 });
    await act(async () => vi.advanceTimersByTimeAsync(0));
    up = true;
    asks = 2;
    await act(async () => vi.advanceTimersByTimeAsync(RETRY_MS[0]));
    expect(result.current.rows[0].open_asks_count).toBe(2);

    // Settled: nothing more is read.
    const reads = fetch.mock.calls.length;
    await act(async () => vi.advanceTimersByTimeAsync(60_000));
    expect(fetch.mock.calls.length).toBe(reads);
  });
});
