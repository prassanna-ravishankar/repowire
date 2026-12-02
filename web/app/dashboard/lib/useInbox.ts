"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import type { InboxItem, InboxReply } from "../types";
import { isOpenAsk } from "./peerAsks";
import { answerAsk, type AskAnswer } from "./askAnswers";
import { DASHBOARD_SURFACE } from "./utils";
import { HOME_OFFLINE } from "./conversation";

/** One paged list of the inbox, newest first, as the daemon reads it. */
export interface InboxList {
  items: InboxItem[];
  loading: boolean;
  /** True while the daemon has older items than those loaded. */
  hasOlder: boolean;
  loadingOlder: boolean;
  loadOlder: () => Promise<void>;
}

export interface InboxState extends InboxList {
  /** The human's peer id, as the daemon names it (GET /inbox's human_peer_id). */
  humanPeerId?: string;
  /** Every open ask to the human (GET /inbox?needs_reply=1), unpaged. */
  needsYou: InboxItem[];
  /** The unread items (GET /inbox?unread=1), read only while wanted. */
  unread: InboxList;
  /** Show or stop reading the unread list (the Inbox's Unread filter). */
  wantUnread: (want: boolean) => void;
  /** null when the inbox loaded; "unavailable" when the daemon has no human inbox. */
  error: string | null;
  markRead: (id: string) => void;
  /** One item as the daemon has it now (GET /inbox/{id}); null when it can't say. */
  readItem: (id: string) => Promise<InboxItem | null>;
  reply: (id: string, body: InboxReply) => Promise<{ action?: string; error?: string }>;
  /** Answers an open ask with one of its quick answers (Deny included). */
  answer: (item: InboxItem, answer: AskAnswer) => Promise<{ action?: string; error?: string }>;
}

/** Items per page, and the most a reload reads back (the daemon's page cap). */
const INBOX_PAGE = 100;
const INBOX_RELOAD_MAX = 500;

/**
 * A paged inbox list (`query` is added to every read, e.g. "unread=1"). It is
 * read again whenever `signal` changes, as deep as it was paged, so every
 * loaded item is fresh and the list has no gaps. Off, it reads nothing.
 */
function useInboxList(apiBase: string, signal: number, query: string, on: boolean, onError: (error: string | null) => void) {
  // The loaded list and the cursor for the items older than it (null at the
  // end, or from a daemon that does not page: it sends no next_cursor).
  // gen is the load that produced the list: its cursor continues that list only.
  const [list, setList] = useState<{ items: InboxItem[]; cursor: string | null; gen: number }>({ items: [], cursor: null, gen: 0 });
  const [humanPeerId, setHumanPeerId] = useState<string | undefined>(undefined);
  const [loading, setLoading] = useState(on);
  const [loadingOlder, setLoadingOlder] = useState(false);
  // Every load starts a generation; a response writes only while its
  // generation is current, so a reload overtakes a slower Load older.
  const genRef = useRef(0);
  // How many items are loaded: a reload reads that many again in one page.
  const depthRef = useRef(INBOX_PAGE);
  const errorRef = useRef(onError);
  useEffect(() => {
    errorRef.current = onError;
  }, [onError]);
  const prefix = query ? `${query}&` : "";

  const load = useCallback(async () => {
    const gen = ++genRef.current;
    setLoading(true);
    try {
      const limit = Math.min(Math.max(depthRef.current, INBOX_PAGE), INBOX_RELOAD_MAX);
      const res = await fetch(`${apiBase}/inbox?${prefix}limit=${limit}`);
      if (gen !== genRef.current) return;
      if (res.status === 503) {
        // Home offline (through the relay): the banner says so. Otherwise the
        // daemon has no human peer.
        const body = (await res.json().catch(() => ({}))) as { error?: string };
        if (gen !== genRef.current) return;
        errorRef.current(body.error === HOME_OFFLINE ? HOME_OFFLINE : "unavailable");
        return;
      }
      if (!res.ok) {
        errorRef.current(`Error ${res.status}`);
        return;
      }
      const data = (await res.json()) as { items?: InboxItem[]; next_cursor?: string | null; human_peer_id?: string };
      if (gen !== genRef.current) return;
      if (data.human_peer_id) setHumanPeerId(data.human_peer_id);
      const fresh = data.items ?? [];
      depthRef.current = fresh.length;
      setList({ items: fresh, cursor: data.next_cursor ?? null, gen });
      errorRef.current(null);
    } catch (err) {
      if (gen === genRef.current) errorRef.current(err instanceof Error ? err.message : "Failed to load inbox");
    } finally {
      if (gen === genRef.current) setLoading(false);
    }
  }, [apiBase, prefix]);

  const loadOlder = useCallback(async () => {
    const cursor = list.cursor;
    // The generation of the list this cursor belongs to; a reload started
    // since (even one still in flight) makes the cursor stale.
    const gen = list.gen;
    if (!cursor || gen !== genRef.current) return;
    setLoadingOlder(true);
    try {
      const res = await fetch(`${apiBase}/inbox?${prefix}limit=${INBOX_PAGE}&cursor=${encodeURIComponent(cursor)}`);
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
      if (gen === genRef.current) errorRef.current(err instanceof Error ? err.message : "Failed to load older items");
    } finally {
      setLoadingOlder(false);
    }
  }, [apiBase, prefix, list.cursor, list.gen]);

  useEffect(() => {
    if (on) void load();
  }, [load, signal, on]);

  // Off, the list holds nothing: a copy that no longer refreshes would go
  // stale, and an in-flight read is dropped.
  useEffect(() => {
    if (on) return;
    const gen = ++genRef.current;
    depthRef.current = INBOX_PAGE;
    setList({ items: [], cursor: null, gen });
    setLoading(false);
  }, [on]);

  const patch = useCallback((change: (item: InboxItem) => InboxItem) => setList((current) => ({ ...current, items: current.items.map(change) })), []);

  const state: InboxList = { items: list.items, loading, hasOlder: list.cursor !== null, loadingOlder, loadOlder };
  return { state, load, patch, humanPeerId };
}

