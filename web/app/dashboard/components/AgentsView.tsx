"use client";

// The Agents tab, as the app has it (ios PeersView): the orchestrator pinned
// on top, then one collapsible section per circle (or per machine, once the
// mesh spans several: rfcs/machines.md); each row a monogram with
// its state, the name, one status line and its needs-you and unread counts
// (the daemon's, as Chat's switcher shows them). The header carries Machines
// and Settings, and a "⋯" menu with what only the web can do (spawn,
// broadcast). Opening a row shows the agent's work; j/k and the arrows move.

import { useEffect, useMemo, useRef, useState } from "react";
import { ChevronDown, ChevronRight, MoreHorizontal, Search, Server, Settings } from "lucide-react";
import { cn, newerFirst, runtimeName, timeAgo } from "../lib/utils";
import type { Peer } from "../types";
import type { ConversationRow } from "../lib/conversation";
import { isAgent, targetOf } from "../lib/machines";
import { changesSpoken, noChanges, type ChangesByPeer, type SessionChanges } from "../lib/changes";
import { Counts } from "./ChatView";
import { ChangeCounts } from "./ChangeCounts";
import { peerName } from "../types";
import { EmptyState } from "../../ui";

/** What an agent is doing, as one word or two. */
export function activityLabel(peer: Peer): string {
  if (peer.status === "offline") return "Offline";
  switch (peer.turn_state) {
    case "working":
      return "Working";
    case "awaiting_input":
      return "Awaiting input";
    case "pending_first_turn":
      return "Starting";
  }
  return peer.status === "busy" ? "Busy" : "Online";
}

/** Sort rank inside a section: working, awaiting input, online, busy, offline. */
function rank(peer: Peer): number {
  if (peer.status === "offline") return 4;
  if (peer.turn_state === "working") return 0;
  if (peer.turn_state === "awaiting_input") return 1;
  return peer.status === "busy" ? 3 : 2;
}

function byRank(a: Peer, b: Peer): number {
  return rank(a) - rank(b) || newerFirst(a.last_seen, b.last_seen) || peerName(a).localeCompare(peerName(b));
}

/** A circle's name for a person: a bare number is a tmux session. */
export function circleTitle(circle: string): string {
  if (!circle) return "Default";
  return /^\d+$/.test(circle) ? `Session ${circle}` : circle;
}

export interface AgentSection {
  key: string;
  title: string;
  peers: Peer[];
  collapsible: boolean;
  /** The machine this section's title names, if it names one. */
  machine?: string;
  /** Set when the title names a circle that is local only (circle_shared false). */
  localOnly?: boolean;
}

export type GroupBy = "circle" | "machine";

/** Where an agent runs, as a machine id: the machine its row was read from,
 *  else the one answering (selfId; "" when /machines is missing: none). Never
 *  the row's machine field, which is its host's name. */
export function machineOf(p: Peer, selfId = ""): string {
  return p.readOn ?? selfId;
}

/** The machines a list of agents runs on, sorted. */
export function machinesOf(peers: Peer[], selfId = ""): string[] {
  return [...new Set(peers.map((p) => machineOf(p, selfId)).filter(Boolean))].sort((a, b) => a.localeCompare(b));
}

/**
 * The orchestrator pinned, then one section per circle, or per machine; a
 * single section reads "All agents". A circle is the team, a machine is where
 * an agent runs (rfcs/machines.md).
 */
export function agentSections(peers: Peer[], by: GroupBy = "circle", selfId = ""): AgentSection[] {
  const orchestrators = peers.filter((p) => p.role === "orchestrator").sort(byRank);
  const rest = peers.filter((p) => p.role !== "orchestrator");
  const keyOf = (p: Peer) => (by === "machine" ? machineOf(p, selfId) || "unknown" : p.circle || "default");
  const titleOf = (key: string) => (by === "machine" ? key : circleTitle(key));
  const groups = new Map<string, Peer[]>();
  for (const p of rest) {
    const list = groups.get(keyOf(p)) ?? [];
    list.push(p);
    groups.set(keyOf(p), list);
  }
  const sections: AgentSection[] = [];
  if (orchestrators.length > 0) sections.push({ key: "orchestrator", title: "Orchestrator", peers: orchestrators, collapsible: false });
  const keys = [...groups.keys()].sort((a, b) => titleOf(a).localeCompare(titleOf(b), undefined, { numeric: true }));
  for (const key of keys) {
    sections.push({
      key: `${by}:${key}`,
      title: keys.length === 1 ? "All agents" : titleOf(key),
      peers: (groups.get(key) ?? []).sort(byRank),
      collapsible: keys.length > 1,
      machine: by === "machine" && keys.length > 1 ? key : undefined,
      // Only a title that names a circle carries its badge; absent circle_shared is unknown, so no badge.
      localOnly: by === "circle" && keys.length > 1 && groups.get(key)?.[0]?.circle_shared === false,
    });
  }
  return sections;
}

