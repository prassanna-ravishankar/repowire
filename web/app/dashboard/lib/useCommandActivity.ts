"use client";
import { useEffect, useLayoutEffect, useRef, useState } from "react";
import type { Event } from "../types";
import { fetchOn } from "./machines";
import { activityRows, emptyActivity, mergeActivity, type ActivityScope, type ActivityWindow } from "./commandActivity";

interface View { key: string; scope: ActivityScope | null; window: ActivityWindow; note: string; authLost: boolean }
interface Options { apiBase: string; machine?: string; peerId: string; selectedRuntime: string | null; metadataRuntime: string | null; events: Event[] }
const initial = (key: string): View => ({ key, scope: null, window: emptyActivity(key), note: "", authLost: false });

/** A bounded local observation window, not an archive or proof of current execution. */
export function useCommandActivity({ apiBase, machine, peerId, selectedRuntime, metadataRuntime, events }: Options) {
  const key = JSON.stringify([apiBase, machine ?? "home", peerId, selectedRuntime, metadataRuntime]);
  const identity = useRef(key);
  const latestEvents = useRef(events);
  const seenLive = useRef({ key, ids: new Set<string>() });
  useLayoutEffect(() => {
    identity.current = key;
    latestEvents.current = events;
    if (seenLive.current.key !== key) seenLive.current = { key, ids: new Set() };
  }, [key, events]);
  const [view, setView] = useState<View>(() => initial(key));

  useEffect(() => {
    let disposed = false, reading = false;
    let confirmedScope: ActivityScope | null = null;
    const controller = new AbortController();
    const owns = () => !disposed && identity.current === key;
    const loseAuth = () => {
      if (!owns()) return;
      confirmedScope = null;
      seenLive.current = { key, ids: new Set() };
      setView({ ...initial(key), authLost: true, note: "Command activity unavailable: authentication required." });
    };
    const read = async () => {
      if (!owns() || reading) return;
      reading = true;
      const before = new Set(latestEvents.current.map((e) => e.id));
      try {
        // No requested session: only the server's current active binding can scope activity.
        const binding = await fetchOn(`${apiBase}/peers/${encodeURIComponent(peerId)}/transcript?limit=1`, machine, { credentials: "include", signal: controller.signal });
        if (!owns()) return;
        if (binding.status === 401 || binding.status === 403) { loseAuth(); return; }
        if (!binding.ok) throw new Error("binding read");
        const b: unknown = await binding.json();
        if (!owns()) return;
        const info = b as Record<string, unknown> | null;
        const runtime = info?.runtime_session_id, durable = info?.repowire_session_id;
        if (info?.binding_status !== "active" || info?.history_backend !== "codex" || typeof runtime !== "string" || !runtime || typeof durable !== "string" || !durable ||
          (metadataRuntime && runtime !== metadataRuntime) || (selectedRuntime && runtime !== selectedRuntime)) {
          confirmedScope = null;
          seenLive.current = { key, ids: new Set() };
          setView(initial(key)); return;
        }
        const scope: ActivityScope = { key, peerId, runtimeSessionId: runtime, durableSessionId: durable };
        if (!confirmedScope || confirmedScope.runtimeSessionId !== runtime || confirmedScope.durableSessionId !== durable) {
          // Empty-turn peers can rebind without changing the route props.
          // Clear old activity before the new window request can fail.
          confirmedScope = scope;
          seenLive.current = { key, ids: new Set() };
          setView({ ...initial(key), scope });
        }
        const response = await fetchOn(`${apiBase}/events`, machine, { credentials: "include", signal: controller.signal });
        if (!owns()) return;
        if (response.status === 401 || response.status === 403) { loseAuth(); return; }
        if (!response.ok) throw new Error("window read");
        const snapshot: unknown = await response.json();
        if (!owns()) return;
        if (!Array.isArray(snapshot)) throw new Error("window shape");
        const liveAfterRequest = latestEvents.current.filter((e) => !before.has(e.id));
        seenLive.current = { key, ids: new Set(latestEvents.current.slice(-500).map((e) => e.id)) };
        const window = mergeActivity(emptyActivity(key), [...snapshot.slice(-500), ...liveAfterRequest], scope);
        setView({ key, scope, window, note: "Locally observed snapshot · partial coverage · last observed, not current execution.", authLost: false });
      } catch {
        if (owns()) setView((prior) => prior.key === key && !prior.authLost ? { ...prior, note: "Retained activity unavailable. Locally observed snapshot is partial; server retention not rechecked." } : prior);
      } finally { reading = false; }
    };
    const focus = () => { if (document.visibilityState === "visible") void read(); };
    void read();
    window.addEventListener("focus", focus); document.addEventListener("visibilitychange", focus);
    return () => { disposed = true; controller.abort(); window.removeEventListener("focus", focus); document.removeEventListener("visibilitychange", focus); };
  }, [key, apiBase, machine, peerId, selectedRuntime, metadataRuntime]);

  useEffect(() => {
    if (view.key !== key || !view.scope || view.authLost) return;
    const fresh = events.filter((e) => !seenLive.current.ids.has(e.id));
    for (const event of events) seenLive.current.ids.add(event.id);
    while (seenLive.current.ids.size > 500) seenLive.current.ids.delete(seenLive.current.ids.values().next().value!);
    if (fresh.length) setView((prior) => prior.key === key && prior.scope && !prior.authLost ? { ...prior, window: mergeActivity(prior.window, fresh, prior.scope) } : prior);
  }, [events, key, view.key, view.scope, view.authLost]);

  const current = view.key === key ? view : initial(key);
  return { rows: activityRows(current.window), note: current.note, clipped: current.window.clipped, scopeKey: key };
}
