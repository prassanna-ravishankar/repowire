"use client";

import { useEffect, useRef, useState } from "react";
import { Forward } from "lucide-react";
import { cn } from "../lib/utils";
import { sendConversation } from "../lib/conversation";
import { noAddressText } from "../lib/machines";
import { plainPreview } from "../lib/plain";

/** An agent an item can be forwarded to. */
export interface ForwardTarget {
  peer_id: string;
  /** Its handle (display name, name@machine elsewhere): for outcomes. */
  name: string;
  /** The name a person reads (the daemon's label), when there is one: for the list. */
  label?: string;
  /** Where the forward goes, as its daemon gives it (sendAddress); null: an
   *  agent on another machine whose machine gave no address. Listed, not offered. */
  to: string | null;
}

/** The "forward" action under an item, the same in every view. */
export function ForwardButton({ excerpt, onClick }: { excerpt: string; onClick: () => void }) {
  return (
    <button onClick={onClick} aria-label={`Forward: ${plainPreview(excerpt, 40)}`} className="mt-1 inline-flex items-center gap-1 font-mono text-[10px] uppercase tracking-[0.12em] text-outline hover:text-on-surface">
      <Forward className="h-3 w-3" /> forward
    </button>
  );
}

/**
 * Forward, as in email: pick an agent and add a note. An open ask you hold is
 * handed to them (its answer still goes to whoever asked, and you get a
 * copy); anything else is sent on, quoted, as a new message.
 */
export function ForwardPanel({
  itemId,
  fromPeer,
  apiBase,
  agents,
  onDone,
}: {
  /** The item to forward: an inbox (inb-) or message (msg-) id. */
  itemId: string;
  /** The agent it came from (its peer_id), not the default: forwarding back is rare. */
  fromPeer?: string;
  apiBase: string;
  agents: ForwardTarget[];
  onDone: () => void;
}) {
  const sendable = agents.filter((a) => a.to !== null);
  const others = sendable.filter((a) => a.peer_id !== fromPeer);
  const [pick, setPick] = useState(others[0]?.peer_id ?? sendable[0]?.peer_id ?? "");
  const target = sendable.find((a) => a.peer_id === pick);
  const to = target?.to ?? null;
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
    const result = await sendConversation(apiBase, { text: note.trim(), to, forward: itemId });
    setSending(false);
    if (!result.ok) {
      setStatus({ ok: false, message: result.error ?? "forward failed" });
      return;
    }
    const name = target?.name ?? to;
    setStatus({
      ok: true,
      message: result.kept_ask
        ? `Copy sent to @${name}; still yours to answer`
        : result.forwarded === "delegated"
          ? `Handed to @${name}; you'll get a copy of the answer`
          : `Forwarded to @${name}`,
    });
  };
  return (
    <div role="group" aria-label="Forward" className="mt-2 space-y-2 rounded border border-border-faint bg-surface p-2">
      <label className="flex items-center gap-2 font-mono text-[11px] text-outline">
        to
        <select value={pick} onChange={(e) => setPick(e.target.value)} aria-label="Forward to" className="min-w-0 flex-1 rounded border border-border bg-surface px-2 py-1 text-sm text-on-surface">
          {agents.map((a) => (
            <option key={a.peer_id} value={a.peer_id} disabled={a.to === null}>
              {a.to === null ? noAddressText(a.label ?? `@${a.name}`) : (a.label ?? `@${a.name}`)}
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