const GROUP_KEY = "repowire.agents.groupBy";

function readGroupBy(): GroupBy {
  try {
    return window.localStorage.getItem(GROUP_KEY) === "machine" ? "machine" : "circle";
  } catch {
    return "circle";
  }
}

export function AgentsView({
  peers,
  rows = [],
  changes = {},
  onOpen,
  onMachines,
  onSettings,
  onSpawn,
  onBroadcast,
  selfId = "",
  loaded = true,
}: {
  peers: Peer[];
  /** False until the first read of the agents has landed: the list is not
   *  "no agents yet" before anyone has looked. */
  loaded?: boolean;
  /** The machine answering (GET /machines self): home's agents run there. "" without /machines. */
  selfId?: string;
  /** The conversation rows: each agent's needs-you and unread counts. */
  rows?: ConversationRow[];
  /** Each live agent's lines changed this session, by peer id (GET /peers/changes). */
  changes?: ChangesByPeer;
  onOpen: (peer: Peer) => void;
  /** Opens the Machines page; absent on a daemon without GET /machines. */
  onMachines?: () => void;
  onSettings: () => void;
  onSpawn: () => void;
  onBroadcast: () => void;
}) {
  const [query, setQuery] = useState("");
  const [collapsed, setCollapsed] = useState<Set<string>>(new Set());
  const [groupChoice, setGroupChoice] = useState<GroupBy>(readGroupBy);
  const pickGroup = (next: GroupBy) => {
    setGroupChoice(next);
    try {
      window.localStorage.setItem(GROUP_KEY, next);
    } catch {
      // Private mode: the choice lasts this visit.
    }
  };

  // Each agent's counts (an agent on another machine matched by its parts,
  // never an id).
  const counts = useMemo(() => {
    const map = new Map<string, { asks: number; unread: number }>();
    for (const peer of peers) {
      const elsewhere = targetOf(peer);
      const row = rows.find((r) => r.peer !== "*" && isAgent(r.peer, r.remote, peer.peer_id, elsewhere));
      if (row) map.set(peer.peer_id, { asks: row.open_asks_count, unread: row.unread_count });
    }
    return map;
  }, [rows, peers]);
  const list = useRef<HTMLDivElement>(null);
  const move = (e: React.KeyboardEvent<HTMLDivElement>) => {
    const down = e.key === "j" || e.key === "ArrowDown";
    const up = e.key === "k" || e.key === "ArrowUp";
    if (!down && !up) return;
    const tag = (e.target as HTMLElement).tagName;
    if (tag === "INPUT" || tag === "TEXTAREA") return;
    const rowsEls = Array.from(list.current?.querySelectorAll<HTMLButtonElement>("[data-agent-row]") ?? []);
    if (rowsEls.length === 0) return;
    e.preventDefault();
    const at = rowsEls.indexOf(document.activeElement as HTMLButtonElement);
    const next = at < 0 ? 0 : Math.max(0, Math.min(rowsEls.length - 1, at + (down ? 1 : -1)));
    rowsEls[next].focus();
  };

  const shown = useMemo(() => {
    const term = query.trim().toLowerCase();
    if (!term) return peers;
    return peers.filter((p) =>
      [
        p.name,
        p.display_name,
        p.label ?? "",
        p.metadata?.agent_nickname ?? "",
        p.description ?? "",
        p.circle,
        circleTitle(p.circle),
        machineOf(p, selfId),
        p.backend ?? "",
        runtimeName(p.backend),
        p.model ?? "",
        p.path,
        String(p.metadata?.branch ?? ""),
      ]
        .join(" ")
        .toLowerCase()
        .includes(term),
    );
  }, [peers, query, selfId]);
  // Machines matter only once there are several: one machine shows as before.
  const multiMachine = machinesOf(peers, selfId).length > 1;
  const groupBy: GroupBy = multiMachine ? groupChoice : "circle";
  const sections = agentSections(shown, groupBy, selfId);

  const toggle = (key: string) =>
    setCollapsed((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });

  return (
    <div className="flex min-h-0 flex-1 flex-col" data-testid="agents-view">
      <div className="sticky top-[var(--topbar-offset)] z-10 space-y-2 border-b border-border-faint bg-surface-dim px-4 py-3 md:static md:px-6">
        <div className="flex items-center gap-2">
          <h1 className="flex-1 font-headline text-2xl font-semibold text-on-surface">Agents</h1>
          {onMachines && (
            <HeaderButton label="Machines" onClick={onMachines}>
              <Server className="h-4 w-4" />
            </HeaderButton>
          )}
          <HeaderButton label="Settings" onClick={onSettings}>
            <Settings className="h-4 w-4" />
          </HeaderButton>
          <MoreMenu onSpawn={onSpawn} onBroadcast={onBroadcast} />
        </div>
        <label className="flex items-center gap-2 rounded-md border border-border bg-surface px-2.5 py-1.5">
          <Search className="h-4 w-4 shrink-0 text-outline" />
          <input
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="Search agents"
            aria-label="Search agents"
            className="min-w-0 flex-1 bg-transparent text-sm text-on-surface outline-none placeholder:text-outline"
          />
        </label>
        {multiMachine && (
          <div role="radiogroup" aria-label="Group agents by" className="flex w-fit overflow-hidden rounded-md border border-border font-mono text-[10px] uppercase tracking-[0.14em]">
            {(["circle", "machine"] as const).map((g) => (
              <button
                key={g}
                role="radio"
                aria-checked={groupBy === g}
                onClick={() => pickGroup(g)}
                className={cn("px-2.5 py-1", groupBy === g ? "bg-surface-container-high text-on-surface" : "text-outline hover:text-on-surface")}
              >
                By {g}
              </button>
            ))}
          </div>
        )}
      </div>

      <div ref={list} onKeyDown={move} className="min-h-0 flex-1 overflow-y-auto">
        {sections.length === 0 && !loaded && !query ? (
          <EmptyState icon={<Search className="h-5 w-5" />} title="reading agents">
            the list appears once the daemon answers
          </EmptyState>
        ) : sections.length === 0 ? (
          <EmptyState icon={<Search className="h-5 w-5" />} title={query ? "no agents match" : "no agents yet"}>
            {query ? "try another name, circle or description" : "start an agent session and it shows up here"}
          </EmptyState>
        ) : (
          sections.map((section) => {
            const isCollapsed = section.collapsible && collapsed.has(section.key);
            const working = section.peers.filter((p) => p.status !== "offline" && p.turn_state === "working").length;
            return (
              <section key={section.key} aria-label={section.title}>
                <button
                  onClick={section.collapsible ? () => toggle(section.key) : undefined}
                  disabled={!section.collapsible}
                  aria-expanded={section.collapsible ? !isCollapsed : undefined}
                  className="flex w-full items-center gap-1.5 border-b border-border-faint bg-surface-container-low px-4 py-1.5 text-left font-mono text-[10px] font-semibold uppercase tracking-[0.16em] text-outline md:px-6"
                >
                  {section.collapsible ? isCollapsed ? <ChevronRight className="h-3 w-3" /> : <ChevronDown className="h-3 w-3" /> : null}
                  <span className="flex flex-1 items-center gap-2">
                    {section.title}
                    {section.localOnly && <LocalOnly />}
                  </span>
                  {working > 0 && <span className="normal-case tracking-normal">{working} working</span>}
                  <span className="tabular-nums">{section.peers.length}</span>
                </button>
                {!isCollapsed && (
                  <ul>
                    {section.peers.map((peer) => (
                      <li key={peer.peer_id}>
                        <AgentRow
                          peer={peer}
                          counts={counts.get(peer.peer_id) ?? null}
                          changes={changes[peer.peer_id]}
                          // Several orchestrators look alike: name their circle.
                          circle={section.key === "orchestrator" && section.peers.length > 1 ? circleTitle(peer.circle) : null}
                          onOpen={() => onOpen(peer)}
                        />
                      </li>
                    ))}
                  </ul>
                )}
              </section>
            );
          })
        )}
      </div>
    </div>
  );
}

