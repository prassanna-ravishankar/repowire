"use client";

// The human's conversations (#740 step 3), as the app shows them: a "N need
// you" pill and a "Talking to" picker (Every agent first), a Direct | Chatter
// | All zoom, the thread, and a composer that talks to whatever is viewed.
// Everything shown comes from the daemon's projection; nothing is stored here
// but the view (which conversation, which zoom) and the draft.

import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { ChevronDown, CornerDownRight, Forward, HelpCircle, Loader2, MessageSquare, Send, Users, X } from "lucide-react";
import { cn, timeAgo } from "../lib/utils";
import {
  ACTIVITY_TYPES,
  ALL_PEERS,
  ZOOMS,
  fromHuman,
  isCut,
  itemBody,
  sendConversation,
  useConversation,
  useConversations,
  type Anchor,
  type ConvItem,
  type ConversationRow,
  type OpenAsk,
  type Zoom,
} from "../lib/conversation";
import { EmptyState } from "../../ui";
import { answerAsk, type AskAnswer } from "../lib/askAnswers";
import { AskAnswers } from "./AskAnswers";

/** What the Talk view shows. The page keeps it, so it survives tab switches. */
export interface TalkState {
  peer: string;
  zoom: Zoom;
  types: string[];
  /** An item the view is held at (an Inbox jump), until the reader lets go. */
  anchor: Anchor | null;
}

/** An agent an item can be forwarded to. */
export interface ForwardTarget {
  peer_id: string;
  name: string;
}

export const INITIAL_TALK: TalkState = { peer: ALL_PEERS, zoom: "direct", types: [], anchor: null };

/** The Every agent view held at one item: an Inbox item's home. */
export function talkAt(prev: TalkState, id: string): TalkState {
  return { ...prev, peer: ALL_PEERS, anchor: { id, seq: (prev.anchor?.seq ?? 0) + 1 } };
}

export function ConversationView({
  apiBase,
  signal,
  talk,
  onTalk,
  onNeedsYou,
  onMarkRead,
  notice = null,
  agents = [],
}: {
  apiBase: string;
  /** Bumped on every conversation or activity signal from the event stream. */
  signal: number;
  talk: TalkState;
  onTalk: (next: TalkState) => void;
  /** The pill's tap: the Inbox's needs-you list. */
  onNeedsYou: () => void;
  onMarkRead: (id: string) => void;
  /** A quiet line under the header (the orchestrator being offline). */
  notice?: string | null;
  /** Who an item can be forwarded to. */
  agents?: ForwardTarget[];
}) {
  const { peer, zoom, types, anchor } = talk;
  // Any change of view lets go of the anchor.
  const view = useCallback((change: Partial<TalkState>) => onTalk({ ...talk, anchor: null, ...change }), [talk, onTalk]);

  // An explicit Reply on an item, for the conversation it was made in.
  const [reply, setReply] = useState<{ peer: string; item: ConvItem } | null>(null);
  const replyTo = reply && reply.peer === peer ? reply.item : null;
  const setReplyTo = useCallback((item: ConvItem | null) => setReply(item ? { peer, item } : null), [peer]);

  const letGo = useCallback(() => onTalk({ ...talk, anchor: null }), [talk, onTalk]);
  const conv = useConversation(apiBase, peer, zoom, types, signal, anchor, letGo);
  const { rows } = useConversations(apiBase, signal);
  const row = rows.find((r) => r.peer === peer);
  const needsYou = conv.openAsks.length;
  const threadKey = `${peer}|${zoom}|${types.join(",")}|${anchor?.seq ?? ""}`;

  return (
    <div className="flex min-h-0 flex-1 flex-col" data-testid="conversation-view">
      <div className="sticky top-[var(--topbar-offset)] z-10 space-y-2 border-b border-border-faint bg-surface-dim px-4 py-3 md:static md:px-6">
        <div className="flex items-center gap-3">
          {needsYou > 0 && (
            <button
              onClick={onNeedsYou}
              className="inline-flex items-center gap-1.5 rounded-full bg-primary px-3 py-1 font-mono text-[11px] font-bold text-on-primary"
              data-testid="needs-you-pill"
            >
              <HelpCircle className="h-3.5 w-3.5" />
              {needsYou} need{needsYou === 1 ? "s" : ""} you
            </button>
          )}
          <TalkingTo rows={rows} peer={peer} onPick={(next) => view({ peer: next })} />
        </div>
        <ZoomControl zoom={zoom} onZoom={(z) => view({ zoom: z })} />
        {zoom === "all" && <TypeToggles types={types} onTypes={(t) => view({ types: t })} />}
        {notice && (
          <p role="status" data-testid="conversation-notice" className="font-mono text-[11px] text-outline">
            {notice}
          </p>
        )}
      </div>

      <Thread
        key={threadKey}
        apiBase={apiBase}
        items={conv.items}
        peer={peer}
        zoom={zoom}
        loading={conv.loading}
        error={conv.error}
        hasOlder={conv.hasOlder}
        loadingOlder={conv.loadingOlder}
        onLoadOlder={conv.loadOlder}
        centred={conv.centred}
        onLatest={anchor ? letGo : undefined}
        onMarkRead={onMarkRead}
        onReply={setReplyTo}
        agents={agents}
      />

      {zoom !== "all" && (
        <Composer
          key={peer}
          apiBase={apiBase}
          peer={peer}
          peerName={peer === ALL_PEERS ? "Orchestrator" : (row?.display_name ?? peer)}
          openAsk={peer === ALL_PEERS ? null : newestOpenAsk(conv.openAsks, peer)}
          replyTo={replyTo}
          onClearReply={() => setReplyTo(null)}
        />
      )}
    </div>
  );
}

