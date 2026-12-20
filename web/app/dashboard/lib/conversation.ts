"use client";

// The human's conversations (#740), read from the daemon's projection:
// GET /conversation, GET /conversations and POST /conversation. The daemon
// places every item in its one conversation and decides what each zoom
// holds; the dashboard only renders, pages and sends.

import { useCallback, useEffect, useRef, useState } from "react";
import { homeOfflineText } from "./machines";
import type { RemoteRef } from "../types";
import { DASHBOARD_SURFACE } from "./utils";

export interface ConvParty {
  peer_id?: string;
  name: string;
  /** The name a person reads (see Peer.label). */
  label?: string;
  role?: string;
  /** An agent on another machine, in parts (peer_id is then opaque). */
  remote?: RemoteRef;
}

export interface ConvItem {
  id: string;
  source: "inbox" | "message" | "event" | "turn";
  kind: "message" | "ask" | "notice" | "activity" | "answer";
  type: string;
  /** The conversation's agent; opaque for one on another machine (see remote). */
  peer: string;
  remote?: RemoteRef;
  peer_name?: string;
  peer_label?: string;
  from?: ConvParty;
  to?: ConvParty;
  excerpt: string;
  /** The whole body, up to 8 KB, on a Direct item (newer daemons); text_cut
   *  when the daemon cut it there. Absent: only the excerpt came. */
  text?: string;
  text_cut?: boolean;
  created_at: string;
  unread?: boolean;
  state?: string;
  /** When the agent took the human's send (state "read"). */
  read_at?: string;
  /** "uncertain": the send may have reached an agent on another machine
   *  unconfirmed; it is not sent again. delivery_warning is the text to show
   *  beside it, never with a retry (#1435). */
  delivery?: "uncertain";
  delivery_warning?: string;
  correlation_id?: string;
  thread_id?: string;
  in_reply_to?: string;
  question_kind?: "text" | "choice" | "acknowledge";
  /** The question's scope: "tool_permission" is an approval, which can be denied. */
  question_scope?: string;
  options?: { id: string; title: string; description?: string | null }[];
  /** The human's answer; a Deny reads "Denied" as its text. */
  answer?: { text?: string; option_id?: string | null; surface?: string; at?: string };
  resolution?: { state: string; by?: string; by_name?: string; reason?: string; at?: string };
  surface?: string;
  /** The agent's turn this was sent in, on the last item of that turn (newer daemons). */
  turn?: AgentTurn;
}

/** One agent turn as the daemon summarises it from the agent's transcript. */
export interface AgentTurn {
  session_id: string;
  turn_id: string;
  started_at: string;
  /** Absent while the turn runs. */
  ended_at?: string;
  /** The turn's own tool calls; a subagent's are not counted. */
  tools: number;
  subagents: number;
  /** A finished turn's done card, from its own tool calls; absent while it
   *  runs or when it changed, tested and opened nothing. */
  result?: TurnResult;
}

/** What a turn did, each part absent when it didn't. */
export interface TurnResult {
  changes?: { added: number; removed: number; files: number };
  /** The turn's last test run. `passed` is null when its result isn't known
   *  (a pipe, or a later step after it): it ran, no verdict. */
  tests?: { command: string; passed: boolean | null };
  /** The pull request it opened (gh pr create). */
  pr?: string;
}

/** The pull request's number, from its URL: "#1072". */
export function prNumber(pr: string): string | null {
  const last = pr.replace(/\/+$/, "").split("/").pop() ?? "";
  return /^\d+$/.test(last) ? `#${last}` : null;
}

export interface OpenAsk {
  id: string;
  peer: string;
  peer_name?: string;
  peer_label?: string;
  correlation_id: string;
  excerpt: string;
  created_at: string;
  question_kind?: string;
  /** The asker's scope: "tool_permission" is an approval. */
  question_scope?: string;
}

export interface ConversationPage {
  peer: string;
  items: ConvItem[];
  older: string | null;
  newer: string | null;
  open_asks: OpenAsk[];
}

export interface ConversationRow {
  /** Opaque for an agent on another machine: remote says which. */
  peer: string;
  remote?: RemoteRef;
  display_name: string;
  /** The name a person reads (see Peer.label). */
  label?: string;
  role?: string;
  online?: boolean;
  description?: string;
  last_item_at?: string;
  unread_count: number;
  open_asks_count: number;
}

