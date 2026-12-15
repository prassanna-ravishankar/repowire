"use client";

// One item of a conversation as both views show it: an agent's message as a
// row, the human's as a bubble, an ask as a card answerable in place (its
// chips, or Reply), and under an agent's turn its summary line. Simplified
// shows the thread of them; Expanded shows the asks that need a chip.

import { useEffect, useState } from "react";
import { CircleCheck, CircleDashed, CircleX, CornerDownRight, GitPullRequest } from "lucide-react";
import { cn, timeAgo } from "../lib/utils";
import { fromHuman, isCut, itemBody, prNumber, stateLabel, type AgentTurn, type ConvItem, type ConvParty, type TurnResult } from "../lib/conversation";
import { useNameOf, type Party } from "../lib/names";
import { answerAsk, type AskAnswer } from "../lib/askAnswers";
import { plainPreview } from "../lib/plain";
import { shortDuration, toolCounts } from "../lib/agentTree";
import { AskAnswers } from "./AskAnswers";
import { MessageBody } from "./MessageBody";
import { ChangeCounts } from "./ChangeCounts";

/** Someone, not an empty `to`: a name, an id, a machine or the human. */
function isParty(party?: ConvParty): party is ConvParty {
  return Boolean(party && (party.name || party.peer_id || party.remote || party.role === "human"));
}

function partyName(name: (party: Party) => string, party?: ConvParty): string {
  if (!isParty(party)) return "";
  if (party.role === "human") return "You";
  return name(party);
}

export function MessageRow({
  item,
  apiBase,
  onReply,
  onOpenTurn,
  onAnswered,
  continued = false,
  withTurn = true,
}: {
  item: ConvItem;
  apiBase: string;
  onReply: (item: ConvItem) => void;
  onOpenTurn?: (turn: AgentTurn) => void;
  onAnswered?: () => void;
  continued?: boolean;
  /** Show the turn's summary line (Simplified); Expanded has the turn itself. */
  withTurn?: boolean;
}) {
  const turn = withTurn ? item.turn : undefined;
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
    else {
      setAnswered(true);
      onAnswered?.();
    }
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
            {item.kind === "ask" && <span className="rounded border border-warning/40 px-1 uppercase text-warning">{approval ? "approval" : "question"}</span>}
            {item.kind === "notice" && <span className="rounded border border-border px-1 uppercase">notice</span>}
            {label && !mine && <span className="uppercase">{label}</span>}
            {item.surface && <span>via {item.surface}</span>}
            {!turn && <span className={cn(card || mine ? "ml-auto" : "")} title={item.created_at}>{timeAgo(item.created_at)}</span>}
          </div>
        )}
        <MessageBody text={body ?? item.text ?? item.excerpt} className={cn("text-[14px] leading-6 text-fg", !header && canReply && "pr-7")} />
        {/* Your send's state, quietly under it: sent, then read. */}
        {mine && label && (
          <p data-testid="send-state" title={item.read_at} className={cn("mt-0.5 text-right font-mono text-[10px] uppercase tracking-[0.08em]", state === "failed" ? "text-danger" : "text-fg-subtle")}>
            {label}
          </p>
        )}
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
        {item.delivery === "uncertain" && item.delivery_warning && (
          <p data-testid="delivery-warning" className="mt-1 font-mono text-[10px] text-warning">
            {item.delivery_warning}
          </p>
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
        {turn && <TurnLine turn={turn} onOpen={onOpenTurn} />}
        {turn?.ended_at && turn.result && <DoneCard result={turn.result} />}
      </div>
    </div>
  );
}

/**
 * The summary under an agent's turn: "Worked 3m · 6 tools · 1 subagent ·
 * 14:32", or "Working 1m · 3 tools" while it runs, ticking. It opens the
 * agent's Expanded view at that turn. The same words as the app.
 */
function TurnLine({ turn, onOpen }: { turn: AgentTurn; onOpen?: (turn: AgentTurn) => void }) {
  const now = useTurnClock(turn);
  const text = turnLineText(turn, now);
  const className = "mt-1 block text-left font-mono text-[11px] text-fg-subtle";
  if (!onOpen) {
    return (
      <p data-testid="turn-line" className={className}>
        {text}
      </p>
    );
  }
  return (
    <button data-testid="turn-line" onClick={() => onOpen(turn)} title="Open this turn in Expanded" className={cn(className, "hover:text-fg hover:underline")}>
      {text}
    </button>
  );
}

/**
 * What a finished turn did, from its own tool calls: what it changed, its
 * last test run, the PR it opened. Quiet, under its turn line, which opens
 * the turn's work; the card itself only reads. The same words as the app.
 */
