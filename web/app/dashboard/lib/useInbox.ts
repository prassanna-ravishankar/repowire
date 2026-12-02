"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import type { InboxItem, InboxReply } from "../types";
import { isOpenAsk } from "./peerAsks";

/** The dashboard's name as an inbox surface. */
export const DASHBOARD_SURFACE = "dashboard";

export interface InboxState {
  items: InboxItem[];
  unread: number;
  /** Every open ask to the human (GET /inbox?needs_reply=1), unpaged. */
  needsYou: InboxItem[];
  loading: boolean;
  /** null when the inbox loaded; "unavailable" when the daemon has no human inbox. */
  error: string | null;
  markRead: (id: string) => void;
  reply: (id: string, body: InboxReply) => Promise<{ action?: string; error?: string }>;
  /** True while the daemon has older items than those loaded. */
  hasOlder: boolean;
  loadingOlder: boolean;
  loadOlder: () => Promise<void>;
}

/** Items per page, and the most a reload reads back (the daemon's page cap). */
const INBOX_PAGE = 100;
const INBOX_RELOAD_MAX = 500;

/**
 * The human's inbox, newest first. It is read once and again whenever
 * `signal` changes; the page bumps it on every inbox event from the event
 * stream, so the list follows every surface without polling.
 */
export function useInbox(apiBase: string, signal: number): InboxState {
  // The loaded list and the cursor for the items older than it (null at the
  // end, or from a daemon that does not page: it sends no next_cursor).
  // gen is the load that produced the list: its cursor continues that list only.
  const [list, setList] = useState<{ items: InboxItem[]; cursor: string | null; gen: number }>({ items: [], cursor: null, gen: 0 });
  const [loading, setLoading] = useState(true);
  const [loadingOlder, setLoadingOlder] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // What needs the human: read whole from the daemon, never from the loaded
  // page, so an old open ask can't fall off it.
  const [needsYou, setNeedsYou] = useState<InboxItem[]>([]);
  // Every load starts a generation; a response writes only while its
  // generation is current, so a reload overtakes a slower Load older.
  const genRef = useRef(0);
  // How many items are loaded. A reload reads that many again in one page,
  // so every loaded item is fresh and the list has no gaps.
  const depthRef = useRef(INBOX_PAGE);
  const items = list.items;

  const load = useCallback(async () => {
    const gen = ++genRef.current;
    try {
      const limit = Math.min(Math.max(depthRef.current, INBOX_PAGE), INBOX_RELOAD_MAX);
      const [res, open] = await Promise.all([fetch(`${apiBase}/inbox?limit=${limit}`), fetch(`${apiBase}/inbox?needs_reply=1`)]);
      if (gen !== genRef.current) return;
      if (res.status === 503) {
        setError("unavailable");
        return;
      }
      if (!res.ok) {
        setError(`Error ${res.status}`);
        return;
      }
      // What needs the human is never guessed: a failed read is a failed load.
      if (!open.ok) {
        setError(`Error ${open.status} reading what needs you`);
        return;
      }
      const data = (await res.json()) as { items?: InboxItem[]; next_cursor?: string | null };
      const openData = (await open.json()) as { items?: InboxItem[] };
      if (gen !== genRef.current) return;
      // An older daemon ignores needs_reply and sends the plain list.
      setNeedsYou((openData.items ?? []).filter(isOpenAsk));
      const fresh = data.items ?? [];
      depthRef.current = fresh.length;
      setList({ items: fresh, cursor: data.next_cursor ?? null, gen });
      setError(null);
    } catch (err) {
      if (gen === genRef.current) setError(err instanceof Error ? err.message : "Failed to load inbox");
    } finally {
      if (gen === genRef.current) setLoading(false);
    }
  }, [apiBase]);

  const loadOlder = useCallback(async () => {
    const cursor = list.cursor;
    // The generation of the list this cursor belongs to; a reload started
    // since (even one still in flight) makes the cursor stale.
    const gen = list.gen;
    if (!cursor || gen !== genRef.current) return;
    setLoadingOlder(true);
    try {
      const res = await fetch(`${apiBase}/inbox?limit=${INBOX_PAGE}&cursor=${encodeURIComponent(cursor)}`);
      if (!res.ok) throw new Error(`Error ${res.status}`);
      const data = (await res.json()) as { items?: InboxItem[]; next_cursor?: string | null };
      if (gen !== genRef.current) return;
      setList((prev) => {
        if (prev.gen !== gen) return prev;
        const ids = new Set(prev.items.map((item) => item.id));
        const merged = [...prev.items, ...(data.items ?? []).filter((item) => !ids.has(item.id))];
        depthRef.current = merged.length;
        return { items: merged, cursor: data.next_cursor ?? null, gen };
      });
    } catch (err) {
      if (gen === genRef.current) setError(err instanceof Error ? err.message : "Failed to load older items");
    } finally {
      setLoadingOlder(false);
    }
  }, [apiBase, list.cursor, list.gen]);

  useEffect(() => {
    void load();
  }, [load, signal]);

  const markRead = useCallback(
    (id: string) => {
      const read = (item: InboxItem) => (item.id === id ? { ...item, read: true } : item);
      setList((current) => ({ ...current, items: current.items.map(read) }));
      setNeedsYou((current) => current.map(read));
      void fetch(`${apiBase}/inbox/${encodeURIComponent(id)}/read`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ surface: DASHBOARD_SURFACE }),
      }).catch((err) => console.error("Failed to mark inbox item read:", err));
    },
    [apiBase],
  );

  const reply = useCallback(
    async (id: string, body: InboxReply) => {
      try {
        const res = await fetch(`${apiBase}/inbox/${encodeURIComponent(id)}/reply`, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ surface: DASHBOARD_SURFACE, ...body }),
        });
        const data = await res.json().catch(() => null);
        if (!res.ok) {
          return { error: typeof data?.detail === "string" ? data.detail : `Error ${res.status}` };
        }
        await load();
        return { action: typeof data?.action === "string" ? data.action : undefined };
      } catch (err) {
        return { error: err instanceof Error ? err.message : "Reply failed" };
      }
    },
    [apiBase, load],
  );

  const unread = items.filter((item) => !item.read).length;
  return { items, unread, needsYou, loading, error, markRead, reply, hasOlder: list.cursor !== null, loadingOlder, loadOlder };
}
