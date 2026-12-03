import { useEffect, useRef, useState } from "react";
import { AlertCircle, Paperclip, RefreshCw } from "lucide-react";
import { cn } from "../lib/utils";
import { fetchOn } from "../lib/machines";
import type { Peer } from "../types";
import { labelOf, peerLabel } from "../types";
import { formatTime } from "./status";
import { MessageBody } from "./MessageBody";

// MessageView mirrors hub.MessageView: a listing carries the preview, a
// fetched message also its text.
export interface MessageView {
  message_id: string;
  kind: string;
  from: string;
  from_role?: string;
  correlation_id?: string;
  preview: string;
  chars: number;
  text?: string;
  attachments?: { id?: string; filename?: string; path?: string }[];
  created_at: string;
  read_at: string | null;
}

interface MessageList {
  delivery: string;
  messages: MessageView[];
  /** The next page's cursor; null at the end, absent from a daemon that does not page. */
  next_cursor?: string | null;
}

const PAGE = 50;

// PeerMessages lists the messages a peer received (GET /messages?peer=) and
// opens one with GET /messages/{id}, which leaves it unread: looking from the
// dashboard never changes what the peer itself sees as new.
/** target: the agent's machine when it is not the one answering. Its
 *  messages are held there, so every read is aimed at it. */
export function PeerMessages({ peer, apiBase, target }: { peer: Peer; apiBase: string; target?: string }) {
  const [unreadOnly, setUnreadOnly] = useState(false);
  // One number per list request, bumped by a refresh and by the unread
  // toggle alike, so a key is never reused (All, Unread, All are three lists).
  const [generation, setGeneration] = useState(0);
  const keyRef = useRef("");
  // The latest answer, tagged with the request it answers; the previous list
  // stays on screen while a new request is in flight.
  const [result, setResult] = useState<{ key: string; list: MessageList | null; error: string | null } | null>(null);
  const requestKey = String(generation);
  const loading = result?.key !== requestKey;

  useEffect(() => {
    keyRef.current = requestKey;
    let live = true;
    const params = new URLSearchParams({ peer: peer.peer_id, limit: String(PAGE) });
    if (unreadOnly) params.set("unread", "1");
    const answer = (list: MessageList | null, error: string | null) => {
      // A failed request keeps the rows already on screen, under the error.
      if (live) setResult((prev) => ({ key: requestKey, list: error ? (prev?.list ?? null) : list, error }));
    };
    fetchOn(`${apiBase}/messages?${params}`, target, { credentials: "include" })
      .then(async (res) => {
        if (!res.ok) {
          answer(null, res.status === 503 ? "messages are not recorded on this daemon" : `Error ${res.status}`);
          return;
        }
        answer((await res.json()) as MessageList, null);
      })
      .catch((e: unknown) => answer(null, e instanceof Error ? e.message : "Request failed"));
    return () => {
      live = false;
    };
  }, [apiBase, peer.peer_id, target, unreadOnly, requestKey]);

  // Older pages loaded for the current request; reset with it.
  const [older, setOlder] = useState<{ key: string; messages: MessageView[]; cursor: string | null } | null>(null);
  // Which list a Load older is running for: a new list starts idle.
  const [loadingOlderKey, setLoadingOlderKey] = useState<string | null>(null);
  const list = result?.list ?? null;
  const error = result?.error ?? null;
  const olderHere = older?.key === result?.key ? older : null;
  const firstIds = new Set((list?.messages ?? []).map((m) => m.message_id));
  const messages = [...(list?.messages ?? []), ...(olderHere?.messages ?? []).filter((m) => !firstIds.has(m.message_id))];
  const nextCursor = olderHere ? olderHere.cursor : (list?.next_cursor ?? null);
  const loadingOlder = loadingOlderKey !== null && loadingOlderKey === result?.key;
  const loadOlder = async () => {
    const key = result?.key;
    if (!nextCursor || !key) return;
    setLoadingOlderKey(key);
    try {
      const params = new URLSearchParams({ peer: peer.peer_id, limit: String(PAGE), cursor: nextCursor });
      if (unreadOnly) params.set("unread", "1");
      const res = await fetchOn(`${apiBase}/messages?${params}`, target, { credentials: "include" });
      if (!res.ok) return;
      const page = (await res.json()) as MessageList;
      // Only for the list it continues: a refresh or filter change since makes it stale.
      if (keyRef.current !== key) return;
      setOlder((prev) => {
        const base = prev?.key === key ? prev.messages : [];
        return { key, messages: [...base, ...page.messages], cursor: page.next_cursor ?? null };
      });
    } finally {
      setLoadingOlderKey((k) => (k === key ? null : k));
    }
  };
  return (
    <div className="min-h-0 flex-1 px-4 py-4 md:overflow-y-auto md:px-6">
      <div className="mb-3 flex items-center gap-3 font-mono text-[11px] text-outline">
        {list && (
          <span>
            delivery: <span className="text-on-surface">{list.delivery}</span>
          </span>
        )}
        <label className="flex cursor-pointer items-center gap-1.5">
          <input type="checkbox" checked={unreadOnly} onChange={(e) => {
              setUnreadOnly(e.target.checked);
              setGeneration((n) => n + 1);
            }} />
          unread only
        </label>
        <button
          type="button"
          onClick={() => setGeneration((n) => n + 1)}
          disabled={loading}
          aria-label="Refresh messages"
          className="ml-auto flex items-center gap-1 hover:text-on-surface disabled:opacity-50"
        >
          <RefreshCw className={cn("h-3.5 w-3.5", loading && "animate-spin")} />
          refresh
        </button>
      </div>
      {error && (
        <div className="mb-2 flex items-center gap-2 font-mono text-xs text-error">
          <AlertCircle className="h-3.5 w-3.5" />
          <span>{error}</span>
        </div>
      )}
      {list && messages.length === 0 && (
        <div className="py-10 font-mono text-xs text-outline">
          &gt; no {unreadOnly ? "unread " : ""}messages for {labelOf(peer) ?? peerLabel(peer)}.
        </div>
      )}
      {!list && loading && <div className="py-10 font-mono text-xs text-outline">&gt; loading…</div>}
      <ul className="flex flex-col gap-1.5">
        {messages.map((m) => (
          <MessageRow key={m.message_id} message={m} peer={peer} apiBase={apiBase} target={target} />
        ))}
      </ul>
      {nextCursor ? (
        <button
          type="button"
          onClick={() => void loadOlder()}
          disabled={loadingOlder}
          className="mt-2 w-full rounded border border-border px-3 py-2 font-mono text-[11px] uppercase tracking-[0.16em] text-outline hover:text-on-surface disabled:opacity-50"
        >
          {loadingOlder ? "loading older messages" : "load older messages"}
        </button>
      ) : (
        list && !("next_cursor" in list) && messages.length === PAGE && (
          <div className="py-2 font-mono text-[10px] text-outline">showing the newest {PAGE}; older messages are not available from this daemon</div>
        )
      )}
    </div>
  );
}

