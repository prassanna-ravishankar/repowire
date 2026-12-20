"use client";

// One agent's work, as a tree: each turn, its tool calls with their state,
// and under a call that started a subagent, that subagent's calls. Read from
// the daemon's timeline, which groups the tree; refetched on the agent's chat
// events. The composer under it sends to the agent, as Simplified's does.

import { useEffect, useLayoutEffect, useMemo, useState } from "react";
import { ArrowLeft, Check, ChevronRight, Loader2, MessageSquare, Wrench, X } from "lucide-react";
import { cn, runtimeName, timeAgo } from "../lib/utils";
import { Dot, EmptyState, InlineError, type Tone } from "../../ui";
import { peerName, type Peer } from "../types";
import { activityLabel } from "./AgentsView";
import { RestartPeerControl, UnregisterPeerControl } from "./AgentActions";
import { JumpToEnd } from "./JumpToEnd";
import { ViewSwitch } from "./ViewSwitch";
import { MessageBody } from "./MessageBody";
import { useRecipientQueue } from "./Outbox";
import { AgentComposer } from "./Composer";
import { MessageRow } from "./MessageRow";
import { useEarlierAsks, useOpenAsks, type ConvItem } from "../lib/conversation";
import { sendAddress } from "../lib/machines";
import { useSticky } from "../lib/sticky";
import { userTurnView } from "../lib/provenance";
import { serverSlot, toolLabel } from "../lib/toolName";
import { callSummary, duration, elapsed, ownCounts, shortDuration, statusOf, tally, toolCounts, useTimeline, walk, type CallStatus, type Subagent, type TimelineItem, type ToolCall } from "../lib/agentTree";

/** A long turn shows its first and last calls; the middle opens on request. */
const HEAD = 3;
const TAIL = 8;

export function peerTone(peer: Peer): Tone {
  if (peer.status === "offline") return "neutral";
  if (peer.turn_state === "working" || peer.status === "busy") return "warning";
  if (peer.turn_state === "awaiting_input") return "accent";
  return "success";
}