function HeaderButton({ label, onClick, expanded, children }: { label: string; onClick: () => void; expanded?: boolean; children: React.ReactNode }) {
  return (
    <button
      onClick={onClick}
      aria-label={label}
      aria-haspopup={expanded === undefined ? undefined : "menu"}
      aria-expanded={expanded}
      title={label}
      className="flex h-8 w-8 items-center justify-center rounded-full border border-border text-outline transition-colors hover:bg-surface-container-high hover:text-on-surface"
    >
      {children}
    </button>
  );
}

function MoreMenu({ onSpawn, onBroadcast }: { onSpawn: () => void; onBroadcast: () => void }) {
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!open) return;
    const close = (e: MouseEvent) => {
      if (ref.current && !ref.current.contains(e.target as Node)) setOpen(false);
    };
    const escape = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpen(false);
    };
    document.addEventListener("mousedown", close);
    document.addEventListener("keydown", escape);
    return () => {
      document.removeEventListener("mousedown", close);
      document.removeEventListener("keydown", escape);
    };
  }, [open]);
  const item = (label: string, run: () => void) => (
    <button
      role="menuitem"
      onClick={() => {
        setOpen(false);
        run();
      }}
      className="block w-full px-3 py-2 text-left text-sm text-on-surface hover:bg-surface-container-high"
    >
      {label}
    </button>
  );
  return (
    <div ref={ref} className="relative">
      <HeaderButton label="More" expanded={open} onClick={() => setOpen((v) => !v)}>
        <MoreHorizontal className="h-4 w-4" />
      </HeaderButton>
      {open && (
        <div role="menu" aria-label="More" className="absolute right-0 z-20 mt-2 w-52 overflow-hidden rounded-lg border border-border bg-surface shadow-lg">
          {item("Spawn an agent…", onSpawn)}
          {item("Broadcast to the mesh…", onBroadcast)}
        </div>
      )}
    </div>
  );
}