function MessageRow({ message, peer, apiBase, target }: { message: MessageView; peer: Peer; apiBase: string; target?: string }) {
  const [open, setOpen] = useState(false);
  const [body, setBody] = useState<MessageView | null>(null);
  const [error, setError] = useState<string | null>(null);

  const toggle = async () => {
    const next = !open;
    setOpen(next);
    if (!next || body) return;
    setError(null);
    try {
      const params = new URLSearchParams({ peer: peer.peer_id });
      const res = await fetchOn(`${apiBase}/messages/${encodeURIComponent(message.message_id)}?${params}`, target, {
        credentials: "include",
      });
      if (!res.ok) {
        setError(res.status === 404 ? "this message has expired" : `Error ${res.status}`);
        return;
      }
      setBody((await res.json()) as MessageView);
    } catch (e) {
      setError(e instanceof Error ? e.message : "Request failed");
    }
  };

  const unread = message.read_at === null;
  const attachments = body?.attachments ?? message.attachments ?? [];
  return (
    <li className="rounded border border-border-faint bg-surface-container-high">
      <button
        type="button"
        onClick={() => void toggle()}
        aria-expanded={open}
        className="flex w-full items-baseline gap-2 px-3 py-2 text-left font-mono text-xs"
      >
        <span
          aria-label={unread ? "unread" : "read"}
          className={cn("h-1.5 w-1.5 shrink-0 self-center rounded-full", unread ? "bg-primary" : "bg-transparent")}
        />
        <span className="shrink-0 uppercase tracking-[0.12em] text-outline">{message.kind}</span>
        <span className="shrink-0 text-on-surface">@{message.from.replace(/^@/, "")}</span>
        <span className="min-w-0 flex-1 truncate text-outline">{message.preview}</span>
        {(message.attachments?.length ?? 0) > 0 && <Paperclip className="h-3 w-3 shrink-0 text-outline" />}
        <span className="shrink-0 tabular-nums text-outline">{formatTime(message.created_at)}</span>
      </button>
      {open && (
        <div className="border-t border-border-faint px-3 py-2 font-mono text-[12px] leading-5">
          <div className="mb-1 text-[10px] text-outline">
            {message.message_id}
            {message.correlation_id ? ` · ${message.correlation_id}` : ""} · {message.chars} chars
          </div>
          {error && <div className="text-error">{error}</div>}
          {!error && !body && <div className="text-outline">loading…</div>}
          {body && <MessageBody text={body.text ?? ""} className="text-on-surface" />}
          {body && attachments.length > 0 && (
            <ul className="mt-2 text-[11px] text-outline">
              {attachments.map((a, i) => (
                <li key={a.id ?? a.path ?? i} className="flex items-center gap-1">
                  <Paperclip className="h-3 w-3" />
                  {a.filename ?? a.path ?? a.id}
                </li>
              ))}
            </ul>
          )}
        </div>
      )}
    </li>
  );
}