export function AgentView({
  peer,
  apiBase,
  target,
  signal,
  conversationSignal = 0,
  scopeKey,
  anchor,
  onBack,
  onMessage,
  onChanged,
  keys = true,
}: {
  peer: Peer;
  apiBase: string;
  /** The machine the agent is on, when not this one. */
  target?: string;
  /** Bumped on the agent's chat events: the tree is read again. */
  signal: number;
  /** Bumped on conversation events: the composer reads the agent's open asks again. */
  conversationSignal?: number;
  /** What the conversation is read in (the machines), as Chat has it. */
  scopeKey?: string;
  /** A turn to open at (from a summary line in Simplified). */
  anchor?: { session_id: string; turn_id: string };
  onBack: () => void;
  onMessage: () => void;
  /** The agent was restarted or unregistered. */
  onChanged: () => void;
  /** Its keys (m, Esc) are live: false under a dialog. */
  keys?: boolean;
}) {
  const anchorKey = anchor ? `${anchor.session_id}:${anchor.turn_id}` : undefined;
  const timeline = useTimeline(apiBase, peer.peer_id, target, signal, 100, anchorKey);
  // The agent's open asks, read again on conversation events and after a
  // send or answer here. Text asks are answered by the composer; a choice or
  // approval needs its chips, so it is shown above the composer as Chat's card.
  const [asked, setAsked] = useState(0);
  const queue = useRecipientQueue(apiBase, scopeKey ?? apiBase, peer.peer_id, target);
  const openAsks = useOpenAsks(apiBase, peer.peer_id, conversationSignal + asked + queue.revision, scopeKey);
  const chipAsks = useMemo(() => openAsks.filter((a) => a.peer === peer.peer_id && (a.question_kind === "choice" || a.question_scope === "tool_permission")), [openAsks, peer.peer_id]);
  const needsChips = useEarlierAsks(apiBase, peer.peer_id, chipAsks, NONE, scopeKey);
  const items = useMemo(() => timeline.items.filter((item) => item.role === "user" || item.text || item.tool_calls.length > 0), [timeline.items]);
  const ids = useMemo(() => items.map((item) => item.id), [items]);
  const { scroller, content, atEnd, unseen, jump, keep, onScroll } = useSticky(ids);
  // Older work lands above; the row first in view stays where it is.
  const loadOlder = () => {
    keep();
    void timeline.loadOlder();
  };
  // Opened at a turn: once it is loaded, it is brought into view and marked
  // for a moment. After the sticky list's own first scroll to the end.
  const [shownAnchor, setShownAnchor] = useState<string | undefined>(undefined);
  const [marked, setMarked] = useState<string | null>(null);
  useLayoutEffect(() => {
    if (!anchorKey || shownAnchor === anchorKey) return;
    const item = items.find((it) => it.role === "assistant" && `${it.session_id}:${it.turn_id}` === anchorKey);
    const row = item ? scroller.current?.querySelector<HTMLElement>(`[data-item-id="${CSS.escape(item.id)}"]`) : null;
    if (!item || !row) return;
    row.scrollIntoView?.({ block: "start" });
    setShownAnchor(anchorKey);
    setMarked(item.id);
  }, [items, anchorKey, shownAnchor, scroller]);
  useEffect(() => {
    if (!marked) return;
    const timer = window.setTimeout(() => setMarked(null), 2000);
    return () => window.clearTimeout(timer);
  }, [marked]);
  const running = useMemo(() => items.some((item) => tally(item.tool_calls).running > 0), [items]);
  const now = useNow(running);

  // Keyboard: m messages the agent, Escape goes back to the list; not under a dialog.
  useEffect(() => {
    if (!keys) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.metaKey || e.ctrlKey || e.altKey || typing(e.target)) return;
      if (e.key === "m") {
        e.preventDefault();
        onMessage();
      } else if (e.key === "Escape") {
        onBack();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [keys, onMessage, onBack]);

  return (
    <div className="flex min-h-0 flex-1 flex-col" data-testid="agent-view">
      <header className="flex flex-wrap items-start gap-x-3 gap-y-2 border-b border-border-faint bg-page px-4 py-3 md:px-6">
        <button onClick={onBack} aria-label="Back to agents" title="Back (Esc)" className="mt-0.5 flex h-7 w-7 shrink-0 items-center justify-center rounded text-fg-subtle hover:bg-raised hover:text-fg">
          <ArrowLeft className="h-4 w-4" />
        </button>
        <div className="min-w-0 flex-1">
          <div className="flex min-w-0 items-center gap-2">
            <Dot tone={peerTone(peer)} />
            <h2 className="truncate text-[15px] font-semibold text-fg">{peerName(peer)}</h2>
            <span className="hidden shrink-0 font-mono text-[10px] font-semibold uppercase tracking-[0.14em] text-fg-subtle sm:inline">{activityLabel(peer)}</span>
          </div>
          <p className="mt-0.5 truncate text-[11px] text-fg-subtle">
            {peer.backend ? <span data-testid="agent-runtime">{runtimeName(peer.backend)}</span> : null}
            {(() => {
              const rest = [peer.readOn ? `on ${peer.readOn}` : null, peer.metadata?.branch as string | undefined, peer.path].filter(Boolean).join(" · ");
              return rest ? <span className="font-mono">{peer.backend ? " · " : ""}{rest}</span> : null;
            })()}
          </p>
          {peer.description ? <p className="mt-1 line-clamp-2 text-[13px] text-fg-muted">{peer.description}</p> : null}
        </div>
        {/* On a phone the switch takes its own row, so the name keeps its room. */}
        <div className="order-last basis-full pl-10 sm:order-none sm:basis-auto sm:pl-0 sm:pt-1">
          <ViewSwitch view="expanded" onChange={onMessage} />
        </div>
        <div className="flex shrink-0 items-start gap-2">
          {!target && <RestartPeerControl key={`restart:${peer.peer_id}`} peer={peer} apiBase={apiBase} onRestarted={onChanged} />}
          {!target && <UnregisterPeerControl key={`unregister:${peer.peer_id}`} peer={peer} apiBase={apiBase} onUnregistered={onChanged} />}
        </div>
      </header>

      <div className="relative min-h-0 flex-1">
        <div ref={scroller} onScroll={onScroll} className="h-full overflow-y-auto px-4 py-4 md:px-6" data-testid="agent-tree">
          {timeline.error && items.length === 0 ? (
            <InlineError error={timeline.error} onRetry={timeline.reload} />
          ) : timeline.loading && items.length === 0 ? (
            <EmptyState icon={<Loader2 className="h-5 w-5 animate-spin" />} title="Loading">Reading the agent&apos;s work</EmptyState>
          ) : items.length === 0 ? (
            <EmptyState icon={<MessageSquare className="h-5 w-5" />} title="No work yet">{timeline.message || "Its turns and tool calls show here as it works."}</EmptyState>
          ) : (
            <>
              {timeline.hasOlder && (
                <div className="mb-3 flex justify-center">
                  <button
                    onClick={loadOlder}
                    disabled={timeline.loadingOlder}
                    className="rounded border border-border px-3 py-1 font-mono text-[10px] uppercase tracking-[0.16em] text-fg-subtle hover:text-fg disabled:opacity-50"
                    data-testid="agent-load-older"
                  >
                    {timeline.loadingOlder ? "Loading" : "Load older"}
                  </button>
                </div>
              )}
              <ol ref={content} className="mx-auto max-w-4xl space-y-4" aria-label="Turns">
                {items.map((item) => (
                  <li key={item.id} data-item-id={item.id} data-marked={marked === item.id || undefined} className={cn("rounded-md transition-shadow duration-500", marked === item.id && "ring-1 ring-accent/60")}>
                    {item.role === "user" ? <UserTurn item={item} /> : <AssistantTurn item={item} now={now} />}
                  </li>
                ))}
              </ol>
            </>
          )}
        </div>
        {!atEnd && <JumpToEnd unseen={unseen} onJump={jump} />}
      </div>
      {needsChips.length > 0 && <NeedsYou items={needsChips} apiBase={apiBase} onAnswered={() => setAsked((n) => n + 1)} />}
      <AgentComposer
        key={queue.key}
        queue={queue}
        apiBase={apiBase}
        peer={peer.peer_id}
        to={sendAddress(peer.peer_id, { address: peer.address, elsewhere: Boolean(target) })}
        party={{ name: peer.display_name, label: peer.label, peer_id: peer.peer_id }}
        openAsks={openAsks}
      />
    </div>
  );
}

const NONE: ConvItem[] = [];

/** The asks waiting on the human that only a chip answers, as Chat shows them. */
function NeedsYou({ items, apiBase, onAnswered }: { items: ConvItem[]; apiBase: string; onAnswered: () => void }) {
  return (
    <section aria-label="Needs you" data-testid="needs-you" className="border-t border-border-faint bg-page px-4 pt-2 md:px-6">
      <div className="mx-auto max-w-3xl">
        <p className="font-mono text-[10px] font-semibold uppercase tracking-[0.14em] text-warning">{items.length === 1 ? "Needs you" : `${items.length} need you`}</p>
        <ol className="mt-1.5 max-h-[40vh] space-y-1.5 overflow-y-auto pb-1">
          {items.map((item) => (
            <li key={item.id}>
              <MessageRow item={item} apiBase={apiBase} onReply={() => {}} onAnswered={onAnswered} withTurn={false} />
            </li>
          ))}
        </ol>
      </div>
    </section>
  );
}

function typing(target: EventTarget | null): boolean {
  const el = target as HTMLElement | null;
  return Boolean(el && (el.tagName === "INPUT" || el.tagName === "TEXTAREA" || el.tagName === "SELECT" || el.isContentEditable));
}

/** Now, once a second while something runs: running durations tick. */
function useNow(ticking: boolean): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!ticking) return;
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [ticking]);
  return now;
}