/** Is the item the human's own? */
// One word per state, as the app shows them. The human's sends are mail: sent,
// then read once the agent has it. "open" reads by direction: an agent's
// question needs you; your own send, from a daemon before mail, waits for the
// agent's reply (#767).
const STATE_LABEL: Record<string, string> = {
  sent: "sent",
  read: "read",
  open: "needs you",
  answered: "answered",
  declined: "declined",
  withdrawn: "withdrawn",
  expired: "expired",
  closed: "closed",
  lost: "lost",
  resolved: "resolved",
  queued: "queued",
  failed: "not delivered",
};

/** An item's state in a word; `mine` is the human's own send. */
export function stateLabel(state: string, mine: boolean): string {
  return mine && state === "open" ? "waiting for a reply" : STATE_LABEL[state] ?? state;
}


export function fromHuman(item: ConvItem): boolean {
  return item.from?.role === "human";
}

/** Items per page; the daemon caps a page at 200. */
export const PAGE = 50;
const RELOAD_MAX = 200;

/**
 * What a read that failed because home is offline (503 home_offline) shows in
 * place of an error: nothing. The banner says it in the human sentence; the
 * relay's detail (a raw time and a CLI hint) is for agents and logs.
 */
export const HOME_OFFLINE = "home_offline";

/** A failed read as the view shows it: the daemon's detail, or HOME_OFFLINE. */
function readError(err: unknown, fallback: string): string {
  if (err instanceof HttpError && err.error === HOME_OFFLINE) return HOME_OFFLINE;
  return err instanceof Error ? err.message : fallback;
}

class HttpError extends Error {
  constructor(
    public status: number,
    public code: string | undefined,
    message: string,
    public error?: string,
  ) {
    super(message);
  }
}

async function getJSON<T>(url: string): Promise<T> {
  const res = await fetch(url);
  if (!res.ok) {
    let detail = `Error ${res.status}`;
    let code: string | undefined;
    let error: string | undefined;
    try {
      const body = await res.json();
      if (typeof body?.detail === "string") detail = body.detail;
      code = typeof body?.code === "string" ? body.code : undefined;
      error = typeof body?.error === "string" ? body.error : undefined;
    } catch {
      // A plain-text 404 is an older daemon without the projection.
      if (res.status === 404) detail = "this daemon has no conversations yet; update it";
    }
    throw new HttpError(res.status, code, detail, error);
  }
  return (await res.json()) as T;
}

/** The conversation with one agent at Direct: the human's own items with it. */
function pageURL(apiBase: string, peer: string, extra: Record<string, string>): string {
  const q = new URLSearchParams({ peer, zoom: "direct", ...extra });
  return `${apiBase}/conversation?${q.toString()}`;
}

/** Backoff between retries of a failed read: 2s, doubling, at most 30s. */
export const RETRY_MS = [2000, 4000, 8000, 16000, 30000];

/**
 * A read that failed is read again until it lands: after a backoff, and at
 * once when the browser is back online or the tab comes to the front. The
 * event stream can outlive the outage (its events then ask for reads that
 * fail), so its reconnect alone cannot be relied on. Nothing runs while the
 * last read succeeded. Returns a number to add to the read's signal.
 */
export function useRetry(failed: boolean): number {
  const [nonce, setNonce] = useState(0);
  const tries = useRef(0);
  useEffect(() => {
    if (!failed) {
      tries.current = 0;
      return;
    }
    const again = () => setNonce((n) => n + 1);
    const delay = RETRY_MS[Math.min(tries.current, RETRY_MS.length - 1)];
    tries.current++;
    const timer = window.setTimeout(again, delay);
    const onVisible = () => {
      if (document.visibilityState === "visible") again();
    };
    window.addEventListener("online", again);
    window.addEventListener("focus", again);
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      window.clearTimeout(timer);
      window.removeEventListener("online", again);
      window.removeEventListener("focus", again);
      document.removeEventListener("visibilitychange", onVisible);
    };
    // nonce: each failed retry arms the next.
  }, [failed, nonce]);
  return nonce;
}

export interface ConversationState {
  items: ConvItem[];
  openAsks: OpenAsk[];
  hasOlder: boolean;
  loading: boolean;
  loadingOlder: boolean;
  error: string | null;
  loadOlder: () => Promise<void>;
}