/**
 * The open ask the next send answers: the newest in this view that text can
 * answer (a choice needs one of its options, so it is answered by its chips).
 */
export function newestOpenAsk(asks: OpenAsk[], peer: string): OpenAsk | null {
  const here = (peer === ALL_PEERS ? asks : asks.filter((a) => a.peer === peer)).filter((a) => a.question_kind !== "choice");
  if (here.length === 0) return null;
  return [...here].sort((a, b) => b.created_at.localeCompare(a.created_at))[0];
}

// The picker carries no badge of its own: the pill beside it is the needs-you
// count, as on every surface, and each row inside keeps its two counts.
function TalkingTo({ rows, peer, onPick }: { rows: ConversationRow[]; peer: string; onPick: (peer: string) => void }) {
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!open) return;
    const close = (e: MouseEvent) => {
      if (ref.current && !ref.current.contains(e.target as Node)) setOpen(false);
    };
    const escape = (e: globalThis.KeyboardEvent) => {
      if (e.key === "Escape") setOpen(false);
    };
    document.addEventListener("mousedown", close);
    document.addEventListener("keydown", escape);
    return () => {
      document.removeEventListener("mousedown", close);
      document.removeEventListener("keydown", escape);
    };
  }, [open]);
  const current = rows.find((r) => r.peer === peer);
  const name = peer === ALL_PEERS ? "Every agent" : (current?.display_name ?? peer);
  // Every agent always leads, even before the list loads.
  const list = rows.some((r) => r.peer === ALL_PEERS)
    ? rows
    : [{ peer: ALL_PEERS, display_name: "Every agent", unread_count: 0, open_asks_count: 0 }, ...rows];

  return (
    <div ref={ref} className="relative ml-auto">
      <button
        onClick={() => setOpen((v) => !v)}
        aria-haspopup="listbox"
        aria-expanded={open}
        className="relative flex items-center gap-2 rounded-full border border-border bg-surface-container-low px-3 py-1.5 text-left hover:bg-surface-container-high"
        data-testid="talking-to"
      >
        {peer === ALL_PEERS ? <Users className="h-4 w-4 text-outline" /> : <span className={cn("h-2 w-2 rounded-full", current?.online ? "bg-success" : "bg-outline/50")} />}
        <span className="flex flex-col leading-tight">
          <span className="font-mono text-[9px] uppercase tracking-[0.16em] text-outline">Talking to</span>
          <span className="max-w-[220px] truncate text-sm font-semibold text-on-surface">{name}</span>
        </span>
        <ChevronDown className="h-4 w-4 text-outline" />
      </button>
      {open && (
        <div className="absolute right-0 z-20 mt-2 w-[min(360px,calc(100vw-2rem))] overflow-hidden rounded-lg border border-border bg-surface shadow-lg">
          <ul role="listbox" aria-label="Talking to" className="max-h-[60vh] overflow-y-auto">
            {list.map((r) => (
              <li key={r.peer} role="none">
                <button
                  role="option"
                  aria-selected={r.peer === peer}
                  onClick={() => {
                    onPick(r.peer);
                    setOpen(false);
                  }}
                  className={cn("flex w-full items-center gap-3 px-3 py-2 text-left hover:bg-surface-container-high", r.peer === peer && "bg-surface-container-low")}
                >
                  {r.peer === ALL_PEERS ? <Users className="h-4 w-4 shrink-0 text-outline" /> : <span className={cn("h-2 w-2 shrink-0 rounded-full", r.online ? "bg-success" : "bg-outline/50")} />}
                  <span className="min-w-0 flex-1">
                    <span className={cn("block truncate text-sm text-on-surface", r.unread_count > 0 ? "font-semibold" : "font-normal")}>
                      {r.peer === ALL_PEERS ? "Every agent" : r.display_name}
                    </span>
                    <span className="block truncate font-mono text-[11px] text-outline">
                      {r.peer === ALL_PEERS ? "Everything to and from you, all agents" : (r.description || r.role || (r.last_item_at ? `last ${timeAgo(r.last_item_at)}` : ""))}
                    </span>
                  </span>
                  <Counts asks={r.open_asks_count} unread={r.unread_count} />
                </button>
              </li>
            ))}
          </ul>
          <div className="flex items-center gap-4 border-t border-border-faint px-3 py-2 font-mono text-[10px] text-outline">
            <span className="inline-flex items-center gap-1">
              <span className="inline-flex items-center gap-0.5 rounded-full bg-primary px-1.5 text-on-primary">? 1</span> questions for you
            </span>
            <span className="inline-flex items-center gap-1">
              <span className="rounded-full border border-primary px-1.5 text-primary">1</span> unread
            </span>
          </div>
        </div>
      )}
    </div>
  );
}