function UserTurn({ item }: { item: TimelineItem }) {
  const view = userTurnView(item);
  const [open, setOpen] = useState(false);
  if (view.tone === "system") {
    return (
      <div className="flex items-center gap-2 font-mono text-[10px] uppercase tracking-[0.14em] text-fg-subtle" data-testid="system-turn">
        <span className="h-px flex-1 bg-border-faint" />
        <span>{view.label} · {timeAgo(item.timestamp)}</span>
        <span className="h-px flex-1 bg-border-faint" />
      </div>
    );
  }
  return (
    <div className="rounded-md border border-border-faint bg-sunken px-3 py-2" data-testid="user-turn">
      <div className="mb-0.5 flex items-center gap-2 font-mono text-[10px] text-fg-subtle">
        <span className="font-semibold uppercase tracking-[0.12em] text-fg-muted">{view.label}</span>
        {view.unverified && <span className="text-danger">unverified</span>}
        <span className="ml-auto" title={item.timestamp}>{timeAgo(item.timestamp)}</span>
      </div>
      <button onClick={() => setOpen((v) => !v)} className="block w-full text-left" aria-expanded={open}>
        <MessageBody text={view.body} className={cn("text-[13px] text-fg", !open && "line-clamp-3")} />
      </button>
    </div>
  );
}

