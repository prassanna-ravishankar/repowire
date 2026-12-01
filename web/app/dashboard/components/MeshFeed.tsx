import { useEffect, useMemo, useRef } from "react";
import { Paperclip } from "lucide-react";
import { cn } from "../lib/utils";
import type { AttachmentRef, Event, Peer } from "../types";
import { isConversationEvent, isInboxEvent, isLifecycleEvent, peerLabel } from "../types";
import { formatTime } from "./status";

export function MeshFeed({
  events,
  peers,
  apiBase,
  onPickPeer,
}: {
  events: Event[];
  peers: Peer[];
  apiBase: string;
  onPickPeer: (peer: Peer) => void;
}) {
  const bottomRef = useRef<HTMLDivElement>(null);
  const feedEvents = useMemo(
    () =>
      events
        .filter(
          (event) =>
            event.type !== "chat_turn" && event.type !== "chat_turn_delta" && !isInboxEvent(event) && !isConversationEvent(event),
        )
        .sort((a, b) => a.timestamp.localeCompare(b.timestamp)),
    [events]
  );

  useEffect(() => {
    bottomRef.current?.scrollIntoView({ block: "end" });
  }, [feedEvents.length]);

  const pickPeerByName = (name?: string) => {
    if (!name) return;
    const normalized = name.replace(/^@/, "");
    const peer = peers.find((item) => item.name === normalized || peerLabel(item) === normalized || `@${item.name}` === name);
    if (peer) onPickPeer(peer);
  };

  return (
    <>
      <div className="sticky top-[var(--topbar-offset)] z-10 flex items-baseline justify-between border-b border-border-faint bg-surface-dim px-4 py-3 md:static md:px-6">
        <div>
          <div className="font-mono text-[10px] font-semibold uppercase tracking-[0.22em] text-primary">LIVE / mesh.log</div>
          <h1 className="mt-1 font-headline text-2xl font-semibold text-on-surface">tail -f</h1>
        </div>
        <div className="text-right font-mono text-[11px] leading-5 text-outline">
          {feedEvents.length} events<br />
          <span className="text-outline">select a peer to chat ↳</span>
        </div>
      </div>
      <div className="min-h-0 flex-1 bg-surface-dim px-4 py-3 md:overflow-y-auto md:px-5">
        {feedEvents.length === 0 ? (
          <div className="py-14 text-center font-mono text-xs leading-6 text-outline">
            <div className="text-on-surface-variant">&gt; no mesh events yet</div>
            send a message to start the log
          </div>
        ) : (
          feedEvents.map((event) => (
            <EventRow
              key={event.id}
              event={event}
              apiBase={apiBase}
              onPickPeer={pickPeerByName}
            />
          ))
        )}
        <div ref={bottomRef} />
      </div>
    </>
  );
}

function EventRow({
  event,
  apiBase,
  onPickPeer,
}: {
  event: Event;
  apiBase: string;
  onPickPeer: (name?: string) => void;
}) {
  const route = event.type === "broadcast" ? "=>" : event.type === "response" ? "↳" : "->";
  const color =
    event.status === "error"
      ? "text-error"
      : event.type === "query"
      ? "text-primary-fixed"
      : event.type === "response"
      ? "text-secondary"
      : event.type === "notification"
      ? "text-tertiary-fixed-dim"
      : "text-info";
  const to = event.type === "broadcast" ? "* (all)" : event.to || "—";
  const fromLabel = event.from || "unknown";
  const fromClickable = Boolean(event.from);
  const toClickable = Boolean(event.to);

  if (isLifecycleEvent(event)) {
    const { verb, detail } = lifecycleSummary(event);
    const name = event.peer_name || event.display_name || event.peer || event.peer_id || "peer";
    return (
      <div className="grid grid-cols-[62px_1fr] gap-3 border-b border-border-faint/70 py-1.5 font-mono text-xs leading-5">
        <span className="text-outline tabular-nums">{formatTime(event.timestamp)}</span>
        <span className="min-w-0 break-words text-outline [overflow-wrap:anywhere]">
          {verb}{" "}
          <button onClick={() => onPickPeer(name)} className="text-on-surface-variant">
            {name}
          </button>
          {detail ? <span> · {detail}</span> : null}
        </span>
      </div>
    );
  }

  if (event.type === "ack") {
    return <ThreadRow event={event} verb="ack" text={event.text || ackSummary(event)} apiBase={apiBase} onPickPeer={onPickPeer} />;
  }

  if (event.type === "ask_delegated") {
    return <ThreadRow event={event} verb="⇢" text={delegationSummary(event)} apiBase={apiBase} onPickPeer={onPickPeer} />;
  }

  return (
    <div className="border-b border-border-faint/70 py-1.5 font-mono text-xs leading-5 md:grid md:grid-cols-[62px_minmax(70px,120px)_18px_minmax(70px,120px)_1fr] md:gap-3">
      <div className="flex items-center gap-2 md:contents">
        <span className="shrink-0 text-outline tabular-nums">{formatTime(event.timestamp)}</span>
        <ActorLabel
          label={fromLabel}
          clickable={fromClickable}
          className={color}
          onClick={() => onPickPeer(event.from)}
        />
        <span className="shrink-0 text-center text-outline">{route}</span>
        <ActorLabel
          label={to}
          clickable={toClickable}
          className="text-primary-fixed"
          onClick={() => onPickPeer(event.to)}
        />
      </div>
      <span className={cn("mt-0.5 block min-w-0 break-words [overflow-wrap:anywhere] md:mt-0", event.status === "error" ? "text-error" : "text-on-surface-variant")}>
        {event.text || ""}
        <AttachmentChips attachments={event.attachments} apiBase={apiBase} />
      </span>
    </div>
  );
}

