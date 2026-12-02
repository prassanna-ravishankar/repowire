"use client";

// The human's conversations (#740), read from the daemon's projection:
// GET /conversation, GET /conversations and POST /conversation. The daemon
// places every item in its one conversation and decides what each zoom
// holds; the dashboard only renders, pages and sends.

import { useCallback, useEffect, useRef, useState } from "react";
import { DASHBOARD_SURFACE } from "./useInbox";

export type Zoom = "direct" | "chatter" | "all";
export const ZOOMS: { id: Zoom; label: string }[] = [
  { id: "direct", label: "Direct" },
  { id: "chatter", label: "Chatter" },
  { id: "all", label: "All" },
];

/** The type filters at All, as the app labels them. */
export const ACTIVITY_TYPES: { id: string; label: string }[] = [
  { id: "message", label: "Messages" },
  { id: "ask_flow", label: "Asks" },
  { id: "delivery", label: "Delivery" },
  { id: "peer", label: "Peers" },
  { id: "system", label: "System" },
  { id: "turn", label: "Turns" },
];

/** The Every agent view. */
export const ALL_PEERS = "*";

export interface ConvParty {
  peer_id?: string;
  name: string;
  role?: string;
}

export interface ConvItem {
  id: string;
  source: "inbox" | "message" | "event" | "turn";
  kind: "message" | "ask" | "notice" | "activity" | "answer";
  type: string;
  peer: string;
  peer_name?: string;
  from?: ConvParty;
  to?: ConvParty;
  excerpt: string;
  created_at: string;
  unread?: boolean;
  state?: string;
  correlation_id?: string;
  thread_id?: string;
  in_reply_to?: string;
  question_kind?: "text" | "choice" | "acknowledge";
  options?: { id: string; title: string }[];
  answer?: { text?: string; option_id?: string | null; surface?: string; at?: string };
  resolution?: { state: string; by?: string; by_name?: string; reason?: string; at?: string };
  surface?: string;
  direct_anchor?: string;
}

export interface OpenAsk {
  id: string;
  peer: string;
  peer_name?: string;
  correlation_id: string;
  excerpt: string;
  created_at: string;
  question_kind?: string;
}

export interface ConversationPage {
  peer: string;
  zoom: Zoom;
  items: ConvItem[];
  older: string | null;
  newer: string | null;
  open_asks: OpenAsk[];
}

export interface ConversationRow {
  peer: string;
  display_name: string;
  role?: string;
  online?: boolean;
  description?: string;
  last_item_at?: string;
  unread_count: number;
  open_asks_count: number;
}

/** Is the item the human's own? */
export function fromHuman(item: ConvItem): boolean {
  return item.from?.role === "human";
}

/** Items per page; the daemon caps a page at 200. */
export const PAGE = 50;
const RELOAD_MAX = 200;

class HttpError extends Error {
  constructor(
    public status: number,
    public code: string | undefined,
    message: string,
  ) {
    super(message);
  }
}

async function getJSON<T>(url: string): Promise<T> {
  const res = await fetch(url);
  if (!res.ok) {
    let detail = `Error ${res.status}`;
    let code: string | undefined;
    try {
      const body = await res.json();
      if (typeof body?.detail === "string") detail = body.detail;
      code = typeof body?.code === "string" ? body.code : undefined;
    } catch {
      // A plain-text 404 is an older daemon without the projection.
      if (res.status === 404) detail = "this daemon has no conversations yet; update it";
    }
    throw new HttpError(res.status, code, detail);
  }
  return (await res.json()) as T;
}

function pageURL(apiBase: string, peer: string, zoom: Zoom, types: string[], extra: Record<string, string>): string {
  const q = new URLSearchParams({ peer, zoom, ...extra });
  if (zoom === "all" && types.length > 0) q.set("types", types.join(","));
  return `${apiBase}/conversation?${q.toString()}`;
}