function Counts({ asks, unread }: { asks: number; unread: number }) {
  return (
    <span className="flex shrink-0 items-center gap-1 font-mono text-[10px] font-bold">
      {asks > 0 && (
        <span className="rounded-full bg-primary px-1.5 py-0.5 text-on-primary" title={`${asks} question${asks === 1 ? "" : "s"} for you`}>
          ? {asks}
        </span>
      )}
      {unread > 0 && (
        <span className="rounded-full border border-primary px-1.5 py-0.5 text-primary" title={`${unread} unread`}>
          {unread}
        </span>
      )}
    </span>
  );
}

function ZoomControl({ zoom, onZoom }: { zoom: Zoom; onZoom: (zoom: Zoom) => void }) {
  return (
    <div role="radiogroup" aria-label="Zoom" className="grid grid-cols-3 overflow-hidden rounded-md border border-border">
      {ZOOMS.map((z) => (
        <button
          key={z.id}
          role="radio"
          aria-checked={zoom === z.id}
          onClick={() => onZoom(z.id)}
          className={cn(
            "h-8 font-mono text-[11px] font-bold uppercase tracking-[0.12em] transition-colors",
            zoom === z.id ? "bg-surface-container-high text-on-surface" : "text-outline hover:bg-surface-container-high hover:text-on-surface",
          )}
        >
          {z.label}
        </button>
      ))}
    </div>
  );
}

function TypeToggles({ types, onTypes }: { types: string[]; onTypes: (types: string[]) => void }) {
  const toggle = (id: string) => onTypes(types.includes(id) ? types.filter((t) => t !== id) : [...types, id]);
  return (
    <div className="flex flex-wrap gap-1.5" role="group" aria-label="Show only">
      {ACTIVITY_TYPES.map((t) => (
        <button
          key={t.id}
          aria-pressed={types.includes(t.id)}
          onClick={() => toggle(t.id)}
          className={cn(
            "rounded-full border px-2.5 py-0.5 font-mono text-[10px] uppercase tracking-[0.1em]",
            types.includes(t.id) ? "border-primary bg-primary/10 text-primary" : "border-border text-outline hover:text-on-surface",
          )}
        >
          {t.label}
        </button>
      ))}
    </div>
  );
}

