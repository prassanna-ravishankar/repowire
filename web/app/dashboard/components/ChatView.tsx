"use client";

// Chat: the human talks to one agent at a time, the orchestrator by default,
// in its Direct conversation (asks, answers and messages with the human).
// Questions and approvals are answered inline. The switcher carries each
// agent's needs-you and unread counts, as the daemon reports them (the same
// numbers iOS shows). Nothing is stored here but the draft.

import { useCallback, useEffect, useMemo, useRef, useState, type ClipboardEvent, type DragEvent, type KeyboardEvent, type ReactNode } from "react";
import { ChevronDown, CornerDownRight, Loader2, MessageSquare, Paperclip, Search, Send, X } from "lucide-react";
import { cn, timeAgo } from "../lib/utils";
import { fromHuman, HOME_OFFLINE, isCut, itemBody, sendConversation, stateLabel, useConversation, useEarlierAsks, type ConvItem, type ConvParty, type ConversationRow, type OpenAsk } from "../lib/conversation";
import { noAddressText, sendAddress } from "../lib/machines";
import { useHandleOf, useNameOf, type Party } from "../lib/names";
import { answerAsk, type AskAnswer } from "../lib/askAnswers";
import { attachmentLimitError, uploadAll } from "../lib/uploads";
import { useSticky } from "../lib/sticky";
import { plainPreview } from "../lib/plain";
import { Dot, EmptyState } from "../../ui";
import { AskAnswers } from "./AskAnswers";
import { JumpToEnd } from "./JumpToEnd";
import { isMac } from "./CommandPalette";
import { MessageBody } from "./MessageBody";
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
      seen(b).localeCompare(seen(a)) ||
      displayName(a).localeCompare(displayName(b)),
  );
}

/**
 * The agent Chat opens on: an orchestrator, the likeliest first; else the
 * first in roster order (never by counts, which move). The page latches it.
 */
export function defaultAgent(agents: ChatAgent[]): string | null {
  const byRoster = (a: ChatAgent, b: ChatAgent) => rosterRank(a.live) - rosterRank(b.live) || (b.live?.last_seen ?? "").localeCompare(a.live?.last_seen ?? "") || displayName(a).localeCompare(displayName(b));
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
  onOpenAgent?: (peer: string) => void;
  notice?: string | null;
  /** What the conversation is read in (the machines); null until known, and nothing is read. */
  scopeKey?: string | null;
  /** Bumped to open the switcher from elsewhere (a shortcut). */
  switcherSignal?: number;
}) {
  const current = agents.find((a) => a.peer === peer);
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
        {peer && current?.live && onOpenAgent && (
          <button onClick={() => onOpenAgent(peer)} className="ml-auto font-mono text-[11px] font-semibold uppercase tracking-[0.12em] text-fg-subtle hover:text-accent" title="Its work as a tree">
            Work
          </button>
        )}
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
        <Conversation key={`${scopeKey}|${peer}`} apiBase={apiBase} peer={peer} agent={current} signal={signal} onMarkRead={onMarkRead} scopeKey={scopeKey} />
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

function Conversation({ apiBase, peer, agent, signal, onMarkRead, scopeKey }: { apiBase: string; peer: string; agent?: ChatAgent; signal: number; onMarkRead: (id: string) => void; scopeKey: string }) {
  const nameOf = useNameOf();
  const handleOf = useHandleOf();
  const conv = useConversation(apiBase, peer, signal, scopeKey);
  const earlier = useEarlierAsks(apiBase, peer, conv.openAsks, conv.items, scopeKey);
  const [replyTo, setReplyTo] = useState<ConvItem | null>(null);
  // Bumped on each send: the thread goes to the end and follows it there.
  const [sent, setSent] = useState(0);
  const party = rowParty(agent, peer);
  return (
    <>
      <Thread apiBase={apiBase} items={conv.items} loading={conv.loading} error={conv.error} hasOlder={conv.hasOlder} loadingOlder={conv.loadingOlder} onLoadOlder={conv.loadOlder} onMarkRead={onMarkRead} onReply={setReplyTo} followSignal={sent} />
      {earlier.length > 0 && <EarlierAsks items={earlier} apiBase={apiBase} onReply={setReplyTo} />}
      <Composer
        apiBase={apiBase}
        peer={peer}
        to={agent?.row ? sendAddress(agent.row.peer, { remote: agent.row.remote }) : agent?.live ? sendAddress(peer, { address: agent.live.address }) : peer}
        peerName={nameOf(party)}
        peerHandle={handleOf(party)}
        openAsk={newestOpenAsk(conv.openAsks, peer)}
        replyTo={replyTo}
        onClearReply={() => setReplyTo(null)}
        onSent={() => setSent((n) => n + 1)}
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
 * The open ask the next send answers: the newest here that text can answer (a
 * choice needs one of its options, so it is answered by its chips).
 */
export function newestOpenAsk(asks: OpenAsk[], peer: string): OpenAsk | null {
  const here = asks.filter((a) => a.peer === peer && a.question_kind !== "choice");
  if (here.length === 0) return null;
  return [...here].sort((a, b) => b.created_at.localeCompare(a.created_at))[0];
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
  followSignal,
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
  followSignal: number;
}) {
  const shown = useMemo(() => items.filter((item) => item.kind !== "activity"), [items]);
  const ids = useMemo(() => shown.map((item) => item.id), [shown]);
  // The human's own items never count as new: sending one jumps instead.
  const mine = useMemo(() => new Set(shown.filter(fromHuman).map((item) => item.id)), [shown]);
  const { scroller, content, atEnd, unseen, jump, keep, onScroll } = useSticky(ids, (id) => mine.has(id));
  const followed = useRef(followSignal);
  useEffect(() => {
    if (followSignal === followed.current) return;
    followed.current = followSignal;
    jump();
  }, [followSignal, jump]);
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

  let body: ReactNode;
  if (error === HOME_OFFLINE && shown.length === 0) body = <div data-testid="conversation-home-offline" />;
  else if (error && shown.length === 0) body = <EmptyState icon={<X className="h-5 w-5" />} title="Conversation unavailable">{error}</EmptyState>;
  else if (loading && shown.length === 0) body = <EmptyState icon={<Loader2 className="h-5 w-5 animate-spin" />} title="Loading">Reading the conversation</EmptyState>;
  else if (shown.length === 0) body = <EmptyState icon={<MessageSquare className="h-5 w-5" />} title="Nothing here yet">Asks, answers and messages with you land here.</EmptyState>;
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
                <MessageRow item={item} apiBase={apiBase} onReply={onReply} continued={continued} />
              </SeenItem>
            );
          })}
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

