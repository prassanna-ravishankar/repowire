"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import type { InboxItem, InboxReply } from "../types";

/** The dashboard's name as an inbox surface. */
export const DASHBOARD_SURFACE = "dashboard";

export interface InboxState {
  items: InboxItem[];
  unread: number;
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

/** Items per page. */
const INBOX_PAGE = 100;

/** a sorts before b in the inbox's order: created_at, then id, newest first. */
function newer(a: InboxItem, b: InboxItem): boolean {
  return a.created_at > b.created_at || (a.created_at === b.created_at && a.id > b.id);
}

/**
 * The human's inbox, newest first. It is read once and again whenever
 * `signal` changes; the page bumps it on every inbox event from the event
 * stream, so the list follows every surface without polling.
 */
export function useInbox(apiBase: string, signal: number): InboxState {
  // The loaded list and the cursor for the items older than it (null at the
  // end, or from a daemon that does not page: it sends no next_cursor).
  const [list, setList] = useState<{ items: InboxItem[]; cursor: string | null }>({ items: [], cursor: null });
  const [loading, setLoading] = useState(true);
  const [loadingOlder, setLoadingOlder] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // Every load starts a generation; a response writes only while its
  // generation is current, so a reload overtakes a slower Load older.
  const genRef = useRef(0);
  const items = list.items;

  const load = useCallback(async () => {
    const gen = ++genRef.current;
    try {
      const res = await fetch(`${apiBase}/inbox?limit=${INBOX_PAGE}`);
      if (gen !== genRef.current) return;
      if (res.status === 503) {
        setError("unavailable");
        return;
      }
      if (!res.ok) {
        setError(`Error ${res.status}`);
        return;
      }
      const data = (await res.json()) as { items?: InboxItem[]; next_cursor?: string | null };
      if (gen !== genRef.current) return;
      const first = data.items ?? [];
      // The inbox reloads on every inbox event. Keep the older items already
      // loaded (and the cursor past them); the newest page is fresh.
      setList((prev) => {
        const oldest = first[first.length - 1];
        const ids = new Set(first.map((item) => item.id));
        const older = oldest ? prev.items.filter((item) => !ids.has(item.id) && newer(oldest, item)) : [];
        return older.length > 0 ? { items: [...first, ...older], cursor: prev.cursor } : { items: first, cursor: data.next_cursor ?? null };
      });
      setError(null);
    } catch (err) {
      if (gen === genRef.current) setError(err instanceof Error ? err.message : "Failed to load inbox");
    } finally {
      if (gen === genRef.current) setLoading(false);
    }
  }, [apiBase]);

  const loadOlder = useCallback(async () => {
    const cursor = list.cursor;
    if (!cursor) return;
    const gen = genRef.current;
    setLoadingOlder(true);
    try {
      const res = await fetch(`${apiBase}/inbox?limit=${INBOX_PAGE}&cursor=${encodeURIComponent(cursor)}`);
      if (!res.ok) throw new Error(`Error ${res.status}`);
      const data = (await res.json()) as { items?: InboxItem[]; next_cursor?: string | null };
      if (gen !== genRef.current) return;
      setList((prev) => {
        const ids = new Set(prev.items.map((item) => item.id));
        return { items: [...prev.items, ...(data.items ?? []).filter((item) => !ids.has(item.id))], cursor: data.next_cursor ?? null };
      });
    } catch (err) {
      if (gen === genRef.current) setError(err instanceof Error ? err.message : "Failed to load older items");
    } finally {
      setLoadingOlder(false);
    }
  }, [apiBase, list.cursor]);

  useEffect(() => {
    void load();
  }, [load, signal]);

  const markRead = useCallback(
    (id: string) => {
      setList((current) => ({ ...current, items: current.items.map((item) => (item.id === id ? { ...item, read: true } : item)) }));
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
  return { items, unread, loading, error, markRead, reply, hasOlder: list.cursor !== null, loadingOlder, loadOlder };
}