function Thread({
  apiBase,
  items,
  peer,
  zoom,
  loading,
  error,
  hasOlder,
  loadingOlder,
  onLoadOlder,
  centred,
  onLatest,
  onMarkRead,
  onReply,
  agents,
}: {
  apiBase: string;
  items: ConvItem[];
  peer: string;
  zoom: Zoom;
  loading: boolean;
  error: string | null;
  hasOlder: boolean;
  loadingOlder: boolean;
  onLoadOlder: () => Promise<void>;
  centred: Anchor | null;
  /** Held at an anchor: let go and follow the newest items. */
  onLatest?: () => void;
  onMarkRead: (id: string) => void;
  onReply: (item: ConvItem) => void;
  agents: ForwardTarget[];
}) {
  const scroller = useRef<HTMLDivElement>(null);
  // Held at an anchor, the thread never jumps to the bottom on its own.
  const pinned = useRef(!onLatest);
  const centredSeq = useRef<number | null>(null);

  // Follow the newest item while the reader is at the bottom; a jump centres
  // its item once (an item folded into another row is not looked for again).
  useLayoutEffect(() => {
    const el = scroller.current;
    if (!el) return;
    if (centred && centredSeq.current !== centred.seq) {
      centredSeq.current = centred.seq;
      const target = el.querySelector<HTMLElement>(`[data-item-id="${CSS.escape(centred.id)}"]`);
      target?.scrollIntoView?.({ block: "center" });
      pinned.current = false;
      return;
    }
    if (pinned.current) el.scrollTop = el.scrollHeight;
  }, [items, centred]);

  // Reading on any surface clears it everywhere: an item is read once it has
  // been on screen in a tab in front, never just for being loaded.
  const seen = useRef(new Set<string>());
  const markSeen = useCallback(
    (id: string) => {
      if (seen.current.has(id)) return;
      seen.current.add(id);
      onMarkRead(id);
    },
    [onMarkRead],
  );

  const onScroll = () => {
    const el = scroller.current;
    if (!el) return;
    pinned.current = el.scrollHeight - el.scrollTop - el.clientHeight < 48;
  };

  if (error && items.length === 0) {
    return (
      <div className="flex-1">
        <EmptyState icon={<X className="h-5 w-5" />} title="conversation unavailable">{error}</EmptyState>
      </div>
    );
  }
  if (loading && items.length === 0) {
    return (
      <div className="flex-1">
        <EmptyState icon={<Loader2 className="h-5 w-5 animate-spin" />} title="loading">reading the conversation</EmptyState>
      </div>
    );
  }
  if (items.length === 0) {
    return (
      <div className="flex-1">
        <EmptyState icon={<MessageSquare className="h-5 w-5" />} title="nothing here yet">
          {zoom === "direct" ? "asks, answers and messages with you land here" : "nothing at this zoom yet"}
        </EmptyState>
      </div>
    );
  }
  return (
    <div ref={scroller} onScroll={onScroll} className="min-h-0 flex-1 overflow-y-auto px-4 py-3 md:px-6" data-testid="conversation-thread">
      {hasOlder && (
        <div className="mb-3 flex justify-center">
          <button
            onClick={() => void onLoadOlder()}
            disabled={loadingOlder}
            className="rounded border border-border px-3 py-1 font-mono text-[10px] uppercase tracking-[0.16em] text-outline hover:text-on-surface disabled:opacity-50"
          >
            {loadingOlder ? "loading" : "load older"}
          </button>
        </div>
      )}
      <ol className="space-y-2" aria-label="Conversation">
        {items.map((item) => (
          <SeenItem
            key={item.id}
            id={item.id}
            onSeen={item.unread && item.source === "inbox" && !fromHuman(item) ? markSeen : undefined}
            className={cn(centred?.id === item.id && "rounded ring-2 ring-primary/50")}
          >
            {item.kind === "activity" ? (
              <ActivityRow item={item} showPeer={peer === ALL_PEERS} />
            ) : (
              <MessageRow item={item} apiBase={apiBase} showPeer={peer === ALL_PEERS} onReply={zoom === "all" ? undefined : onReply} agents={zoom === "all" ? [] : agents} />
            )}
          </SeenItem>
        ))}
      </ol>
      {onLatest && (
        <div className="sticky bottom-2 mt-3 flex justify-center">
          <button
            onClick={onLatest}
            className="rounded-full border border-border bg-surface px-3 py-1 font-mono text-[10px] uppercase tracking-[0.16em] text-outline shadow hover:text-on-surface"
          >
            jump to latest
          </button>
        </div>
      )}
    </div>
  );
}