/** One verb plus optional detail per lifecycle event type; the peer name is rendered by the caller. */
function lifecycleSummary(event: Event): { verb: string; detail?: string } {
  const joined = (...parts: (string | undefined)[]) => parts.filter(Boolean).join(" · ") || undefined;
  switch (event.type) {
    case "peer_online":
      return { verb: "online" };
    case "peer_offline":
      return { verb: "offline", detail: event.reason };
    case "peer_status":
      return { verb: "status", detail: event.status };
    case "status_change":
      return { verb: "status", detail: event.new_status };
    case "peer_reaped":
      return { verb: "reaped", detail: joined(event.backend, event.path, event.reason) };
    case "peer_contradiction":
      return { verb: "contradiction", detail: joined(event.severity, event.code, event.detail) };
    case "peer_updated":
      return { verb: "updated", detail: joined(event.source, event.addressable === false ? "no input" : undefined, event.addressable_reason) };
    case "peer_renamed":
      return { verb: "renamed", detail: event.old_name ? `${event.old_name} → ${event.new_name}` : event.new_name };
    case "offline_peer_still_has_runtime_evidence":
      return { verb: "spared", detail: joined("offline past eviction cutoff, runtime evidence remains", event.agent_pid ? `pid ${event.agent_pid}` : undefined) };
    case "peer_not_addressable":
      return {
        verb: "no input",
        detail: joined(event.reason, `${event.asks_closed ?? 0} ask(s) closed`, `${event.deliveries_dropped ?? 0} queued dropped`),
      };
    default:
      return { verb: event.type };
  }
}

/** A step on an ask thread between two peers: an ack, or a hand-off. */
function ThreadRow({
  event,
  verb,
  text,
  apiBase,
  onPickPeer,
}: {
  event: Event;
  verb: string;
  text: string;
  apiBase: string;
  onPickPeer: (name?: string) => void;
}) {
  return (
    <div className="border-b border-border-faint/70 py-1.5 font-mono text-xs leading-5 md:grid md:grid-cols-[62px_minmax(70px,120px)_18px_minmax(70px,120px)_1fr] md:gap-3">
      <div className="flex items-center gap-2 md:contents">
        <span className="shrink-0 text-outline tabular-nums">{formatTime(event.timestamp)}</span>
        <ActorLabel
          label={event.from || "unknown"}
          clickable={Boolean(event.from)}
          className="text-secondary"
          onClick={() => onPickPeer(event.from)}
        />
        <span className="shrink-0 text-center text-outline">{verb}</span>
        <ActorLabel
          label={event.to || "—"}
          clickable={Boolean(event.to)}
          className="text-primary-fixed"
          onClick={() => onPickPeer(event.to)}
        />
      </div>
      <span className="mt-0.5 block min-w-0 break-words text-on-surface-variant [overflow-wrap:anywhere] md:mt-0">
        {text}
        <AttachmentChips attachments={event.attachments} apiBase={apiBase} />
      </span>
    </div>
  );
}

function delegationSummary(event: Event): string {
  const cid = event.correlation_id ? ` #${event.correlation_id}` : "";
  return [`delegated${cid}`, event.asker ? `asked by @${event.asker}` : undefined, event.note].filter(Boolean).join(" · ");
}

function ackSummary(event: Event): string {
  const cid = event.correlation_id ? ` #${event.correlation_id}` : "";
  if (event.has_message || event.has_attachments) {
    return `ack${cid} replied`;
  }
  if (event.delivered) {
    return `ack${cid} delivered`;
  }
  return `ack${cid} closed`;
}

function ActorLabel({
  label,
  clickable,
  className,
  onClick,
}: {
  label: string;
  clickable: boolean;
  className: string;
  onClick: () => void;
}) {
  if (!clickable) {
    return <span className="min-w-0 truncate text-left text-outline">{label}</span>;
  }
  return (
    <button onClick={onClick} className={cn("min-w-0 truncate text-left", className)}>
      {label}
    </button>
  );
}

export function AttachmentChips({
  attachments,
  apiBase,
}: {
  attachments?: AttachmentRef[];
  apiBase: string;
}) {
  if (!attachments || attachments.length === 0) return null;
  return (
    <span className="mt-1 flex flex-wrap gap-1.5">
      {attachments.map((attachment, index) => {
        const label = attachment.filename || attachment.path?.split("/").pop() || attachment.id || "attachment";
        const href = attachment.id ? `${apiBase}/attachments/${encodeURIComponent(attachment.id)}` : undefined;
        const chip = (
          <span className="inline-flex max-w-56 items-center gap-1 truncate border border-border-faint bg-surface-container-low px-1.5 py-0.5 text-[10px] text-outline">
            <Paperclip className="h-3 w-3 shrink-0" aria-hidden="true" />
            <span className="truncate">{label}</span>
          </span>
        );
        return href ? (
          <a key={`${attachment.id}-${index}`} href={href} className="hover:text-on-surface">
            {chip}
          </a>
        ) : (
          <span key={`${label}-${index}`}>{chip}</span>
        );
      })}
    </span>
  );
}