function AssistantTurn({ item, now }: { item: TimelineItem; now: number }) {
  const counts = tally(item.tool_calls);
  const own = ownCounts(item.tool_calls);
  const span = turnSpan(item.tool_calls, now);
  return (
    <div className="border-l-2 border-border pl-3" data-testid="assistant-turn">
      <div className="mb-1 flex flex-wrap items-center gap-x-2 font-mono text-[10px] text-fg-subtle">
        <span className="font-semibold uppercase tracking-[0.12em] text-fg-muted">Turn</span>
        <span title={item.timestamp}>{timeAgo(item.timestamp)}</span>
        {(own.tools > 0 || own.subagents > 0) && <span data-testid="turn-counts">{toolCounts(own.tools, own.subagents)}</span>}
        {counts.running > 0 && <span className="text-warning">{counts.running} running</span>}
        {counts.failed > 0 && <span className="text-danger">{counts.failed} failed</span>}
        {span && <span className="ml-auto tabular-nums">{span}</span>}
      </div>
      {item.tool_calls.length > 0 && <Calls calls={item.tool_calls} now={now} />}
      {item.text ? <MessageBody text={item.text} className="mt-2 text-[14px] leading-6 text-fg" /> : null}
    </div>
  );
}

/** First start to last end across a turn's own calls, as a summary reads it ("3m"); ticking while one runs. */
function turnSpan(calls: ToolCall[], now: number): string {
  let start: number | null = null;
  let end: number | null = null;
  let open = false;
  for (const call of calls) {
    const s = call.started_at ? Date.parse(call.started_at) : NaN;
    if (!Number.isNaN(s)) start = start === null ? s : Math.min(start, s);
    if (statusOf(call) === "running") open = true;
    const e = call.ended_at ? Date.parse(call.ended_at) : NaN;
    if (!Number.isNaN(e)) end = end === null ? e : Math.max(end, e);
  }
  if (start === null) return "";
  return shortDuration((open ? now : end ?? start) - start);
}

function Calls({ calls, now }: { calls: ToolCall[]; now: number }) {
  const [all, setAll] = useState(false);
  const hidden = calls.length - HEAD - TAIL;
  const shown = all || hidden <= 1 ? calls : [...calls.slice(0, HEAD), ...calls.slice(calls.length - TAIL)];
  return (
    <ul className="space-y-px" role="tree">
      {shown.map((call, index) => (
        <li key={call.id || `${call.name}-${index}`} role="treeitem" aria-selected={false}>
          {!all && hidden > 1 && index === HEAD && (
            <button onClick={() => setAll(true)} className="my-0.5 ml-5 font-mono text-[11px] text-fg-subtle hover:text-accent">
              {hidden} more call{hidden === 1 ? "" : "s"}
            </button>
          )}
          <CallRow call={call} now={now} />
        </li>
      ))}
    </ul>
  );
}

const STATUS_LABEL: Record<CallStatus, string> = { running: "Running", done: "Done", failed: "Failed" };

function StatusGlyph({ status }: { status: CallStatus }) {
  const label = STATUS_LABEL[status];
  if (status === "running") return <Loader2 aria-label={label} className="h-3.5 w-3.5 shrink-0 animate-spin text-warning" />;
  if (status === "failed") return <X aria-label={label} className="h-3.5 w-3.5 shrink-0 text-danger" />;
  return <Check aria-label={label} className="h-3.5 w-3.5 shrink-0 text-success" />;
}