/**
 * A thread row that reports, once, when at least half of it has been on
 * screen while the tab was in front. Without IntersectionObserver nothing is
 * reported: an item is never marked read unseen.
 */
function SeenItem({ id, onSeen, className, children }: { id: string; onSeen?: (id: string) => void; className?: string; children: ReactNode }) {
  const ref = useRef<HTMLLIElement>(null);
  useEffect(() => {
    const el = ref.current;
    if (!el || !onSeen || typeof IntersectionObserver === "undefined") return;
    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting) && document.visibilityState === "visible") {
          onSeen(id);
          observer.disconnect();
        }
      },
      { threshold: 0.5 },
    );
    observer.observe(el);
    return () => observer.disconnect();
  }, [id, onSeen]);
  return (
    <li ref={ref} data-item-id={id} className={className}>
      {children}
    </li>
  );
}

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

function partyName(party?: { name: string; role?: string }): string {
  if (!party) return "";
  if (party.role === "human") return "You";
  return party.name ? `@${party.name}` : "";
}

/** "@a → @b", either side left out when unnamed. */
function parties(item: ConvItem): string {
  const from = partyName(item.from);
  const to = partyName(item.to);
  return from && to ? `${from} → ${to}` : from || to;
}

/** The conversation, named only when no party already names it. */
function homeLabel(item: ConvItem): string | null {
  if (!item.peer_name || item.from?.name === item.peer_name || item.to?.name === item.peer_name) return null;
  return `in @${item.peer_name}`;
}

