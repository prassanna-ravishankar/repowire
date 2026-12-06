"use client";

// The human's conversations (#740), read from the daemon's projection:
// GET /conversation, GET /conversations and POST /conversation. The daemon
// places every item in its one conversation and decides what each zoom
// holds; the dashboard only renders, pages and sends.

import { useCallback, useEffect, useRef, useState } from "react";
import { attachmentPage, mergeAttachmentProjection, type AttachmentProjection, type AttachmentEvidence } from "./attachmentEvidence";
import { homeOfflineText } from "./machines";
import type { RemoteRef } from "../types";
import { DASHBOARD_SURFACE } from "./utils";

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
  /** The name a person reads (see Peer.label). */
  label?: string;
  role?: string;
  /** An agent on another machine, in parts (peer_id is then opaque). */
  remote?: RemoteRef;
}

export interface ConvItem {
  attachment_evidence?: AttachmentEvidence;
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
  direct_anchor?: string;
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
}

export interface ConversationPage {
  attachment_projection?: AttachmentProjection;
  peer: string;
  zoom: Zoom;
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
// One word per state, as the app shows them. "open" reads by direction: an
// agent's ask needs you; your own send waits for the agent's reply (#767).
const STATE_LABEL: Record<string, string> = {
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

/**
 * Where one of the human's sends stands, as the daemon records it (#767): the
 * send's own item in its agent's Direct conversation. By item id when the send
 * returned one (`around` names it, however old); else by correlation id in
 * the newest page, which a just-made send is in. null when it can't be read.
 */
export async function sendState(apiBase: string, peer: string, send: { id?: string; correlation_id: string }): Promise<ConvItem | null> {
  const base = `${apiBase}/conversation?peer=${encodeURIComponent(peer)}&zoom=direct`;
  try {
    const res = await fetch(send.id ? `${base}&around=${encodeURIComponent(send.id)}&limit=1` : `${base}&limit=${PAGE}`);
    if (!res.ok) return null;
    const data = (await res.json()) as { items?: ConvItem[] };
    const items = data.items ?? [];
    return send.id
      ? items.find((item) => item.id === send.id) ?? null
      : items.find((item) => fromHuman(item) && item.correlation_id === send.correlation_id) ?? null;
  } catch {
    return null;
  }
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

function pageURL(apiBase: string, peer: string, zoom: Zoom, types: string[], extra: Record<string, string>): string {
  const q = new URLSearchParams({ peer, zoom, ...extra });
  if (zoom === "all" && types.length > 0) q.set("types", types.join(","));
  return `${apiBase}/conversation?${q.toString()}`;
}

export interface ConversationState {
  attachmentProjection?: AttachmentProjection;
  items: ConvItem[];
  openAsks: OpenAsk[];
  hasOlder: boolean;
  loading: boolean;
  loadingOlder: boolean;
  error: string | null;
  loadOlder: () => Promise<void>;
  /** The anchor the shown page was read around, once it landed. */
  centred: Anchor | null;
}

/** An item the view is held at (an Inbox jump), with the jump's sequence. */
export interface Anchor {
  id: string;
  seq: number;
}

/**
 * One conversation at one zoom. Without an anchor it reads the newest page;
 * with one it reads the page around that item, and keeps reading around it on
 * every reload, so live events never swap the page out under the reader. It
 * reads again whenever `signal` changes (the page bumps it on conversation
 * events). A reload reads as many items as are loaded, so paging back is kept.
 * When the anchor is not in this conversation at this zoom, `onAnchorMiss`
 * is called and the newest page is shown.
 */
export function useConversation(
  apiBase: string,
  peer: string,
  zoom: Zoom,
  types: string[],
  signal: number,
  anchor: Anchor | null,
  onAnchorMiss: () => void,
  scopeKey: string = apiBase,
): ConversationState {
  type Page = { attachmentProjection?: AttachmentProjection; items: ConvItem[]; older: string | null; openAsks: OpenAsk[]; centred: Anchor | null };
  const empty: Page = { items: [], older: null, openAsks: [], centred: null };
  const [page, setPage] = useState<Page>(empty);
  const [loading, setLoading] = useState(true);
  const [loadingOlder, setLoadingOlder] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const genRef = useRef(0);
  const depthRef = useRef(PAGE);
  // How many loaded items are older than the anchor: an anchored reload is
  // centred on it, so it reads enough to keep every one of them.
  const olderThanAnchorRef = useRef(0);
  const missRef = useRef(onAnchorMiss);
  useEffect(() => {
    missRef.current = onAnchorMiss;
  }, [onAnchorMiss]);
  const typeKey = types.join(",");

  // A new view (conversation, zoom, filters or anchor) starts empty, at one
  // page: the previous view's items are never shown under the new header.
  const viewKey = `${scopeKey}|${apiBase}|${peer}|${zoom}|${typeKey}|${anchor ? `${anchor.id}#${anchor.seq}` : ""}`;
  const [shownKey, setShownKey] = useState(viewKey);
  if (shownKey !== viewKey) {
    setShownKey(viewKey);
    setPage(empty);
    setError(null);
    setLoading(true);
  }

  useEffect(() => {
    depthRef.current = PAGE;
    olderThanAnchorRef.current = 0;
  }, [viewKey]);

  useEffect(() => {
    const gen = ++genRef.current;
    let active = true;
    const load = async () => {
      setLoading(true);
      const typeList = typeKey ? typeKey.split(",") : [];
      const depth = anchor ? Math.max(depthRef.current, 2 * olderThanAnchorRef.current + 1) : depthRef.current;
      const limit = String(Math.min(Math.max(depth, PAGE), RELOAD_MAX));
      try {
        let data: ConversationPage;
        let centred: Anchor | null = null;
        if (anchor) {
          try {
            data = await getJSON<ConversationPage>(pageURL(apiBase, peer, zoom, typeList, { around: anchor.id, limit }));
            centred = anchor;
          } catch (err) {
            // Not at this zoom (or gone): the newest page, and the view lets go.
            if (!(err instanceof HttpError) || err.status !== 404) throw err;
            data = await getJSON<ConversationPage>(pageURL(apiBase, peer, zoom, typeList, { limit }));
            if (active && gen === genRef.current) missRef.current();
          }
        } else {
          data = await getJSON<ConversationPage>(pageURL(apiBase, peer, zoom, typeList, { limit }));
        }
        if (!active || gen !== genRef.current) return;
        data = attachmentPage(data);
        setPage({ attachmentProjection: data.attachment_projection, items: data.items ?? [], older: data.older ?? null, openAsks: data.open_asks ?? [], centred });
        setError(null);
      } catch (err) {
        if (!active || gen !== genRef.current) return;
        setError(readError(err, "failed to load the conversation"));
      } finally {
        if (active && gen === genRef.current) setLoading(false);
      }
    };
    void load();
    return () => { active = false; };
    // anchor is part of viewKey.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [apiBase, viewKey, signal]);

  const loadOlder = useCallback(async () => {
    if (!page.older || loadingOlder) return;
    // An older page supersedes any reload in flight, which read fewer items.
    const gen = ++genRef.current;
    setLoadingOlder(true);
    try {
      const typeList = typeKey ? typeKey.split(",") : [];
      const data = attachmentPage(await getJSON<ConversationPage>(pageURL(apiBase, peer, zoom, typeList, { before: page.older, limit: String(PAGE) })));
      if (gen !== genRef.current) return;
      setPage((prev) => {
        const seen = new Set(prev.items.map((it) => it.id));
        const older = (data.items ?? []).filter((it) => !seen.has(it.id));
        const items = [...older, ...prev.items];
        depthRef.current = items.length;
        if (anchor) olderThanAnchorRef.current = Math.max(0, items.findIndex((it) => it.id === anchor.id));
        return { ...prev, attachmentProjection: mergeAttachmentProjection(prev.attachmentProjection, data.attachment_projection), items, older: data.older ?? null };
      });
    } catch (err) {
      if (gen === genRef.current) setError(readError(err, "failed to load older items"));
    } finally {
      setLoadingOlder(false);
      setLoading(false);
    }
  }, [apiBase, peer, zoom, typeKey, anchor, page.older, loadingOlder]);

  return {
    attachmentProjection: page.attachmentProjection,
    items: page.items,
    openAsks: page.openAsks,
    hasOlder: Boolean(page.older),
    loading,
    loadingOlder,
    error,
    loadOlder,
    centred: page.centred,
  };
}

/** The "Talking to" rows: Every agent first, then each peer with its counts.
 *  With them, whether this daemon forwards (`capabilities.forward`: POST
 *  /conversation takes `forward`; a daemon without it would send the note as
 *  a plain message). False until the daemon has said. */
export function useConversations(apiBase: string, signal: number): { rows: ConversationRow[]; error: string | null; canForward: boolean } {
  const [rows, setRows] = useState<ConversationRow[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [canForward, setCanForward] = useState(false);
  useEffect(() => {
    let live = true;
    getJSON<{ conversations: ConversationRow[]; capabilities?: Record<string, boolean> }>(`${apiBase}/conversations`)
      .then((data) => {
        if (!live) return;
        setRows(data.conversations ?? []);
        setCanForward(data.capabilities?.forward === true);
        setError(null);
      })
      .catch((err) => {
        if (live) setError(readError(err, "failed to load conversations"));
      });
    return () => {
      live = false;
    };
  }, [apiBase, signal]);
  return { rows, error, canForward };
}

export interface SendBody {
  text: string;
  /** The viewed peer; left out in the Every agent view and on a reply. */
  to?: string;
  in_reply_to?: string;
  attachments?: Record<string, unknown>[];
  /** Forward this item (inb- or msg-) to `to`; text is the note. */
  forward?: string;
}

export interface SendResult {
  ok: boolean;
  id?: string;
  peer?: string;
  answered?: string;
  /** The ask the send opened (or the one it answered). */
  correlation_id?: string;
  /** How a forward went: "delegated" (an open ask moved) or "sent". */
  forwarded?: string;
  /** An open ask the human holds, forwarded to another machine: a copy went, the ask stays theirs. */
  kept_ask?: string;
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
      forwarded: typeof data.forwarded === "string" ? data.forwarded : undefined,
      kept_ask: typeof data.kept_ask === "string" ? data.kept_ask : undefined,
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
