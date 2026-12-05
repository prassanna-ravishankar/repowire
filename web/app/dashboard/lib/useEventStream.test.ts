import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useEventStream, useMachineChat } from "./useEventStream";

class FakeEventSource {
  static instances: FakeEventSource[] = [];
  url: string;
  onopen: (() => void) | null = null;
  onmessage: ((e: { data: string }) => void) | null = null;
  onerror: (() => void) | null = null;
  constructor(url: string) {
    this.url = url;
    FakeEventSource.instances.push(this);
  }
  close() {}
}

describe("useEventStream", () => {
  afterEach(() => {
    FakeEventSource.instances = [];
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("opens the stream as the dashboard surface and reports reconnects", async () => {
    vi.useFakeTimers();
    vi.stubGlobal("EventSource", FakeEventSource);
    vi.stubGlobal("fetch", vi.fn(async () => new Response("[]")));
    const onReconnected = vi.fn();
    renderHook(() => useEventStream({ apiBase: "", onEvent: () => {}, onReconnected, getLastSeenId: () => null }));

    expect(FakeEventSource.instances[0].url).toBe("/events/stream?surface=dashboard");
    act(() => FakeEventSource.instances[0].onopen?.());
    expect(onReconnected).not.toHaveBeenCalled();

    // Drop and reconnect: even with nothing to replay, the caller hears it.
    act(() => FakeEventSource.instances[0].onerror?.());
    await act(async () => {
      vi.advanceTimersByTime(2000);
    });
    act(() => FakeEventSource.instances[1].onopen?.());
    await act(async () => {
      await Promise.resolve();
    });
    expect(onReconnected).toHaveBeenCalledTimes(1);
  });
});

it("does not deliver a disposed source's message into the replacement scope", () => {
  vi.stubGlobal("EventSource", FakeEventSource);
  const a = vi.fn(), b = vi.fn();
  const { rerender, unmount } = renderHook(({ scope, onEvent }) => useEventStream({ apiBase: "", machine: "box", scopeKey: scope, onEvent, getLastSeenId: () => null }), { initialProps: { scope: "A", onEvent: a } });
  const old = FakeEventSource.instances.at(-1)!;
  rerender({ scope: "B", onEvent: b });
  act(() => old.onmessage?.({ data: JSON.stringify({ id: "old", type: "runtime_activity", timestamp: "t" }) }));
  expect(a).not.toHaveBeenCalled(); expect(b).not.toHaveBeenCalled();
  unmount(); vi.unstubAllGlobals(); FakeEventSource.instances = [];
});


it("resets remote event identities across machine scopes and forwards command observations", () => {
  vi.stubGlobal("EventSource", FakeEventSource);
  const { result, rerender, unmount } = renderHook(({ machine }) => useMachineChat("/owner", machine, "p"), { initialProps: { machine: "A" } });
  const first = FakeEventSource.instances.at(-1)!;
  const event = { id: "same-id", type: "runtime_activity", timestamp: "t", peer_id: "p" };
  act(() => first.onmessage?.({ data: JSON.stringify(event) }));
  expect(result.current).toHaveLength(1);
  rerender({ machine: "B" });
  expect(result.current).toHaveLength(0);
  const second = FakeEventSource.instances.at(-1)!;
  act(() => first.onmessage?.({ data: JSON.stringify({ ...event, id: "late-old" }) }));
  expect(result.current).toHaveLength(0);
  act(() => second.onmessage?.({ data: JSON.stringify(event) }));
  expect(result.current.map((e) => e.id)).toEqual(["same-id"]);
  unmount(); vi.unstubAllGlobals(); FakeEventSource.instances = [];
});

it("does not publish an old gap read after the consumer scope changes", async () => {
  vi.useFakeTimers(); vi.stubGlobal("EventSource", FakeEventSource);
  let resolve!: (r: Response) => void;
  vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>((r) => { resolve = r; })));
  const a = vi.fn(), b = vi.fn();
  const { rerender, unmount } = renderHook(({ scope, onEvent }) => useEventStream({ apiBase: "", machine: "box", scopeKey: scope, onEvent, getLastSeenId: () => "cursor" }), { initialProps: { scope: "A", onEvent: a } });
  act(() => FakeEventSource.instances.at(-1)!.onopen?.());
  act(() => FakeEventSource.instances.at(-1)!.onerror?.());
  await act(async () => { vi.advanceTimersByTime(2000); });
  act(() => FakeEventSource.instances.at(-1)!.onopen?.());
  rerender({ scope: "B", onEvent: b });
  await act(async () => { resolve(new Response(JSON.stringify([{ id: "late", type: "runtime_activity", timestamp: "t" }]))); });
  expect(a).not.toHaveBeenCalled(); expect(b).not.toHaveBeenCalled();
  unmount(); vi.useRealTimers(); vi.unstubAllGlobals(); FakeEventSource.instances = [];
});