function MessageRow({
  item,
  apiBase,
  showPeer,
  onReply,
  agents,
}: {
  item: ConvItem;
  apiBase: string;
  showPeer: boolean;
  onReply?: (item: ConvItem) => void;
  agents: ForwardTarget[];
}) {
  const [forwarding, setForwarding] = useState(false);
  const mine = fromHuman(item);
  const [body, setBody] = useState<string | null>(null);
  const [expanding, setExpanding] = useState(false);
  const expand = async () => {
    setExpanding(true);
    setBody((await itemBody(apiBase, item)) ?? item.excerpt);
    setExpanding(false);
  };
  // Answered here: the chips go at once, before the thread reloads.
  const [answering, setAnswering] = useState(false);
  const [answered, setAnswered] = useState(false);
  const [answerError, setAnswerError] = useState<string | null>(null);
  const state = answered ? "answered" : (item.resolution?.state ?? item.state);
  const label = state && state !== "delivered" ? (mine && state === "open" ? "waiting for a reply" : STATE_LABEL[state] ?? state) : null;
  // An open ask to the human, answerable here (never at All, which is read-only).
  const openAsk = Boolean(onReply) && !mine && item.kind === "ask" && state === "open" && item.source === "inbox";
  const answer = async (a: AskAnswer) => {
    setAnswering(true);
    setAnswerError(null);
    const result = await answerAsk(apiBase, item, a);
    setAnswering(false);
    if (result.error) setAnswerError(result.error);
    else setAnswered(true);
  };
  return (
    <div className={cn("flex", mine ? "justify-end" : "justify-start")}>
      <div
        className={cn(
          "max-w-[85%] rounded-lg border px-3 py-2",
          mine ? "border-primary/30 bg-primary/10" : "border-border-faint bg-surface-container-low",
          item.kind === "ask" && state === "open" && "border-warning/50",
        )}
      >
        <div className="mb-1 flex flex-wrap items-center gap-2 font-mono text-[10px] text-outline">
          <span className={cn("font-semibold", item.unread ? "text-on-surface" : "text-outline")}>{partyName(item.from)}</span>
          {mine && item.to && <span>→ {partyName(item.to)}</span>}
          {showPeer && homeLabel(item) && <span>{homeLabel(item)}</span>}
          {item.kind === "ask" && <span className="rounded border border-warning/40 px-1 uppercase text-warning">ask</span>}
          {item.kind === "notice" && <span className="rounded border border-border px-1 uppercase">notice</span>}
          {label && <span className="uppercase">{label}</span>}
          {item.surface && <span>via {item.surface}</span>}
          <span className="ml-auto" title={item.created_at}>{timeAgo(item.created_at)}</span>
        </div>
        <p className="whitespace-pre-wrap break-words text-sm text-on-surface [overflow-wrap:anywhere]">{body ?? item.excerpt}</p>
        {body === null && isCut(item) && (
          <button onClick={() => void expand()} disabled={expanding} className="mt-1 block font-mono text-[10px] uppercase tracking-[0.12em] text-primary hover:underline">
            {expanding ? "loading" : "show all"}
          </button>
        )}
        {item.answer && (
          <div className="mt-2 border-l-2 border-success/50 pl-2 text-sm text-on-surface">
            <span className="font-mono text-[10px] text-outline">You{item.answer.surface ? ` via ${item.answer.surface}` : ""}: </span>
            {answerText(item)}
          </div>
        )}
        {resolutionText(item) && (
          <p className="mt-1 font-mono text-[10px] text-outline">
            {resolutionText(item)}
            {item.resolution?.reason ? `: ${item.resolution.reason}` : ""}
          </p>
        )}
        {openAsk && (
          <AskAnswers
            className="mt-2"
            ask={{ approval: item.question_scope === "tool_permission", options: item.options ?? [] }}
            pending={answering}
            onAnswer={(a) => void answer(a)}
          />
        )}
        {answerError && (
          <p role="status" className="mt-1 font-mono text-[10px] text-danger">
            {answerError}
          </p>
        )}
        <div className="flex gap-3">
          {/* An open choice is answered by its chips; text can't answer it. */}
          {onReply && !mine && !(openAsk && item.question_kind === "choice") && (
            <button onClick={() => onReply(item)} aria-label={`Reply to ${partyName(item.from) || "this"}: ${item.excerpt.slice(0, 40)}`} className="mt-1 inline-flex items-center gap-1 font-mono text-[10px] uppercase tracking-[0.12em] text-outline hover:text-on-surface">
              <CornerDownRight className="h-3 w-3" /> reply
            </button>
          )}
          {agents.length > 0 && !forwarding && (
            <button onClick={() => setForwarding(true)} aria-label={`Forward: ${item.excerpt.slice(0, 40)}`} className="mt-1 inline-flex items-center gap-1 font-mono text-[10px] uppercase tracking-[0.12em] text-outline hover:text-on-surface">
              <Forward className="h-3 w-3" /> forward
            </button>
          )}
        </div>
        {forwarding && <ForwardPanel item={item} apiBase={apiBase} agents={agents} onDone={() => setForwarding(false)} />}
      </div>
    </div>
  );
}

/**
 * Forward, as in email: pick an agent and add a note. An open ask you hold is
 * handed to them (its answer still goes to whoever asked, and you get a
 * copy); anything else is sent on, quoted, as a new message.
 */