function CallRow({ call, now }: { call: ToolCall; now: number }) {
  const status = statusOf(call);
  const summary = callSummary(call.input);
  const time = duration(elapsed(call.started_at, status === "running" ? undefined : call.ended_at, now));
  if (call.subagent) return <SubagentRow call={call} run={call.subagent} now={now} time={time} />;
  return (
    <div data-testid="tool-call" data-status={status}>
      <div className="group flex min-w-0 items-center gap-2 rounded px-1 py-0.5 font-mono text-[12px] hover:bg-raised" title={call.input}>
        <StatusGlyph status={status} />
        <ToolName call={call} failed={status === "failed"} />
        <span className="min-w-0 flex-1 truncate text-fg-muted">{summary}</span>
        {time && <span className="shrink-0 tabular-nums text-fg-subtle">{time}</span>}
      </div>
      {status === "failed" && call.error ? <p className="ml-6 truncate font-mono text-[11px] text-danger" title={call.error}>{call.error}</p> : null}
    </div>
  );
}

/**
 * A tool by its name in words: a plain spanner for a built-in tool; an MCP
 * tool's spanner is tinted by its server (the same colour on every screen and
 * on iOS), with the server named beside it. Never the raw mcp__server__tool.
 */
function ToolName({ call, failed }: { call: ToolCall; failed: boolean }) {
  const { name, server } = toolLabel(call);
  return (
    <>
      <Wrench
        aria-hidden
        data-testid="tool-icon"
        data-server-slot={server ? serverSlot(server) : undefined}
        className={cn("h-3 w-3 shrink-0", !server && "text-fg-subtle")}
        style={server ? { color: `var(--server-${serverSlot(server)})` } : undefined}
      />
      <span className={cn("shrink-0 font-semibold", failed ? "text-danger" : "text-fg")}>{name}</span>
      {server && (
        <span className="shrink-0 rounded-sm bg-sunken px-1 text-[10px] text-fg-subtle" data-testid="tool-server">
          {server}
        </span>
      )}
    </>
  );
}

function SubagentRow({ call, run, now, time }: { call: ToolCall; run: Subagent; now: number; time: string }) {
  const status = run.status;
  // A running subagent is open; a finished one folds to its line, until the
  // reader opens or closes it.
  const [chosen, setChosen] = useState<boolean | null>(null);
  const open = chosen ?? status === "running";
  let calls = 0;
  walk(run.tool_calls, () => calls++);
  const title = run.description || callSummary(call.input) || run.type || "Subagent";
  return (
    <div data-testid="subagent" data-status={status}>
      <button
        onClick={() => setChosen(!open)}
        aria-expanded={open}
        className="flex w-full min-w-0 items-center gap-2 rounded px-1 py-0.5 text-left font-mono text-[12px] hover:bg-raised"
      >
        <StatusGlyph status={status} />
        <ChevronRight className={cn("-ml-1 h-3 w-3 shrink-0 text-fg-subtle transition-transform", open && "rotate-90")} />
        <span className="shrink-0 font-semibold text-accent">{toolLabel(call).name}</span>
        <span className="min-w-0 flex-1 truncate text-fg">{title}</span>
        <span className="shrink-0 text-fg-subtle">
          {run.type ? `${run.type} · ` : ""}
          {calls} call{calls === 1 ? "" : "s"}
        </span>
        {time && <span className="shrink-0 tabular-nums text-fg-subtle">{time}</span>}
      </button>
      {open && (
        <div className="ml-[7px] mt-0.5 border-l border-border pl-3">
          {run.tool_calls.length > 0 ? <Calls calls={run.tool_calls} now={now} /> : <p className="font-mono text-[11px] text-fg-subtle">No calls yet</p>}
          {run.text ? <SubagentReply text={run.text} /> : null}
        </div>
      )}
    </div>
  );
}

function SubagentReply({ text }: { text: string }) {
  const [open, setOpen] = useState(false);
  return (
    <button onClick={() => setOpen((v) => !v)} aria-expanded={open} className="mt-1 block w-full rounded bg-sunken px-2 py-1.5 text-left">
      <span className="mb-0.5 block font-mono text-[10px] font-semibold uppercase tracking-[0.12em] text-fg-subtle">Reply</span>
      <MessageBody text={text} className={cn("text-[13px] text-fg-muted", !open && "line-clamp-3")} />
    </button>
  );
}