export function DoneCard({ result }: { result: TurnResult }) {
  const { changes, tests, pr } = result;
  if (!changes && !tests && !pr) return null;
  const files = changes ? (changes.files === 1 ? "1 file" : `${changes.files} files`) : "";
  const verdict = tests ? testVerdict(tests.passed) : null;
  const number = pr ? prNumber(pr) : null;
  return (
    <div data-testid="turn-result" className="mt-1.5 flex w-fit max-w-full flex-col gap-1.5 rounded-lg bg-surface-container px-3 py-2 text-xs">
      {changes && (
        <p aria-label={`${changes.added} lines added, ${changes.removed} removed, in ${files}`}>
          <ChangeCounts changes={changes} /> <span className="text-fg-subtle">in {files}</span>
        </p>
      )}
      {tests && verdict && (
        <p className="flex items-start gap-1.5" aria-label={`${verdict.word}: ${tests.command}`}>
          <verdict.Icon aria-hidden className={cn("mt-px h-3.5 w-3.5 shrink-0", verdict.tint)} />
          <span className="min-w-0">
            <span className={verdict.tint}>{verdict.word}:</span> <WholeWords text={tests.command} />
          </span>
        </p>
      )}
      {pr && (
        <a
          data-testid="turn-pr"
          href={pr}
          target="_blank"
          rel="noreferrer"
          className="inline-flex w-fit items-center gap-1 rounded-full bg-primary/10 px-2.5 py-1 font-medium text-primary hover:bg-primary/20"
        >
          <GitPullRequest aria-hidden className="h-3.5 w-3.5" />
          {number ? `Pull request ${number}` : "Pull request"}
        </a>
      )}
    </div>
  );
}

/**
 * A command that wraps only at its spaces: each word is one unit, so
 * `./...` never breaks inside it. A space before "." or "/" is not a break
 * on its own (UAX #14, LB13), so plain text would keep `-race ./...`
 * together and break it mid-word; an atomic inline per word lets it break at
 * every space. A word wider than the line still breaks. Copying it gives
 * the command as it ran.
 */
function WholeWords({ text }: { text: string }) {
  const words = text.split(" ");
  return (
    <span data-testid="turn-command" className="font-mono text-fg-subtle">
      {words.map((word, i) => (
        <span key={i}>
          {i > 0 && " "}
          <span className="inline-block max-w-full break-all">{word}</span>
        </span>
      ))}
    </span>
  );
}

function testVerdict(passed: boolean | null) {
  if (passed === true) return { word: "Tests passed", Icon: CircleCheck, tint: "text-success" };
  if (passed === false) return { word: "Tests failed", Icon: CircleX, tint: "text-danger" };
  return { word: "Tests ran", Icon: CircleDashed, tint: "text-fg-subtle" };
}

/** The line's words at now. */
export function turnLineText(turn: AgentTurn, now: number): string {
  const start = Date.parse(turn.started_at);
  const end = turn.ended_at ? Date.parse(turn.ended_at) : now;
  const took = Number.isNaN(start) || Number.isNaN(end) ? "" : ` ${shortDuration(end - start)}`;
  const parts = [`${turn.ended_at ? "Worked" : "Working"}${took}`];
  const counts = toolCounts(turn.tools, turn.subagents);
  if (counts) parts.push(counts);
  if (turn.ended_at) parts.push(clockTime(turn.ended_at, now));
  return parts.join(" · ");
}

/** "14:32" (or "2:32 PM", as the locale writes it); with the date when not today. */
function clockTime(at: string, now: number): string {
  const d = new Date(at);
  if (Number.isNaN(d.getTime())) return "";
  const time = d.toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" });
  if (d.toDateString() === new Date(now).toDateString()) return time;
  return `${d.toLocaleDateString(undefined, { month: "short", day: "numeric" })}, ${time}`;
}

/** Now, for a running turn: each second under a minute, then each minute. */
function useTurnClock(turn: AgentTurn): number {
  const [now, setNow] = useState(() => Date.now());
  const running = !turn.ended_at;
  useEffect(() => {
    if (!running) return;
    const start = Date.parse(turn.started_at);
    const elapsed = Number.isNaN(start) ? 60_000 : now - start;
    const wait = elapsed < 60_000 ? 1000 : 60_000 - (elapsed % 60_000);
    const timer = window.setTimeout(() => setNow(Date.now()), wait);
    return () => window.clearTimeout(timer);
  }, [running, turn.started_at, now]);
  return now;
}

/** How the human answered a question, in a word or their own; an empty answer is "Done". */
function answerText(item: ConvItem): string {
  const a = item.answer;
  if (!a) return "";
  if (a.text) return a.text;
  if (a.option_id) return item.options?.find((o) => o.id === a.option_id)?.title ?? a.option_id;
  return "Done";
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