function ForwardPanel({ item, apiBase, agents, onDone }: { item: ConvItem; apiBase: string; agents: ForwardTarget[]; onDone: () => void }) {
  const others = agents.filter((a) => a.peer_id !== item.peer);
  const [to, setTo] = useState(others[0]?.peer_id ?? agents[0]?.peer_id ?? "");
  const [note, setNote] = useState("");
  const [sending, setSending] = useState(false);
  const [status, setStatus] = useState<{ ok: boolean; message: string } | null>(null);
  // Once forwarded, the panel is spent: a second click would send it again.
  const done = status?.ok === true;
  const close = useRef(onDone);
  useEffect(() => {
    close.current = onDone;
  }, [onDone]);
  useEffect(() => {
    if (!done) return;
    const timer = window.setTimeout(() => close.current(), 1200);
    return () => window.clearTimeout(timer);
  }, [done]);
  const send = async () => {
    if (!to || sending || done) return;
    setSending(true);
    setStatus(null);
    const result = await sendConversation(apiBase, { text: note.trim(), to, forward: item.id });
    setSending(false);
    if (!result.ok) {
      setStatus({ ok: false, message: result.error ?? "forward failed" });
      return;
    }
    const name = agents.find((a) => a.peer_id === to)?.name ?? to;
    setStatus({ ok: true, message: result.forwarded === "delegated" ? `handed to @${name}; you'll get a copy of the answer` : `forwarded to @${name}` });
  };
  return (
    <div role="group" aria-label="Forward" className="mt-2 space-y-2 rounded border border-border-faint bg-surface p-2">
      <label className="flex items-center gap-2 font-mono text-[11px] text-outline">
        to
        <select value={to} onChange={(e) => setTo(e.target.value)} aria-label="Forward to" className="min-w-0 flex-1 rounded border border-border bg-surface px-2 py-1 text-sm text-on-surface">
          {agents.map((a) => (
            <option key={a.peer_id} value={a.peer_id}>
              @{a.name}
            </option>
          ))}
        </select>
      </label>
      <textarea
        value={note}
        onChange={(e) => setNote(e.target.value)}
        rows={2}
        placeholder="Add a note (optional)"
        aria-label="Forward note"
        className="w-full resize-y rounded border border-border bg-surface px-2 py-1 text-sm text-on-surface placeholder:text-outline focus:border-primary focus:outline-none"
      />
      <div className="flex items-center gap-2">
        <button onClick={() => void send()} disabled={!to || sending || done} className="rounded bg-primary px-3 py-1 text-xs font-semibold text-on-primary disabled:opacity-40">
          {sending ? "Forwarding…" : "Forward"}
        </button>
        <button onClick={onDone} className="text-xs text-outline hover:text-on-surface">
          Cancel
        </button>
        {status && (
          <span role="status" className={cn("text-xs", status.ok ? "text-outline" : "text-danger")}>
            {status.message}
          </span>
        )}
      </div>
    </div>
  );
}

/** How the human answered an ask, in a word or their own. */
function answerText(item: ConvItem): string {
  const a = item.answer;
  if (!a) return "";
  if (a.text) return a.text;
  if (a.option_id) return item.options?.find((o) => o.id === a.option_id)?.title ?? a.option_id;
  return "acknowledged";
}

/** How an item closed, when that needs saying. */
function resolutionText(item: ConvItem): string {
  const r = item.resolution;
  if (!r) return "";
  // An answer is its own label; it is named only when someone else (a
  // delegate) answered for the agent it went to.
  if (r.state === "answered") return r.by && r.by !== item.to?.peer_id && r.by_name ? `Answered by @${r.by_name}` : "";
  const verb = { withdrawn: "Withdrawn", resolved: "Resolved", declined: "Declined", expired: "Expired", closed: "Closed", lost: "Lost" }[r.state] ?? "Closed";
  if (r.by === "daemon") return verb;
  if (r.by === "operator") return `${verb} by the operator`;
  if (r.by_name === "human") return `${verb} by you`;
  return r.by_name ? `${verb} by @${r.by_name}` : verb;
}

function ActivityRow({ item, showPeer }: { item: ConvItem; showPeer: boolean }) {
  return (
    <div className="flex items-baseline gap-2 border-l border-border-faint pl-3 font-mono text-[11px] text-outline">
      <span className="shrink-0 uppercase tracking-[0.1em]">{item.type}</span>
      {parties(item) && <span className="shrink-0">{parties(item)}</span>}
      {showPeer && homeLabel(item) && <span className="shrink-0">{homeLabel(item)}</span>}
      <span className="min-w-0 flex-1 truncate text-on-surface-variant">{item.excerpt}</span>
      <span className="shrink-0" title={item.created_at}>{timeAgo(item.created_at)}</span>
    </div>
  );
}