export interface ConversationState {
  items: ConvItem[];
  openAsks: OpenAsk[];
  hasOlder: boolean;
  loading: boolean;
  loadingOlder: boolean;
  error: string | null;
  loadOlder: () => Promise<void>;
  /** The item the last around= load centred on, with its load's sequence. */
  centred: { id: string; seq: number } | null;
}

/**
 * One conversation at one zoom. It reads the newest page, or the page around
 * `focus` when one is given, and reads again whenever `signal` changes (the
 * page bumps it on every conversation event). A reload reads as many items as
 * are loaded, so paging back is kept.
 */
export function useConversation(
  apiBase: string,
  peer: string,
  zoom: Zoom,
  types: string[],
  signal: number,
  focus: { id: string; seq: number } | null,
): ConversationState {
  const [page, setPage] = useState<{ items: ConvItem[]; older: string | null; openAsks: OpenAsk[] }>({ items: [], older: null, openAsks: [] });
  const [loading, setLoading] = useState(true);
  const [loadingOlder, setLoadingOlder] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [centred, setCentred] = useState<{ id: string; seq: number } | null>(null);
  const genRef = useRef(0);
  const depthRef = useRef(PAGE);
  // A focus is read once, by the load it triggered; later reloads read newest.
  const focusDoneRef = useRef<number | null>(null);
  const typeKey = types.join(",");

  // A new view starts at one page.
  useEffect(() => {
    depthRef.current = PAGE;
  }, [peer, zoom, typeKey]);

  useEffect(() => {
    const gen = ++genRef.current;
    const pendingFocus = focus && focusDoneRef.current !== focus.seq ? focus : null;
    const load = async () => {
      setLoading(true);
      const typeList = typeKey ? typeKey.split(",") : [];
      try {
        let data: ConversationPage;
        if (pendingFocus) {
          focusDoneRef.current = pendingFocus.seq;
          try {
            data = await getJSON<ConversationPage>(pageURL(apiBase, peer, zoom, typeList, { around: pendingFocus.id, limit: String(PAGE) }));
            if (gen === genRef.current) setCentred({ id: pendingFocus.id, seq: pendingFocus.seq });
          } catch (err) {
            // Not at this zoom (or gone): fall back to the newest page.
            if (!(err instanceof HttpError) || err.status !== 404) throw err;
            data = await getJSON<ConversationPage>(pageURL(apiBase, peer, zoom, typeList, { limit: String(PAGE) }));
          }
        } else {
          const limit = Math.min(Math.max(depthRef.current, PAGE), RELOAD_MAX);
          data = await getJSON<ConversationPage>(pageURL(apiBase, peer, zoom, typeList, { limit: String(limit) }));
        }
        if (gen !== genRef.current) return;
        setPage({ items: data.items ?? [], older: data.older ?? null, openAsks: data.open_asks ?? [] });
        setError(null);
      } catch (err) {
        if (gen !== genRef.current) return;
        setError(err instanceof Error ? err.message : "failed to load the conversation");
      } finally {
        if (gen === genRef.current) setLoading(false);
      }
    };
    void load();
  }, [apiBase, peer, zoom, typeKey, signal, focus]);

  const loadOlder = useCallback(async () => {
    if (!page.older || loadingOlder) return;
    const gen = genRef.current;
    setLoadingOlder(true);
    try {
      const typeList = typeKey ? typeKey.split(",") : [];
      const data = await getJSON<ConversationPage>(pageURL(apiBase, peer, zoom, typeList, { before: page.older, limit: String(PAGE) }));
      if (gen !== genRef.current) return;
      setPage((prev) => {
        const seen = new Set(prev.items.map((it) => it.id));
        const older = (data.items ?? []).filter((it) => !seen.has(it.id));
        depthRef.current = prev.items.length + older.length;
        return { items: [...older, ...prev.items], older: data.older ?? null, openAsks: prev.openAsks };
      });
    } catch (err) {
      if (gen === genRef.current) setError(err instanceof Error ? err.message : "failed to load older items");
    } finally {
      setLoadingOlder(false);
    }
  }, [apiBase, peer, zoom, typeKey, page.older, loadingOlder]);

  return {
    items: page.items,
    openAsks: page.openAsks,
    hasOlder: Boolean(page.older),
    loading,
    loadingOlder,
    error,
    loadOlder,
    centred,
  };
}