/**
 * The conversation with one agent: the newest page, read again whenever
 * `signal` changes (the page bumps it on conversation events). A reload reads
 * as many items as are loaded, so paging back is kept.
 */
export function useConversation(apiBase: string, peer: string, signal: number, scopeKey: string = apiBase): ConversationState {
  type Page = { items: ConvItem[]; older: string | null; openAsks: OpenAsk[] };
  const empty: Page = { items: [], older: null, openAsks: [] };
  const [page, setPage] = useState<Page>(empty);
  const [loading, setLoading] = useState(true);
  const [loadingOlder, setLoadingOlder] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const genRef = useRef(0);
  const depthRef = useRef(PAGE);
  const retry = useRetry(error !== null);

  // A new conversation starts empty, at one page: the previous one's items
  // are never shown under the new header.
  const viewKey = `${scopeKey}|${apiBase}|${peer}`;
  const [shownKey, setShownKey] = useState(viewKey);
  if (shownKey !== viewKey) {
    setShownKey(viewKey);
    setPage(empty);
    setError(null);
    setLoading(true);
  }

  useEffect(() => {
    depthRef.current = PAGE;
  }, [viewKey]);

  useEffect(() => {
    const gen = ++genRef.current;
    let active = true;
    const load = async () => {
      setLoading(true);
      const limit = String(Math.min(Math.max(depthRef.current, PAGE), RELOAD_MAX));
      try {
        const data = await getJSON<ConversationPage>(pageURL(apiBase, peer, { limit }));
        if (!active || gen !== genRef.current) return;
        setPage({ items: data.items ?? [], older: data.older ?? null, openAsks: data.open_asks ?? [] });
        setError(null);
      } catch (err) {
        if (!active || gen !== genRef.current) return;
        setError(readError(err, "failed to load the conversation"));
      } finally {
        if (active && gen === genRef.current) setLoading(false);
      }
    };
    void load();
    return () => {
      active = false;
    };
    // peer and scopeKey are part of viewKey.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [apiBase, viewKey, signal, retry]);

  const loadOlder = useCallback(async () => {
    if (!page.older || loadingOlder) return;
    // An older page supersedes any reload in flight, which read fewer items.
    const gen = ++genRef.current;
    setLoadingOlder(true);
    try {
      const data = await getJSON<ConversationPage>(pageURL(apiBase, peer, { before: page.older, limit: String(PAGE) }));
      if (gen !== genRef.current) return;
      setPage((prev) => {
        const seen = new Set(prev.items.map((it) => it.id));
        const items = [...(data.items ?? []).filter((it) => !seen.has(it.id)), ...prev.items];
        depthRef.current = items.length;
        return { ...prev, items, older: data.older ?? null };
      });
    } catch (err) {
      if (gen === genRef.current) setError(readError(err, "failed to load older items"));
    } finally {
      setLoadingOlder(false);
      setLoading(false);
    }
  }, [apiBase, peer, page.older, loadingOlder]);

  return { items: page.items, openAsks: page.openAsks, hasOlder: Boolean(page.older), loading, loadingOlder, error, loadOlder };
}

/**
 * The open asks of this conversation that the loaded page does not hold, each
 * read whole by `?around=<id>` so it can be answered where it shows. One drops
 * out once the page holds it or it is no longer open.
 */
export function useEarlierAsks(apiBase: string, peer: string, openAsks: OpenAsk[], loaded: ConvItem[], scopeKey: string = apiBase): ConvItem[] {
  const [read, setRead] = useState<Record<string, ConvItem>>({});
  const [shownKey, setShownKey] = useState(`${scopeKey}|${peer}`);
  if (shownKey !== `${scopeKey}|${peer}`) {
    setShownKey(`${scopeKey}|${peer}`);
    setRead({});
  }
  const loadedIds = new Set(loaded.map((it) => it.id));
  const missing = openAsks.filter((a) => a.peer === peer && !loadedIds.has(a.id)).map((a) => a.id);
  const missingKey = missing.join(",");
  useEffect(() => {
    if (!missingKey) return;
    let live = true;
    for (const id of missingKey.split(",")) {
      if (read[id]) continue;
      getJSON<ConversationPage>(pageURL(apiBase, peer, { around: id, limit: "1" }))
        .then((data) => {
          const item = (data.items ?? []).find((it) => it.id === id);
          if (live && item) setRead((prev) => ({ ...prev, [id]: item }));
        })
        .catch(() => {
          // Not shown above the composer; the counts still say it needs you.
        });
    }
    return () => {
      live = false;
    };
    // read is consulted, not followed: an item read once is kept.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [apiBase, peer, missingKey]);
  return missing
    .map((id) => read[id])
    .filter((it): it is ConvItem => Boolean(it))
    .sort((a, b) => a.created_at.localeCompare(b.created_at));
}

/**
 * The open asks only, for a composer shown without the conversation (an
 * agent's Expanded view): its newest answerable one is what a send answers.
 * Read again whenever `signal` changes; a failed read keeps the last list.
 */
export function useOpenAsks(apiBase: string, peer: string, signal: number, scopeKey: string = apiBase): OpenAsk[] {
  const [state, setState] = useState<{ key: string; asks: OpenAsk[] }>({ key: "", asks: [] });
  const key = `${scopeKey}|${apiBase}|${peer}`;
  useEffect(() => {
    let live = true;
    getJSON<ConversationPage>(pageURL(apiBase, peer, { limit: "1" }))
      .then((data) => {
        if (live) setState({ key, asks: data.open_asks ?? [] });
      })
      .catch(() => {
        // The composer then sends a new message; the counts still say an ask waits.
      });
    return () => {
      live = false;
    };
  }, [apiBase, peer, key, signal]);
  return state.key === key ? state.asks : [];
}

/**
 * One row per conversation with its counts, and the every-agent row (`*`)
 * with the totals. `loaded` once the daemon has answered; a failed read keeps
 * the last rows.
 */
export function useConversations(apiBase: string, signal: number): { rows: ConversationRow[]; error: string | null; loaded: boolean } {
  const [rows, setRows] = useState<ConversationRow[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [loaded, setLoaded] = useState(false);
  const retry = useRetry(error !== null);
  useEffect(() => {
    let live = true;
    getJSON<{ conversations: ConversationRow[] }>(`${apiBase}/conversations`)
      .then((data) => {
        if (!live) return;
        setRows(data.conversations ?? []);
        setLoaded(true);
        setError(null);
      })
      .catch((err) => {
        if (live) setError(readError(err, "failed to load conversations"));
      });
    return () => {
      live = false;
    };
  }, [apiBase, signal, retry]);
  return { rows, error, loaded };
}

export interface SendBody {
  text: string;
  /** The agent talked to. */
  to?: string;
  in_reply_to?: string;
  attachments?: Record<string, unknown>[];
}

export interface SendResult {
  ok: boolean;
  id?: string;
  peer?: string;
  answered?: string;
  /** The ask the send opened (or the one it answered). */
  correlation_id?: string;
  /** Accepted, with a caveat: delivery to another machine is uncertain. Do not resend. */
  warning?: string;
  error?: string;
}

export function newSendKey(): string {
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
export async function sendConversation(apiBase: string, body: SendBody, key = newSendKey()): Promise<SendResult> {
  const payload = { ...body, idempotency_key: key, surface: DASHBOARD_SURFACE };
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
        data.error === "home_offline"
          ? homeOfflineText(typeof data.home_id === "string" ? data.home_id : undefined, typeof data.home_seen_at === "string" ? data.home_seen_at : undefined)
          : typeof detail === "string"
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
      correlation_id: typeof data.correlation_id === "string" ? data.correlation_id : undefined,
      warning: typeof data.warning === "string" && data.warning ? data.warning : undefined,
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

/** More of the body than the item carries, and readable by id (an inbox
 *  item or a message): its text was cut at 8 KB, or, from a daemon without
 *  text, its excerpt was cut short (an ellipsis). The app's rule too. */
export function isCut(item: ConvItem): boolean {
  if (!item.id.startsWith("inb-") && !item.id.startsWith("msg-")) return false;
  if (item.text !== undefined) return item.text_cut === true;
  return item.excerpt.endsWith("…");
}

/**
 * Marks an inbox item read, as iOS does (POST /inbox/{id}/read). The daemon
 * announces the change, and the counts are read again from /conversations.
 */
export function markRead(apiBase: string, id: string): void {
  void fetch(`${apiBase}/inbox/${encodeURIComponent(id)}/read`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ surface: DASHBOARD_SURFACE }),
  }).catch((err) => console.error("Failed to mark inbox item read:", err));
}