/** Someone, not an empty `to`: a name, an id, a machine or the human. */
function isParty(party?: ConvParty): party is ConvParty {
  return Boolean(party && (party.name || party.peer_id || party.remote || party.role === "human"));
}

function partyName(name: (party: Party) => string, party?: ConvParty): string {
  if (!isParty(party)) return "";
  if (party.role === "human") return "You";
  return name(party);
}

/** Same sender, a plain message, within five minutes of the one before: no header of its own. */
function continues(prev: ConvItem | undefined, item: ConvItem): boolean {
  if (!prev || item.kind === "ask" || prev.kind === "ask") return false;
  if (fromHuman(prev) !== fromHuman(item) || prev.from?.peer_id !== item.from?.peer_id || prev.from?.name !== item.from?.name) return false;
  return Math.abs(Date.parse(item.created_at) - Date.parse(prev.created_at)) < 5 * 60_000;
}

function MessageRow({ item, apiBase, onReply, continued = false }: { item: ConvItem; apiBase: string; onReply: (item: ConvItem) => void; continued?: boolean }) {
  const name = useNameOf();
  const mine = fromHuman(item);
  const [body, setBody] = useState<string | null>(null);
  const [expanding, setExpanding] = useState(false);
  const [expandFailed, setExpandFailed] = useState(false);
  const expand = async () => {
    setExpanding(true);
    const full = await itemBody(apiBase, item);
    if (full !== null) setBody(full);
    setExpandFailed(full === null);
    setExpanding(false);
  };
  // Answered here: the chips go at once, before the thread reloads.
  const [answering, setAnswering] = useState(false);
  const [answered, setAnswered] = useState(false);
  const [answerError, setAnswerError] = useState<string | null>(null);
  const state = answered ? "answered" : (item.resolution?.state ?? item.state);
  const label = state && state !== "delivered" ? stateLabel(state, mine) : null;
  const openAsk = !mine && item.kind === "ask" && state === "open" && item.source === "inbox";
  const approval = item.question_scope === "tool_permission";
  const answer = async (a: AskAnswer) => {
    setAnswering(true);
    setAnswerError(null);
    const result = await answerAsk(apiBase, item, a);
    setAnswering(false);
    if (result.error) setAnswerError(result.error);
    else setAnswered(true);
  };
  // An ask is a card (it may need you); the human's words a bubble on the
  // right; an agent's plain message a row, its run sharing one header.
  const card = item.kind === "ask";
  const canReply = !mine && !(openAsk && (item.question_kind === "choice" || approval));
  const header = !continued || card;
  return (
    <div className={cn("group flex", mine ? "justify-end" : "justify-start")}>
      <div
        data-testid={openAsk ? (approval ? "open-approval" : "open-ask") : undefined}
        title={header ? undefined : item.created_at}
        className={cn(
          "relative min-w-0",
          mine ? "max-w-[80%] rounded-lg bg-accent/10 px-3 py-1.5" : card ? "max-w-[90%] rounded-lg border border-border-faint bg-surface px-3 py-2" : "w-full rounded-md px-3 py-0.5 hover:bg-surface/60",
          openAsk && "border-warning/60 bg-warning/[0.04] ring-1 ring-warning/30",
          !mine && item.unread && !card && "border-l-2 border-accent pl-[10px]",
        )}
      >
        {canReply && (
          <button
            onClick={() => onReply(item)}
            aria-label={`Reply to ${partyName(name, item.from) || "this"}: ${plainPreview(item.excerpt, 40)}`}
            title="Reply"
            className="absolute right-1.5 top-1 rounded p-1 text-fg-subtle opacity-0 transition-opacity hover:bg-raised hover:text-fg focus:opacity-100 group-hover:opacity-100"
          >
            <CornerDownRight className="h-3.5 w-3.5" />
          </button>
        )}
        {header && (
          <div className={cn("mb-0.5 flex flex-wrap items-center gap-2 font-mono text-[10px] text-fg-subtle", canReply && "pr-7")}>
            <span className={cn("font-semibold", item.unread ? "text-fg" : "text-fg-muted")}>{partyName(name, item.from)}</span>
            {mine && isParty(item.to) && <span>→ {partyName(name, item.to)}</span>}
            {item.kind === "ask" && <span className="rounded border border-warning/40 px-1 uppercase text-warning">{approval ? "approval" : "ask"}</span>}
            {item.kind === "notice" && <span className="rounded border border-border px-1 uppercase">notice</span>}
            {label && <span className="uppercase">{label}</span>}
            {item.surface && <span>via {item.surface}</span>}
            <span className={cn(card || mine ? "ml-auto" : "")} title={item.created_at}>{timeAgo(item.created_at)}</span>
          </div>
        )}
        <MessageBody text={body ?? item.text ?? item.excerpt} className={cn("text-[14px] leading-6 text-fg", !header && canReply && "pr-7")} />
        {body === null && isCut(item) && (
          <button onClick={() => void expand()} disabled={expanding} className="mt-1 block font-mono text-[10px] uppercase tracking-[0.12em] text-accent hover:underline">
            {expanding ? "Loading" : expandFailed ? "Couldn't load it. Try again" : "Show all"}
          </button>
        )}
        {item.answer && (
          <div className="mt-2 border-l-2 border-success/50 pl-2 text-[14px] text-fg">
            <span className="font-mono text-[10px] text-fg-subtle">You{item.answer.surface ? ` via ${item.answer.surface}` : ""}: </span>
            <MessageBody text={answerText(item)} className="inline-block align-top" />
          </div>
        )}
        {resolutionText(item) && (
          <p className="mt-1 font-mono text-[10px] text-fg-subtle">
            {resolutionText(item)}
            {item.resolution?.reason ? `: ${item.resolution.reason}` : ""}
          </p>
        )}
        {openAsk && <AskAnswers className="mt-2" ask={{ approval, options: item.options ?? [] }} pending={answering} onAnswer={(a) => void answer(a)} />}
        {answerError && (
          <p role="status" className="mt-1 font-mono text-[10px] text-danger">
            {answerError}
          </p>
        )}
      </div>
    </div>
  );
}