/** The "Talking to" rows: Every agent first, then each peer with its counts. */
export function useConversations(apiBase: string, signal: number): { rows: ConversationRow[]; error: string | null } {
  const [rows, setRows] = useState<ConversationRow[]>([]);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => {
    let live = true;
    getJSON<{ conversations: ConversationRow[] }>(`${apiBase}/conversations`)
      .then((data) => {
        if (!live) return;
        setRows(data.conversations ?? []);
        setError(null);
      })
      .catch((err) => {
        if (live) setError(err instanceof Error ? err.message : "failed to load conversations");
      });
    return () => {
      live = false;
    };
  }, [apiBase, signal]);
  return { rows, error };
}

export interface SendBody {
  text: string;
  /** The viewed peer; left out in the Every agent view and on a reply. */
  to?: string;
  in_reply_to?: string;
  attachments?: Record<string, unknown>[];
}

export interface SendResult {
  ok: boolean;
  id?: string;
  peer?: string;
  answered?: string;
  error?: string;
}

function newKey(): string {
  try {
    if (typeof crypto !== "undefined" && "randomUUID" in crypto) return crypto.randomUUID();
  } catch {
    // fall through
  }
  return `k-${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}`;
}

/**
 * Sends one message as the human. A network failure is retried once with the
 * same idempotency key, so the daemon sends it at most once.
 */
export async function sendConversation(apiBase: string, body: SendBody): Promise<SendResult> {
  const payload = { ...body, idempotency_key: newKey(), surface: DASHBOARD_SURFACE };
  for (let attempt = 0; attempt < 2; attempt++) {
    let res: Response;
    try {
      res = await fetch(`${apiBase}/conversation`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      });
    } catch {
      if (attempt === 0) continue;
      return { ok: false, error: "the daemon did not answer; check the connection" };
    }
    let data: Record<string, unknown> = {};
    try {
      data = await res.json();
    } catch {
      // keep the status
    }
    if (!res.ok) {
      const detail = data.detail;
      const message =
        typeof detail === "string"
          ? detail
          : detail && typeof detail === "object" && "hint" in detail
            ? String((detail as { hint: unknown }).hint)
            : `Error ${res.status}`;
      return { ok: false, error: message };
    }
    return {
      ok: true,
      id: typeof data.id === "string" ? data.id : undefined,
      peer: typeof data.peer === "string" ? data.peer : undefined,
      answered: typeof data.answered === "string" ? data.answered : undefined,
    };
  }
  return { ok: false, error: "send failed" };
}

/** The full text of an item: excerpts are cut at 200 characters. */
export async function itemBody(apiBase: string, item: ConvItem): Promise<string | null> {
  try {
    if (item.id.startsWith("inb-")) {
      const res = await fetch(`${apiBase}/inbox/${encodeURIComponent(item.id)}`);
      if (!res.ok) return null;
      const data = await res.json();
      return typeof data?.text === "string" ? data.text : null;
    }
    if (item.id.startsWith("msg-")) {
      const res = await fetch(`${apiBase}/messages/${encodeURIComponent(item.id)}`);
      if (!res.ok) return null;
      const data = await res.json();
      return typeof data?.text === "string" ? data.text : null;
    }
  } catch {
    // fall through
  }
  return null;
}

/** An excerpt the daemon cut short ends in an ellipsis. */
export function isCut(item: ConvItem): boolean {
  return item.excerpt.endsWith("…");
}