function initials(name: string): string {
  const parts = name.replace(/^@/, "").split(/[-_.\s]+/).filter(Boolean);
  return ((parts[0]?.[0] ?? "?") + (parts[1]?.[0] ?? "")).toUpperCase();
}

function AgentRow({
  peer,
  counts,
  changes,
  circle,
  onOpen,
}: {
  peer: Peer;
  counts: { asks: number; unread: number } | null;
  changes?: SessionChanges;
  circle: string | null;
  onOpen: () => void;
}) {
  // Its name as the daemon gives it: one on another machine already says
  // where ("Bob on desk", bob@desk); this machine's rows add nothing.
  const name = peerName(peer);
  const offline = peer.status === "offline";
  const working = !offline && peer.turn_state === "working";
  const asks = counts?.asks ?? 0;
  const asking = asks > 0 || (!offline && peer.turn_state === "awaiting_input");
  let line: string;
  if (peer.addressable === false) {
    line = `Can't take messages${peer.addressable_reason ? `: ${peer.addressable_reason}` : ""}`;
  } else if (working || (!offline && peer.turn_state === "awaiting_input")) {
    line = [activityLabel(peer), peer.description].filter(Boolean).join(" · ");
  } else if (offline) {
    line = peer.last_seen ? `Last seen ${timeAgo(peer.last_seen)}` : "Offline";
  } else {
    line = peer.description || activityLabel(peer);
  }
  if (!offline && peer.handover_pending_since) line = `${line} · Hook handover stalled`;
  if (circle) line = `${circle} · ${line}`;
  const changed = noChanges(changes) ? null : changes!;
  return (
    <button
      onClick={onOpen}
      data-agent-row
      aria-label={`Open ${name}: ${line}${changed ? `, ${changesSpoken(changed)}` : ""}${asks > 0 ? `, ${asks} need${asks === 1 ? "s" : ""} you` : ""}`}
      className="flex w-full items-center gap-3 border-b border-border-faint px-4 py-2.5 text-left transition-colors hover:bg-surface-container-high md:px-6"
    >
      <span className="relative shrink-0">
        <span className={cn("flex h-9 w-9 items-center justify-center rounded-full bg-surface-container-high font-mono text-xs font-bold", offline ? "text-outline" : "text-on-surface")}>
          {initials(name)}
        </span>
        {working ? (
          <span data-testid="badge-working" className="absolute -bottom-0.5 -right-0.5 h-3.5 w-3.5 animate-pulse rounded-full bg-primary ring-2 ring-surface" title="Working" />
        ) : asking ? (
          <span data-testid="badge-asking" className="absolute -bottom-1 -right-1 flex h-4 w-4 items-center justify-center rounded-full bg-warning text-[9px] font-bold text-surface ring-2 ring-surface" title="Needs you">
            ?
          </span>
        ) : !offline ? (
          <span data-testid="badge-online" className="absolute -bottom-0.5 -right-0.5 h-3 w-3 rounded-full bg-success ring-2 ring-surface" title="Online" />
        ) : null}
      </span>
      <span className="min-w-0 flex-1">
        <span className={cn("block truncate text-sm font-semibold", offline ? "text-outline" : "text-on-surface")}>
          {name}
        </span>
        <span className="line-clamp-2 text-xs text-outline">
          {line}
          {changed && (
            <>
              {" · "}
              <ChangeCounts changes={changed} />
            </>
          )}
        </span>
      </span>
      {counts && <Counts asks={counts.asks} unread={counts.unread} />}
      {peer.backend && (
        <span data-testid="agent-runtime" className="shrink-0 text-[11px] text-outline">{runtimeName(peer.backend)}</span>
      )}
    </button>
  );
}

/** A reserved circle stays on its machine (rfcs/machines.md). */
export function LocalOnly() {
  return (
    <span
      data-testid="local-only"
      title="A reserved circle: its agents don't share it with your other machines. Name the tmux session to share it."
      className="rounded-full border border-border px-1.5 py-px font-mono text-[9px] normal-case tracking-normal text-outline"
    >
      local only
    </span>
  );
}