/**
 * The human's inbox. Everything is read from the daemon whenever `signal`
 * changes (the page bumps it on every inbox event), so it follows every
 * surface without polling: the whole list, what needs the human, and, while
 * the Unread filter shows, the unread items.
 */
export function useInbox(apiBase: string, signal: number): InboxState {
  const [listError, setListError] = useState<string | null>(null);
  const [unreadError, setUnreadError] = useState<string | null>(null);
  const [needsError, setNeedsError] = useState<string | null>(null);
  const [unreadOn, setUnreadOn] = useState(false);
  const all = useInboxList(apiBase, signal, "", true, setListError);
  const unread = useInboxList(apiBase, signal, "unread=1", unreadOn, setUnreadError);
  // What needs the human: read whole from the daemon, never from the loaded
  // page, so an old open ask can't fall off it.
  const [needsYou, setNeedsYou] = useState<InboxItem[]>([]);
  // Only the latest read writes, so a slow older response can't bring back
  // an ask already answered.
  const needsGen = useRef(0);

  const loadNeeds = useCallback(async () => {
    const gen = ++needsGen.current;
    try {
      const res = await fetch(`${apiBase}/inbox?needs_reply=1`);
      if (gen !== needsGen.current) return;
      // What needs the human is never guessed: a failed read says so.
      if (!res.ok) {
        if (res.status !== 503) setNeedsError(`Error ${res.status} reading what needs you`);
        return;
      }
      const data = (await res.json()) as { items?: InboxItem[] };
      if (gen !== needsGen.current) return;
      // An older daemon ignores needs_reply and sends the plain list.
      setNeedsYou((data.items ?? []).filter(isOpenAsk));
      setNeedsError(null);
    } catch (err) {
      if (gen === needsGen.current) setNeedsError(err instanceof Error ? err.message : "Failed to read what needs you");
    }
  }, [apiBase]);

  useEffect(() => {
    void loadNeeds();
  }, [loadNeeds, signal]);

  const reload = useCallback(async () => {
    await Promise.all([all.load(), loadNeeds(), unreadOn ? unread.load() : null]);
  }, [all, unread, loadNeeds, unreadOn]);

  const markRead = useCallback(
    (id: string) => {
      const read = (item: InboxItem) => (item.id === id ? { ...item, read: true } : item);
      all.patch(read);
      unread.patch(read);
      setNeedsYou((current) => current.map(read));
      void fetch(`${apiBase}/inbox/${encodeURIComponent(id)}/read`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ surface: DASHBOARD_SURFACE }),
      }).catch((err) => console.error("Failed to mark inbox item read:", err));
    },
    [apiBase, all, unread],
  );

  const readItem = useCallback(
    async (id: string) => {
      try {
        const res = await fetch(`${apiBase}/inbox/${encodeURIComponent(id)}`);
        return res.ok ? ((await res.json()) as InboxItem) : null;
      } catch {
        return null;
      }
    },
    [apiBase],
  );

  const answer = useCallback(
    async (item: Pick<InboxItem, "id" | "correlation_id">, a: AskAnswer) => {
      const result = await answerAsk(apiBase, item, a);
      if (!result.error) await reload();
      return result;
    },
    [apiBase, reload],
  );
  const reply = useCallback(
    (id: string, body: InboxReply) => answer({ id }, { title: "", ..."option_id" in body ? { option_id: body.option_id } : { text: body.text } }),
    [answer],
  );

  return {
    ...all.state,
    humanPeerId: all.humanPeerId,
    needsYou,
    unread: unread.state,
    wantUnread: setUnreadOn,
    error: listError ?? needsError ?? (unreadOn ? unreadError : null),
    markRead,
    readItem,
    reply,
    answer,
  };
}