function Composer({
  apiBase,
  peer,
  peerName,
  openAsk,
  replyTo,
  onClearReply,
}: {
  apiBase: string;
  peer: string;
  peerName: string;
  openAsk: OpenAsk | null;
  replyTo: ConvItem | null;
  onClearReply: () => void;
}) {
  const [text, setText] = useState("");
  const [sending, setSending] = useState(false);
  const [status, setStatus] = useState<{ ok: boolean; message: string } | null>(null);
  // The open ask the next send answers, until the human dismisses it. The
  // target is fixed when they start typing: an ask that arrives meanwhile
  // never takes their words. undefined: not typing yet, the chip follows.
  const [dismissed, setDismissed] = useState<string | null>(null);
  const [locked, setLocked] = useState<{ id: string; label: string } | null | undefined>(undefined);
  const chipAsk = openAsk && dismissed !== openAsk.id ? { id: openAsk.id, label: openAsk.excerpt } : null;
  const auto = locked === undefined ? chipAsk : locked;
  const target = useMemo(() => {
    if (replyTo) return { id: replyTo.id, label: replyTo.excerpt, explicit: true };
    if (auto) return { ...auto, explicit: false };
    return null;
  }, [replyTo, auto]);

  const edit = (value: string) => {
    // An explicit Reply is the target; dismissing it then sends a new message.
    if (!text && value) setLocked(replyTo ? null : chipAsk);
    if (!value) setLocked(undefined);
    setText(value);
  };
  const dismiss = () => {
    if (target?.explicit) {
      onClearReply();
      return;
    }
    if (target) setDismissed(target.id);
    if (locked !== undefined) setLocked(null);
  };

  const send = async () => {
    const body = text.trim();
    if (!body || sending) return;
    setSending(true);
    setStatus(null);
    // A reply goes to its item's own peer: to is left out.
    const result = await sendConversation(apiBase, {
      text: body,
      to: target || peer === ALL_PEERS ? undefined : peer,
      in_reply_to: target?.id,
    });
    setSending(false);
    if (!result.ok) {
      setStatus({ ok: false, message: result.error ?? "send failed" });
      return;
    }
    setText("");
    setLocked(undefined);
    onClearReply();
    setStatus({ ok: true, message: result.answered ? "answered" : "sent" });
  };

  const onKey = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault();
      void send();
    }
  };

  return (
    <div className="border-t border-border-faint bg-surface-dim px-4 py-3 md:px-6">
      {target && (
        <div className="mb-2 flex items-center gap-2 rounded border border-border-faint bg-surface-container-low px-2 py-1 font-mono text-[11px] text-outline" data-testid="replying-to">
          <CornerDownRight className="h-3.5 w-3.5 shrink-0" />
          <span className="shrink-0">Replying to</span>
          <span className="min-w-0 flex-1 truncate text-on-surface">{target.label}</span>
          <button
            aria-label="Send as a new message instead"
            onClick={dismiss}
            className="shrink-0 hover:text-on-surface"
          >
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
      )}
      <div className="flex items-end gap-2">
        <textarea
          value={text}
          onChange={(e) => edit(e.target.value)}
          onKeyDown={onKey}
          rows={1}
          placeholder={`Message ${peerName}`}
          aria-label={`Message ${peerName}`}
          className="max-h-40 min-h-[38px] flex-1 resize-y rounded-md border border-border bg-surface px-3 py-2 text-sm text-on-surface placeholder:text-outline focus:border-primary focus:outline-none"
        />
        <button
          onClick={() => void send()}
          disabled={sending || !text.trim()}
          aria-label="Send"
          className="inline-flex h-[38px] items-center justify-center rounded-md bg-primary px-3 text-on-primary disabled:opacity-40"
        >
          {sending ? <Loader2 className="h-4 w-4 animate-spin" /> : <Send className="h-4 w-4" />}
        </button>
      </div>
      {status && (
        <p role="status" className={cn("mt-1 font-mono text-[11px]", status.ok ? "text-outline" : "text-danger")}>
          {status.message}
        </p>
      )}
    </div>
  );
}