/** How the human answered an ask, in a word or their own; an empty answer is "Got it". */
function answerText(item: ConvItem): string {
  const a = item.answer;
  if (!a) return "";
  if (a.text) return a.text;
  if (a.option_id) return item.options?.find((o) => o.id === a.option_id)?.title ?? a.option_id;
  return "Got it";
}

/** How an item closed, when that needs saying. */
function resolutionText(item: ConvItem): string {
  const r = item.resolution;
  if (!r) return "";
  if (r.state === "answered") return r.by && r.by !== item.to?.peer_id && r.by_name ? `Answered by ${r.by_name}` : "";
  const verb = { withdrawn: "Withdrawn", resolved: "Resolved", declined: "Declined", expired: "Expired", closed: "Closed", lost: "Lost" }[r.state] ?? "Closed";
  if (r.by === "daemon") return verb;
  if (r.by === "operator") return `${verb} by the operator`;
  const human = [item.from, item.to].find((p) => p?.role === "human")?.peer_id;
  if (human && r.by === human) return `${verb} by you`;
  return r.by_name ? `${verb} by @${r.by_name}` : verb;
}

function Composer({
  apiBase,
  peer,
  to,
  peerName,
  peerHandle,
  openAsk,
  replyTo,
  onClearReply,
  onSent,
}: {
  apiBase: string;
  peer: string;
  /** Where a new message goes; null for an agent elsewhere whose machine gave no address. */
  to: string | null;
  peerName: string;
  peerHandle: string;
  openAsk: OpenAsk | null;
  replyTo: ConvItem | null;
  onClearReply: () => void;
  onSent: () => void;
}) {
  const [text, setText] = useState("");
  const [files, setFiles] = useState<File[]>([]);
  const [sending, setSending] = useState(false);
  const [status, setStatus] = useState<{ ok: boolean; message: string } | null>(null);
  const area = useRef<HTMLTextAreaElement>(null);
  const picker = useRef<HTMLInputElement>(null);
  // The open ask the next send answers, until the human dismisses it. The
  // target is fixed when they start typing: an ask that arrives meanwhile
  // never takes their words. undefined: not typing yet, the chip follows.
  const [dismissed, setDismissed] = useState<string | null>(null);
  const [locked, setLocked] = useState<{ id: string; label: string } | null | undefined>(undefined);
  const chipAsk = openAsk && dismissed !== openAsk.id ? { id: openAsk.id, label: openAsk.excerpt } : null;
  const auto = locked === undefined ? chipAsk : locked;
  const target = useMemo(() => {
    if (replyTo) return { id: replyTo.id, label: replyTo.excerpt, explicit: true, answersAsk: replyTo.kind === "ask" && replyTo.state === "open" && replyTo.source === "inbox" };
    if (auto) return { ...auto, explicit: false, answersAsk: true };
    return null;
  }, [replyTo, auto]);
  const nameOf = useNameOf();
  const asker = replyTo?.from ? nameOf(replyTo.from) : peerName;
  const prompt = !target ? `Message ${peerName}` : target.answersAsk ? `Reply to ${asker}` : "Reply";

  // A new agent, or a Reply picked: the composer takes the keys.
  useEffect(() => {
    area.current?.focus();
  }, [peer, replyTo]);

  const edit = (value: string) => {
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
  const attach = (picked: File[]) => {
    if (picked.length === 0) return;
    const next = [...files, ...picked];
    const invalid = attachmentLimitError(next);
    if (invalid) {
      setStatus({ ok: false, message: invalid });
      return;
    }
    setStatus(null);
    setFiles(next);
  };

  const send = async () => {
    const body = text.trim();
    if ((!body && files.length === 0) || sending) return;
    if (!target && to === null) {
      setStatus({ ok: false, message: noAddressText(peerHandle) });
      return;
    }
    setSending(true);
    setStatus(null);
    let attachments: Record<string, unknown>[] | undefined;
    if (files.length > 0) {
      const uploaded = await uploadAll(apiBase, files, (n, count) => setStatus({ ok: true, message: `Uploading ${n} of ${count}…` }));
      if ("error" in uploaded) {
        setSending(false);
        setStatus({ ok: false, message: uploaded.error });
        return;
      }
      attachments = uploaded.refs as unknown as Record<string, unknown>[];
    }
    // A reply goes to its item's own peer: to is left out.
    const result = await sendConversation(apiBase, { text: body, to: target ? undefined : (to ?? undefined), in_reply_to: target?.id, attachments });
    setSending(false);
    if (!result.ok) {
      setStatus({ ok: false, message: result.error ?? "Send failed" });
      return;
    }
    setText("");
    setFiles([]);
    setLocked(undefined);
    onClearReply();
    onSent();
    setStatus({ ok: true, message: result.answered ? "Answered" : "Sent" });
  };

  const onKey = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault();
      void send();
    } else if (e.key === "Escape") {
      // Esc lets go in steps: the reply target, then the field itself, so
      // the page's one-key shortcuts (t, a, c) work again.
      e.preventDefault();
      if (target) dismiss();
      else e.currentTarget.blur();
    }
  };
  const onPaste = (e: ClipboardEvent<HTMLTextAreaElement>) => {
    const pasted = Array.from(e.clipboardData?.files ?? []);
    if (pasted.length > 0) {
      e.preventDefault();
      attach(pasted);
    }
  };
  const onDrop = (e: DragEvent<HTMLDivElement>) => {
    const dropped = Array.from(e.dataTransfer?.files ?? []);
    if (dropped.length > 0) {
      e.preventDefault();
      attach(dropped);
    }
  };

  return (
    <div className="border-t border-border-faint bg-page px-4 py-3 md:px-6" onDragOver={(e) => e.preventDefault()} onDrop={onDrop}>
      <div className="mx-auto max-w-3xl">
        {target && (
          <div className="mb-2 flex items-center gap-2 rounded border border-border-faint bg-sunken px-2 py-1 font-mono text-[11px] text-fg-subtle" data-testid="replying-to">
            <CornerDownRight className="h-3.5 w-3.5 shrink-0" />
            <span className="shrink-0">Replying to</span>
            <span className="min-w-0 flex-1 truncate text-fg">{target.label}</span>
            <button aria-label="Send as a new message instead" title="Send as a new message (Esc)" onClick={dismiss} className="shrink-0 hover:text-fg">
              <X className="h-3.5 w-3.5" />
            </button>
          </div>
        )}
        {files.length > 0 && (
          <div className="mb-2 flex flex-wrap gap-1.5" data-testid="composer-files">
            {files.map((file, index) => (
              <span key={`${file.name}-${index}`} className="inline-flex max-w-64 items-center gap-1.5 rounded border border-border-faint bg-sunken px-2 py-1 font-mono text-[11px] text-fg-muted">
                <Paperclip className="h-3 w-3 shrink-0" />
                <span className="truncate">{file.name}</span>
                <button aria-label={`Remove ${file.name}`} onClick={() => setFiles(files.filter((_, i) => i !== index))} className="hover:text-fg">
                  <X className="h-3 w-3" />
                </button>
              </span>
            ))}
          </div>
        )}
        <div className="flex items-end gap-2">
          <button onClick={() => picker.current?.click()} aria-label="Attach files" title="Attach files" className="inline-flex h-[38px] w-[38px] shrink-0 items-center justify-center rounded-md border border-border text-fg-subtle hover:text-fg">
            <Paperclip className="h-4 w-4" />
          </button>
          <input
            ref={picker}
            type="file"
            multiple
            hidden
            onChange={(e) => {
              attach(Array.from(e.target.files ?? []));
              e.target.value = "";
            }}
          />
          <textarea
            ref={area}
            value={text}
            onChange={(e) => edit(e.target.value)}
            onKeyDown={onKey}
            onPaste={onPaste}
            rows={1}
            placeholder={prompt}
            aria-label={prompt}
            data-testid="composer"
            className="max-h-48 min-h-[38px] flex-1 resize-y rounded-md border border-border bg-surface px-3 py-2 text-[14px] text-fg placeholder:text-fg-subtle focus:border-accent focus:outline-none"
          />
          <button onClick={() => void send()} disabled={sending || (!text.trim() && files.length === 0)} aria-label="Send" className="inline-flex h-[38px] items-center justify-center rounded-md bg-accent px-3 text-on-accent disabled:opacity-40">
            {sending ? <Loader2 className="h-4 w-4 animate-spin" /> : <Send className="h-4 w-4" />}
          </button>
        </div>
        {status && (
          <p role="status" className={cn("mt-1 font-mono text-[11px]", status.ok ? "text-fg-subtle" : "text-danger")}>
            {status.message}
          </p>
        )}
      </div>
    </div>
  );
}
