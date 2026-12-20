"use client";

// Chat: the human talks to one agent at a time, the orchestrator by default,
// in its Direct conversation (asks, answers and messages with the human).
// Questions and approvals are answered inline. The switcher carries each
// agent's needs-you and unread counts, as the daemon reports them (the same
// numbers iOS shows). Nothing is stored here but the draft.

import { useCallback, useEffect, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { ChevronDown, Loader2, MessageSquare, Search, X } from "lucide-react";
import { ViewSwitch } from "./ViewSwitch";
import { cn, newerFirst, timeAgo } from "../lib/utils";
import { fromHuman, HOME_OFFLINE, useConversation, useEarlierAsks, type AgentTurn, type ConvItem, type ConversationRow } from "../lib/conversation";
import { sendAddress } from "../lib/machines";
import { useHandleOf, useNameOf, type Party } from "../lib/names";
import { useSticky } from "../lib/sticky";
import { Dot, EmptyState } from "../../ui";
import { JumpToEnd } from "./JumpToEnd";
import { isMac } from "./CommandPalette";
import { useOutbox, useRecipientQueue, type RecipientQueue } from "./Outbox";
import { MessageRow } from "./MessageRow";
import { Composer, newestOpenAsk } from "./Composer";
import { peerTone } from "./AgentView";
import type { Peer } from "../types";

/** The conversation of every agent, in /conversations: it carries the totals. */
const EVERY = "*";

/** A switcher row: the agent's conversation row, and its live peer if listed. */
export interface ChatAgent {
  peer: string;
  row?: ConversationRow;
  live?: Peer;
}

/** Roster order: working, awaiting input, online, busy, offline; most recently seen first; then by name. */
function rosterRank(peer?: Peer): number {
  if (!peer || peer.status === "offline") return 4;
  if (peer.turn_state === "working") return 0;
  if (peer.turn_state === "awaiting_input") return 1;
  return peer.status === "busy" ? 3 : 2;
}

function displayName(agent: ChatAgent): string {
  return agent.row?.label || agent.row?.display_name || agent.live?.label || agent.live?.display_name || agent.live?.name || agent.peer;
}

function isOrchestrator(agent: ChatAgent): boolean {
  return (agent.row?.role ?? agent.live?.role) === "orchestrator";
}

/**
 * Who the human can talk to, as iOS lists them: each conversation row and each
 * live agent without one yet; by needs-you, then unread, the orchestrator
 * first, then roster order.
 */
export function chatAgents(rows: ConversationRow[], peers: Peer[]): ChatAgent[] {
  const byId = new Map(peers.map((p) => [p.peer_id, p]));
  const out: ChatAgent[] = rows.filter((r) => r.peer !== EVERY && r.role !== "human" && r.role !== "service").map((row) => ({ peer: row.peer, row, live: byId.get(row.peer) }));
  const listed = new Set(out.map((a) => a.peer));
  for (const p of peers) {
    if (listed.has(p.peer_id) || p.role === "human" || p.role === "service" || p.addressable === false || p.status === "offline") continue;
    out.push({ peer: p.peer_id, live: p });
  }
  const asks = (a: ChatAgent) => a.row?.open_asks_count ?? 0;
  const unread = (a: ChatAgent) => a.row?.unread_count ?? 0;
  const seen = (a: ChatAgent) => a.live?.last_seen ?? a.row?.last_item_at ?? "";
  return out.sort(
    (a, b) =>
      asks(b) - asks(a) ||
      unread(b) - unread(a) ||
      Number(isOrchestrator(b)) - Number(isOrchestrator(a)) ||
      rosterRank(a.live) - rosterRank(b.live) ||
      newerFirst(seen(a), seen(b)) ||
      displayName(a).localeCompare(displayName(b)),
  );
}

/**
 * The agent Chat opens on: an orchestrator, the likeliest first; else the
 * first in roster order (never by counts, which move). The page latches it.
 */
export function defaultAgent(agents: ChatAgent[]): string | null {
  const byRoster = (a: ChatAgent, b: ChatAgent) => rosterRank(a.live) - rosterRank(b.live) || newerFirst(a.live?.last_seen, b.live?.last_seen) || displayName(a).localeCompare(displayName(b));
  const orchestrators = agents.filter(isOrchestrator).sort(byRoster);
  return orchestrators[0]?.peer ?? [...agents].sort(byRoster)[0]?.peer ?? null;
}

/** Needs-you and unread across every agent: the daemon's "*" row, else the sum. */
export function totals(rows: ConversationRow[]): { asks: number; unread: number } {
  const every = rows.find((r) => r.peer === EVERY);
  if (every) return { asks: every.open_asks_count, unread: every.unread_count };
  return rows.reduce((t, r) => ({ asks: t.asks + r.open_asks_count, unread: t.unread + r.unread_count }), { asks: 0, unread: 0 });
}

function rowParty(agent: ChatAgent | undefined, peer: string): Party {
  const row = agent?.row;
  if (row?.remote) return { name: row.display_name, label: row.label, remote: row.remote };
  return { name: row?.display_name ?? agent?.live?.display_name, label: row?.label ?? agent?.live?.label, peer_id: peer };
}

export function ChatView({
  apiBase,
  signal,
  agents,
  rows,
  peer,
  onPeer,
  onMarkRead,
  onOpenAgent,
  notice = null,
  scopeKey = apiBase,
  switcherSignal = 0,
}: {
  apiBase: string;
  /** Bumped on every conversation signal from the event stream. */
  signal: number;
  agents: ChatAgent[];
  rows: ConversationRow[];
  /** The agent talked to; null until one is known. */
  peer: string | null;
  onPeer: (peer: string) => void;
  onMarkRead: (id: string) => void;
  /** Open the agent's work (the Agent view). */
  onOpenAgent?: (peer: string, at?: AgentTurn) => void;
  notice?: string | null;
  /** What the conversation is read in (the machines); null until known, and nothing is read. */
  scopeKey?: string | null;
  /** Bumped to open the switcher from elsewhere (a shortcut). */
  switcherSignal?: number;
}) {
  const current = agents.find((a) => a.peer === peer);
  const remote = current?.row?.remote;
  const queue = useRecipientQueue(apiBase, scopeKey, remote?.peer_id ?? peer, remote?.machine ?? current?.live?.readOn);
  const all = totals(rows);
  // What waits in the other agents: their asks, else (nothing needing you) their unread.
  const elsewhere = {
    asks: Math.max(0, all.asks - (current?.row?.open_asks_count ?? 0)),
    unread: Math.max(0, all.unread - (current?.row?.unread_count ?? 0)),
  };

  return (
    <div className="flex min-h-0 flex-1 flex-col" data-testid="chat-view">
      <header className="flex items-center gap-3 border-b border-border-faint bg-page px-4 py-2.5 md:px-6">
        <Switcher agents={agents} peer={peer} onPick={onPeer} openSignal={switcherSignal} elsewhere={elsewhere} />
        {peer && current?.live && onOpenAgent && <ViewSwitch view="simplified" onChange={() => onOpenAgent(peer)} className="ml-auto" />}
      </header>
      {notice && (
        <p role="status" data-testid="conversation-notice" className="border-b border-border-faint bg-warning-soft px-4 py-1.5 font-mono text-[11px] text-warning md:px-6">
          {notice}
        </p>
      )}
      {scopeKey === null ? (
        <div className="flex-1">
          <EmptyState icon={<Loader2 className="h-5 w-5 animate-spin" />} title="Loading">Reading the conversation</EmptyState>
        </div>
      ) : peer ? (
        <Conversation key={queue.key} queue={queue} apiBase={apiBase} peer={peer} agent={current} signal={signal} onMarkRead={onMarkRead} scopeKey={scopeKey} onOpenTurn={current?.live && onOpenAgent ? (turn) => onOpenAgent(peer, turn) : undefined} />
      ) : (
        <div className="flex-1">
          <EmptyState icon={<MessageSquare className="h-5 w-5" />} title="No agents yet">
            Start one with repowire spawn, or run an orchestrator.
          </EmptyState>
        </div>
      )}
    </div>
  );
}

function Conversation({ queue, apiBase, peer, agent, signal, onMarkRead, scopeKey, onOpenTurn }: { queue: RecipientQueue; apiBase: string; peer: string; agent?: ChatAgent; signal: number; onMarkRead: (id: string) => void; scopeKey: string; onOpenTurn?: (turn: AgentTurn) => void }) {
  const nameOf = useNameOf();
  const handleOf = useHandleOf();
  const conv = useConversation(apiBase, peer, signal + queue.revision, scopeKey);
  const outbox = useOutbox(apiBase, queue, conv.items);
  const earlier = useEarlierAsks(apiBase, peer, conv.openAsks, conv.items, scopeKey);
  const [replyTo, setReplyTo] = useState<ConvItem | null>(null);

  const party = rowParty(agent, peer);
  return (
    <>
      <Thread apiBase={apiBase} items={conv.items} loading={conv.loading} error={conv.error} hasOlder={conv.hasOlder} loadingOlder={conv.loadingOlder} onLoadOlder={conv.loadOlder} onMarkRead={onMarkRead} onReply={setReplyTo} onOpenTurn={onOpenTurn} bubbles={outbox.bubbles} />
      {earlier.length > 0 && <EarlierAsks items={earlier} apiBase={apiBase} onReply={setReplyTo} />}
      <Composer
        peer={peer}
        to={agent?.row ? sendAddress(agent.row.peer, { remote: agent.row.remote }) : agent?.live ? sendAddress(peer, { address: agent.live.address }) : peer}
        peerName={nameOf(party)}
        peerHandle={handleOf(party)}
        openAsk={newestOpenAsk(conv.openAsks, peer)}
        replyTo={replyTo}
        onClearReply={() => setReplyTo(null)}
        outbox={outbox}
      />
    </>
  );
}

/**
 * Open asks older than the loaded page, whole and answerable, above the
 * composer, as on the app. One leaves once the page holds it or it closes.
 */
function EarlierAsks({ items, apiBase, onReply }: { items: ConvItem[]; apiBase: string; onReply: (item: ConvItem) => void }) {
  const [open, setOpen] = useState(true);
  return (
    <section aria-label="Earlier questions" data-testid="earlier-asks" className="border-t border-border-faint bg-page px-4 pt-2 md:px-6">
      <div className="mx-auto max-w-3xl">
        <button onClick={() => setOpen((v) => !v)} aria-expanded={open} className="flex items-center gap-1 font-mono text-[10px] font-semibold uppercase tracking-[0.14em] text-warning hover:text-fg">
          <ChevronDown className={cn("h-3 w-3 transition-transform", !open && "-rotate-90")} />
          {items.length === 1 ? "Earlier question" : `${items.length} earlier questions`}
        </button>
        {open && (
          <ol className="mt-1.5 max-h-[40vh] space-y-1.5 overflow-y-auto pb-1">
            {items.map((item) => (
              <li key={item.id}>
                <MessageRow item={item} apiBase={apiBase} onReply={onReply} />
              </li>
            ))}
          </ol>
        )}
      </div>
    </section>
  );
}


/**
 * Who the human talks to. Opens on click or the `t` key (and the page's
 * shortcut); filters as you type; arrows and Enter pick.
 */
function Switcher({ agents, peer, onPick, openSignal, elsewhere }: { agents: ChatAgent[]; peer: string | null; onPick: (peer: string) => void; openSignal: number; elsewhere: { asks: number; unread: number } }) {
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const [cursor, setCursor] = useState(0);
  const ref = useRef<HTMLDivElement>(null);
  const input = useRef<HTMLInputElement>(null);
  const current = agents.find((a) => a.peer === peer);
  const shown = useMemo(() => {
    const q = query.trim().toLowerCase();
    return q ? agents.filter((a) => displayName(a).toLowerCase().includes(q) || (a.row?.description ?? a.live?.description ?? "").toLowerCase().includes(q)) : agents;
  }, [agents, query]);

  const show = useCallback(() => {
    setQuery("");
    setCursor(0);
    setOpen(true);
  }, []);
  const lastSignal = useRef(openSignal);
  useEffect(() => {
    if (openSignal !== lastSignal.current) {
      lastSignal.current = openSignal;
      show();
    }
  }, [openSignal, show]);
  useEffect(() => {
    if (open) input.current?.focus();
  }, [open]);
  useEffect(() => {
    if (!open) return;
    const close = (e: MouseEvent) => {
      if (ref.current && !ref.current.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener("mousedown", close);
    return () => document.removeEventListener("mousedown", close);
  }, [open]);

  const pick = (agent?: ChatAgent) => {
    if (agent) onPick(agent.peer);
    setOpen(false);
  };
  const onKey = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === "ArrowDown") {
      e.preventDefault();
      setCursor((c) => Math.min(shown.length - 1, c + 1));
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      setCursor((c) => Math.max(0, c - 1));
    } else if (e.key === "Enter") {
      e.preventDefault();
      pick(shown[cursor]);
    } else if (e.key === "Escape") {
      e.preventDefault();
      setOpen(false);
    }
  };

  return (
    <div ref={ref} className="relative min-w-0">
      <button
        onClick={() => (open ? setOpen(false) : show())}
        aria-haspopup="listbox"
        aria-expanded={open}
        title={`Switch agent (T, ${isMac() ? "⌘." : "Ctrl+."})`}
        data-testid="talking-to"
        className="flex min-w-0 items-center gap-2 rounded-md px-1.5 py-1 text-left hover:bg-raised"
      >
        {current?.live ? <Dot tone={peerTone(current.live)} /> : <Dot tone="neutral" />}
        <span className="truncate text-[15px] font-semibold text-fg">{current ? displayName(current) : "Pick an agent"}</span>
        <ChevronDown className="h-4 w-4 shrink-0 text-fg-subtle" />
        {elsewhere.asks > 0 ? (
          <span className="shrink-0 rounded-full bg-warning px-2 py-0.5 font-mono text-[10px] font-bold text-on-warning" data-testid="needs-you-elsewhere">
            {elsewhere.asks} need{elsewhere.asks === 1 ? "s" : ""} you elsewhere
          </span>
        ) : elsewhere.unread > 0 ? (
          <span className="shrink-0 rounded-full border border-accent/40 px-2 py-0.5 font-mono text-[10px] font-bold text-accent" data-testid="unread-elsewhere">
            {elsewhere.unread} unread elsewhere
          </span>
        ) : null}
      </button>
      {open && (
        <div className="absolute left-0 z-30 mt-1.5 w-[min(420px,calc(100vw-2rem))] overflow-hidden rounded-lg border border-border bg-overlay shadow-lg">
          <div className="flex items-center gap-2 border-b border-border-faint px-3 py-2">
            <Search className="h-3.5 w-3.5 text-fg-subtle" />
            <input
              ref={input}
              value={query}
              onChange={(e) => {
                setQuery(e.target.value);
                setCursor(0);
              }}
              onKeyDown={onKey}
              placeholder="Talk to…"
              aria-label="Find an agent"
              className="min-w-0 flex-1 bg-transparent text-sm text-fg placeholder:text-fg-subtle focus:outline-none"
            />
          </div>
          <ul role="listbox" aria-label="Agents" className="max-h-[60vh] overflow-y-auto py-1">
            {shown.map((agent, index) => (
              <li key={agent.peer} role="none">
                <button
                  role="option"
                  aria-selected={agent.peer === peer}
                  onMouseEnter={() => setCursor(index)}
                  onClick={() => pick(agent)}
                  className={cn("flex w-full items-center gap-2.5 px-3 py-1.5 text-left", index === cursor ? "bg-accent/10" : "", agent.peer === peer && "font-semibold")}
                >
                  {agent.live ? <Dot tone={peerTone(agent.live)} /> : <Dot tone="neutral" />}
                  <span className="min-w-0 flex-1">
                    <span className={cn("block truncate text-[13px] text-fg", (agent.row?.unread_count ?? 0) > 0 && "font-semibold")}>{displayName(agent)}</span>
                    <span className="block truncate font-mono text-[10px] text-fg-subtle">
                      {[isOrchestrator(agent) ? "orchestrator" : null, agent.row?.description || agent.live?.description].filter(Boolean).join(" · ") || (agent.row?.last_item_at ? `last message ${timeAgo(agent.row.last_item_at)}` : "")}
                    </span>
                  </span>
                  <Counts bare asks={agent.row?.open_asks_count ?? 0} unread={agent.row?.unread_count ?? 0} />
                </button>
              </li>
            ))}
            {shown.length === 0 && <li className="px-3 py-2 font-mono text-[11px] text-fg-subtle">{query.trim() ? "No agent matches" : "No agents yet"}</li>}
          </ul>
        </div>
      )}
    </div>
  );
}

/** An agent's open asks and unread; bare reads as the app's badges, numbers alone. */
export function Counts({ asks, unread, bare = false }: { asks: number; unread: number; bare?: boolean }) {
  return (
    <span className="flex shrink-0 items-center gap-1 font-mono text-[10px] font-bold tabular-nums">
      {asks > 0 && (
        <span className="rounded-full bg-warning px-1.5 py-0.5 text-on-warning" title={`${asks} need${asks === 1 ? "s" : ""} you`} data-testid="count-asks">
          {bare ? asks : `${asks} need${asks === 1 ? "s" : ""} you`}
        </span>
      )}
      {unread > 0 && (
        <span className="rounded-full border border-accent/40 px-1.5 py-0.5 text-accent" title={`${unread} unread`} data-testid="count-unread">
          {unread}
        </span>
      )}
    </span>
  );
}

function Thread({
  apiBase,
  items,
  loading,
  error,
  hasOlder,
  loadingOlder,
  onLoadOlder,
  onMarkRead,
  onReply,
  onOpenTurn,
  bubbles,
}: {
  apiBase: string;
  items: ConvItem[];
  loading: boolean;
  error: string | null;
  hasOlder: boolean;
  loadingOlder: boolean;
  onLoadOlder: () => Promise<void>;
  onMarkRead: (id: string) => void;
  onReply: (item: ConvItem) => void;
  /** Open the agent's work at a turn (its summary line); absent for an agent not listed live. */
  onOpenTurn?: (turn: AgentTurn) => void;
  bubbles: ReturnType<typeof useOutbox>["bubbles"];
}) {
  const shown = useMemo(() => items.filter((item) => item.kind !== "activity"), [items]);
  const ids = useMemo(() => shown.map((item) => item.id), [shown]);
  // The human's own items never count as new: sending one jumps instead.
  const mine = useMemo(() => new Set(shown.filter(fromHuman).map((item) => item.id)), [shown]);
  const { scroller, content, atEnd, unseen, jump, keep, onScroll } = useSticky(ids, (id) => mine.has(id));
  const lastSend = bubbles.at(-1)?.key;
  useEffect(() => {
    if (lastSend) jump();
  }, [lastSend, jump]);
  const loadOlder = () => {
    keep();
    void onLoadOlder();
  };

  // Reading on any surface clears it everywhere: an item is read once half of
  // it has been on screen in a tab in front, never just for being loaded.
  const seen = useRef(new Set<string>());
  const markSeen = useCallback(
    (id: string) => {
      if (seen.current.has(id)) return;
      seen.current.add(id);
      onMarkRead(id);
    },
    [onMarkRead],
  );

  const empty = shown.length === 0 && bubbles.length === 0;
  let body: ReactNode;
  if (error === HOME_OFFLINE && empty) body = <div data-testid="conversation-home-offline" />;
  else if (error && empty) body = <EmptyState icon={<X className="h-5 w-5" />} title="Conversation unavailable">{error}</EmptyState>;
  else if (loading && empty) body = <EmptyState icon={<Loader2 className="h-5 w-5 animate-spin" />} title="Loading">Reading the conversation</EmptyState>;
  else if (empty) body = <EmptyState icon={<MessageSquare className="h-5 w-5" />} title="Nothing here yet">Asks, answers and messages with you land here.</EmptyState>;
  else
    body = (
      <>
        {hasOlder && (
          <div className="mb-3 flex justify-center">
            <button onClick={loadOlder} disabled={loadingOlder} className="rounded border border-border px-3 py-1 font-mono text-[10px] uppercase tracking-[0.16em] text-fg-subtle hover:text-fg disabled:opacity-50">
              {loadingOlder ? "Loading" : "Load older"}
            </button>
          </div>
        )}
        <ol ref={content} className="mx-auto max-w-3xl" aria-label="Conversation">
          {shown.map((item, i) => {
            const continued = continues(shown[i - 1], item);
            return (
              <SeenItem key={item.id} id={item.id} className={continued ? "mt-0.5" : "mt-3 first:mt-0"} onSeen={item.unread && item.source === "inbox" && !fromHuman(item) ? markSeen : undefined}>
                <MessageRow item={item} apiBase={apiBase} onReply={onReply} onOpenTurn={onOpenTurn} continued={continued} />
              </SeenItem>
            );
          })}
          {bubbles.map(bubble => <li key={bubble.key}>{bubble}</li>)}
        </ol>
      </>
    );

  return (
    <div className="relative min-h-0 flex-1">
      <div ref={scroller} onScroll={onScroll} className="h-full overflow-y-auto px-4 py-4 md:px-6" data-testid="conversation-thread">
        {body}
      </div>
      {!atEnd && shown.length > 0 && <JumpToEnd unseen={unseen} onJump={jump} />}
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
    // On screen while the tab was behind is not seen: it is when the tab
    // comes to the front with the row still showing.
    let showing = false;
    const report = () => {
      if (!showing || document.visibilityState !== "visible") return;
      onSeen(id);
      stop();
    };
    // Half of it, or as much of a tall one as the window can show.
    const height = el.getBoundingClientRect().height;
    const threshold = height > 0 ? Math.min(0.5, (0.9 * window.innerHeight) / height) : 0.5;
    const observer = new IntersectionObserver(
      (entries) => {
        showing = entries.some((e) => e.isIntersecting && e.intersectionRatio >= threshold - 0.01);
        report();
      },
      { threshold },
    );
    const stop = () => {
      observer.disconnect();
      document.removeEventListener("visibilitychange", report);
    };
    observer.observe(el);
    document.addEventListener("visibilitychange", report);
    return stop;
  }, [id, onSeen]);
  return (
    <li ref={ref} data-item-id={id} className={className}>
      {children}
    </li>
  );
}

/** Same sender, a plain message, within five minutes of the one before: no header of its own. */
function continues(prev: ConvItem | undefined, item: ConvItem): boolean {
  if (!prev || item.kind === "ask" || prev.kind === "ask") return false;
  if (fromHuman(prev) !== fromHuman(item) || prev.from?.peer_id !== item.from?.peer_id || prev.from?.name !== item.from?.name) return false;
  return Math.abs(Date.parse(item.created_at) - Date.parse(prev.created_at)) < 5 * 60_000;
}
