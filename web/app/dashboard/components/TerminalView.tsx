"use client";

// An agent's terminal, read-only (#665 step 1), as the app's TerminalView: the
// daemon streams the proven tmux pane while someone is looking, and says why
// in plain words when it cannot (no pane, another machine, ...).

import { useEffect, useState } from "react";
import { ArrowLeft, Loader2, TerminalSquare } from "lucide-react";
import { cn, timeAgo } from "../lib/utils";
import { fetchOn, onMachine } from "../lib/machines";
import { EmptyState } from "../../ui";
import type { Peer } from "../types";
import { peerLabel, peerName } from "../types";

interface PaneCapture {
  pane_id: string;
  cols: number;
  rows: number;
  captured_at: string;
  text: string;
}

interface PaneRefusal {
  error: string;
  hint?: string;
}

const REFUSAL_TITLE: Record<string, string> = {
  missing_pane: "No terminal",
  too_many_viewers: "Too many viewers",
  too_large: "Too large to show",
  unsupported: "Update Repowire",
  machine_offline: "Machine offline",
  machine_mismatch: "Another machine",
};

export function TerminalView({
  peer,
  apiBase,
  machine,
  onBack,
}: {
  peer: Peer;
  apiBase: string;
  /** The agent's machine, when not the one answering: the pane is read there (the header; its stream with ?machine=, as EventSource can't send one). */
  machine?: string;
  onBack: () => void;
}) {
  const [capture, setCapture] = useState<PaneCapture | null>(null);
  const [refusal, setRefusal] = useState<PaneRefusal | null>(null);
  const [live, setLive] = useState(false);

  useEffect(() => {
    const url = `${apiBase}/peers/${encodeURIComponent(peer.peer_id)}/pane`;
    let closed = false;
    let source: EventSource | null = null;
    const take = (data: PaneCapture | PaneRefusal) => {
      if ("error" in data) {
        setRefusal(data);
        setLive(false);
        source?.close();
      } else {
        setCapture(data);
        setRefusal(null);
      }
    };
    // A snapshot at once, then the stream while the view is open.
    void fetchOn(url, machine)
      .then(async (res) => {
        const body = await res.json().catch(() => null);
        if (closed) return;
        if (!body) {
          // A daemon from before the pane view answers with plain text.
          take({ error: "unsupported", hint: "This laptop's Repowire has no terminal view yet. Update it to see the pane." });
          return;
        }
        if (!res.ok && typeof body.error !== "string") {
          // Auth, or the relay with the laptop away: the daemon's own words.
          take({ error: "unavailable", hint: typeof body.detail === "string" ? body.detail : `Error ${res.status}` });
          return;
        }
        // Another machine that went away: say which, as the thread does.
        take(
          body.error === "machine_offline"
            ? { error: "machine_offline", hint: `${machine ?? "That machine"} is offline.` }
            : body.error === "machine_mismatch"
              ? { error: "machine_mismatch", hint: `This dashboard talks to one machine directly; open it through the relay to see ${machine ?? "that machine"}'s terminal.` }
              : body,
        );
        if (!res.ok || typeof EventSource === "undefined") return;
        source = new EventSource(onMachine(`${url}/stream`, machine));
        source.onopen = () => setLive(true);
        source.onmessage = (e) => {
          try {
            take(JSON.parse(e.data));
          } catch {
            // a malformed frame is skipped; the next one replaces it
          }
        };
        source.onerror = () => setLive(false);
      })
      .catch(() => {
        if (!closed) setRefusal({ error: "unreachable", hint: "The daemon did not answer." });
      });
    return () => {
      closed = true;
      source?.close();
    };
  }, [apiBase, peer.peer_id, machine]);

  return (
    <div className="flex min-h-0 flex-1 flex-col" data-testid="terminal-view">
      <div className="sticky top-[var(--topbar-offset)] z-10 flex items-center gap-3 border-b border-border-faint bg-surface-dim px-4 py-3 md:static md:px-6">
        <button onClick={onBack} aria-label="Back to the thread" className="flex h-8 w-8 items-center justify-center rounded-full text-outline hover:bg-surface-container-high hover:text-on-surface">
          <ArrowLeft className="h-4 w-4" />
        </button>
        <div className="min-w-0 flex-1">
          <h2 className="truncate text-sm font-semibold text-on-surface">Terminal · {peerName(peer)}</h2>
          <p className="font-mono text-[10px] text-outline">
            {live ? "live" : capture ? `snapshot ${timeAgo(capture.captured_at) ?? ""}` : "read-only"}
          </p>
        </div>
        <span className={cn("h-2 w-2 rounded-full", live ? "bg-success" : "bg-outline/50")} aria-hidden="true" />
      </div>
      {refusal ? (
        <div className="flex-1">
          <EmptyState icon={<TerminalSquare className="h-5 w-5" />} title={REFUSAL_TITLE[refusal.error] ?? "Terminal unavailable"}>
            {refusal.hint ?? refusal.error}
          </EmptyState>
        </div>
      ) : capture ? (
        <pre aria-label="Terminal output" className="min-h-0 flex-1 overflow-auto bg-surface-container-lowest p-4 font-mono text-[12px] leading-[1.35] text-on-surface">
          {capture.text}
        </pre>
      ) : (
        <div className="flex-1">
          <EmptyState icon={<Loader2 className="h-5 w-5 animate-spin" />} title="loading">reading the pane</EmptyState>
        </div>
      )}
    </div>
  );
}
