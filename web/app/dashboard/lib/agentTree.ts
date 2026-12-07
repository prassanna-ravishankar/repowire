"use client";

// An agent's work as a tree (turn → tool calls → subagents), read from the
// daemon's timeline (GET /peers/{id}/timeline). The daemon groups the tree;
// this only reads, refetches on the agent's chat events, and summarises.

import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { fetchOn } from "./machines";
import type { Provenance } from "./provenance";

export type CallStatus = "running" | "done" | "failed";

export interface Subagent {
  id: string;
  type?: string;
  description?: string;
  status: CallStatus;
  started_at?: string;
  ended_at?: string;
  text: string;
  tool_calls: ToolCall[];
}

export interface ToolCall {
  id?: string;
  name: string;
  /** An MCP call's server and tool (absent for a built-in tool, and from older daemons). */
  server?: string;
  tool?: string;
  input: string;
  /** Absent on a turn only a live event recorded: read as done. */
  status?: CallStatus;
  error?: string;
  started_at?: string;
  ended_at?: string;
  subagent?: Subagent;
}

export interface TimelineItem {
  id: string;
  kind: "turn" | "delta_group";
  source: "history" | "realtime";
  timestamp: string;
  session_id: string;
  turn_id: string;
  role: "user" | "assistant";
  text: string;
  tool_calls: ToolCall[];
  provenance?: Provenance;
}

export interface Timeline {
  items: TimelineItem[];
  status: string | null;
  message: string | null;
  loading: boolean;
  error: string | null;
  /** The cursor of the next older page (the daemon's next_before), or null. */
  older: string | null;
}

export function statusOf(call: { status?: CallStatus }): CallStatus {
  return call.status ?? "done";
}

/** Milliseconds between two times; to now while running. null if unknown. */
export function elapsed(started?: string, ended?: string, now: number = Date.now()): number | null {
  if (!started) return null;
  const start = Date.parse(started);
  const end = ended ? Date.parse(ended) : now;
  if (Number.isNaN(start) || Number.isNaN(end)) return null;
  return Math.max(0, end - start);
}

/** "0.4s", "12s", "3m 05s", "1h 02m". */
export function duration(ms: number | null): string {
  if (ms === null) return "";
  if (ms < 100) return "<0.1s";
  if (ms < 1000) return `${(ms / 1000).toFixed(1)}s`;
  const s = Math.floor(ms / 1000);
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m ${String(s % 60).padStart(2, "0")}s`;
  return `${Math.floor(m / 60)}h ${String(m % 60).padStart(2, "0")}m`;
}

/** A summary's duration: seconds under a minute, then "3m", "1h 02m". */
export function shortDuration(ms: number): string {
  const s = Math.floor(Math.max(0, ms) / 1000);
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m`;
  return `${Math.floor(m / 60)}h ${String(m % 60).padStart(2, "0")}m`;
}

/** "6 tools · 1 subagent": a zero part is left out. */
export function toolCounts(tools: number, subagents: number): string {
  const parts: string[] = [];
  if (tools > 0) parts.push(`${tools} tool${tools === 1 ? "" : "s"}`);
  if (subagents > 0) parts.push(`${subagents} subagent${subagents === 1 ? "" : "s"}`);
  return parts.join(" · ");
}

/** A turn's top-level calls and how many started a subagent, as the summary line counts them. */
export function ownCounts(calls: ToolCall[]): { tools: number; subagents: number } {
  return { tools: calls.length, subagents: calls.filter((call) => call.subagent).length };
}

const SUMMARY_KEYS = ["command", "cmd", "file_path", "path", "pattern", "description", "url", "query", "prompt", "peer_name", "skill"];

/**
 * What a call was about, in one line: the input's telling field (a command,
 * a file's name, a pattern, a description), else the input itself. The daemon
 * caps input at 300 characters, so it may be cut JSON: fields are read by
 * pattern when it does not parse.
 */
export function callSummary(input: string): string {
  const text = input.trim();
  if (!text.startsWith("{")) return text;
  let fields: Record<string, unknown> | null = null;
  try {
    fields = JSON.parse(text) as Record<string, unknown>;
  } catch {
    fields = null;
  }
  for (const key of SUMMARY_KEYS) {
    let value: string | undefined;
    if (fields) {
      const raw = fields[key];
      if (typeof raw === "string") value = raw;
    } else {
      const match = text.match(new RegExp(`"${key}"\\s*:\\s*"((?:[^"\\\\]|\\\\.)*)`));
      if (match) value = unescapeJSON(match[1]);
    }
    if (value) {
      value = value.replace(/\s+/g, " ").trim();
      return key === "file_path" || key === "path" ? value.split("/").pop() || value : value;
    }
  }
  // Input the daemon cut before any telling field: its raw JSON says less
  // than the tool's name alone.
  return "";
}

/** A JSON string body, possibly cut mid-escape, as its text. */
function unescapeJSON(body: string): string {
  const whole = body.replace(/\\(u[0-9a-fA-F]{0,3})?$/, "");
  try {
    return JSON.parse(`"${whole}"`) as string;
  } catch {
    return whole.replace(/\\n/g, " ").replace(/\\"/g, '"').replace(/\\\\/g, "\\");
  }
}

/** Every call in a tree, depth first, subagents' calls included. */
export function walk(calls: ToolCall[], visit: (call: ToolCall, depth: number) => void, depth = 0) {
  for (const call of calls) {
    visit(call, depth);
    if (call.subagent) walk(call.subagent.tool_calls, visit, depth + 1);
  }
}

/** Counts across a turn's tree. */
export function tally(calls: ToolCall[]): { calls: number; running: number; failed: number; subagents: number } {
  const out = { calls: 0, running: 0, failed: 0, subagents: 0 };
  walk(calls, (call) => {
    out.calls++;
    if (call.subagent) out.subagents++;
    const status = statusOf(call);
    if (status === "running") out.running++;
    if (status === "failed") out.failed++;
  });
  return out;
}

/** A chat event's read waits this long, so a burst's first few land in one read. */
export const REFETCH_DELAY = 300;
/** Reads a chat event asks for are at least this far apart (per agent). */
export const REFETCH_GAP = 1000;
/** A re-read asks for at most this many items: the daemon's limit. */
export const TIMELINE_MAX = 500;

/**
 * An agent's timeline. It is read at once for a new agent, a new target or a
 * reload, and again after `signal` changes (the page bumps it on the agent's
 * chat_turn and chat_turn_delta events). Those reads are throttled on the
 * trailing edge: a read already pending is not pushed back, reads are at
 * least `REFETCH_GAP` apart, and one always follows the last event, so a
 * streaming turn reads about once a second and ends on its final state.
 * A new agent starts empty; a reload keeps what is shown until it lands.
 *
 * Older work pages in with `loadOlder`, `page` items at a time, as Chat does.
 * A re-read then asks for as many items as are loaded (up to TIMELINE_MAX),
 * so paging back is kept while new work arrives.
 */
export function useTimeline(
  apiBase: string,
  peerId: string,
  target: string | undefined,
  signal: number,
  page = 100,
  /** A turn to open at, as session_id:turn_id: the first read reaches back to it. */
  anchor?: string,
): Timeline & { reload: () => void; hasOlder: boolean; loadingOlder: boolean; loadOlder: () => Promise<void> } {
  const empty: Timeline = { items: [], status: null, message: null, loading: true, error: null, older: null };
  const [state, setState] = useState<Timeline>(empty);
  const [shown, setShown] = useState(peerId);
  const [nonce, setNonce] = useState(0);
  const [loadingOlder, setLoadingOlder] = useState(false);
  const depth = useRef(page);
  const gen = useRef(0);
  const lastRead = useRef(0);
  const pending = useRef<number | null>(null);
  const seenSignal = useRef(signal);
  const latestRead = useRef<() => void>(() => {});
  // The anchor not yet read around; a read that reaches it (or finds it gone) clears it.
  const around = useRef(anchor);
  useEffect(() => {
    around.current = anchor;
  }, [anchor]);
  if (shown !== peerId) {
    setShown(peerId);
    setState(empty);
  }
  useEffect(() => {
    depth.current = page;
  }, [peerId, page]);

  const read = useCallback(() => {
    const mine = ++gen.current;
    lastRead.current = Date.now();
    void (async () => {
      try {
        const limit = Math.min(Math.max(depth.current, page), TIMELINE_MAX);
        const base = `${apiBase}/peers/${encodeURIComponent(peerId)}/timeline?limit=${limit}`;
        const anchored = around.current;
        let res = await fetchOn(anchored ? `${base}&around=${encodeURIComponent(anchored)}` : base, target, { credentials: "include" });
        if (mine !== gen.current) return;
        if (anchored) {
          around.current = undefined;
          // Older than the newest TIMELINE_MAX items, or a daemon without around: the newest page.
          if (res.status === 404 || res.status === 400) res = await fetchOn(base, target, { credentials: "include" });
          if (mine !== gen.current) return;
        }
        if (!res.ok) {
          let detail = `Error ${res.status}`;
          try {
            const body = await res.json();
            if (typeof body?.detail === "string") detail = body.detail;
          } catch {
            // keep the status
          }
          setState((prev) => ({ ...prev, loading: false, error: detail }));
          return;
        }
        const body = (await res.json()) as TimelineBody;
        if (mine !== gen.current) return;
        setState((prev) => {
          let items = body.items ?? [];
          let older = body.next_before ?? null;
          // New work pushed the read's window forward: rows paged in before
          // it stay, and so does their cursor, so nothing loaded drops off.
          const at = older && items.length > 0 ? prev.items.findIndex((item) => item.id === items[0].id) : -1;
          if (at > 0) {
            items = [...prev.items.slice(0, at), ...items];
            older = prev.older;
          }
          depth.current = Math.max(depth.current, items.length);
          return { items, status: body.history_status ?? null, message: body.history_message ?? null, loading: false, error: null, older };
        });
      } catch (err) {
        if (mine !== gen.current) return;
        setState((prev) => ({ ...prev, loading: false, error: err instanceof Error ? err.message : "failed to read the agent's work" }));
      }
    })();
    // anchor: a new one is read around at once (the ref above holds it).
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [apiBase, peerId, target, page, anchor]);
  useLayoutEffect(() => {
    latestRead.current = read;
  });

  const cancel = () => {
    if (pending.current !== null) window.clearTimeout(pending.current);
    pending.current = null;
  };

  // A new agent, target or limit, or a reload: read at once.
  useEffect(() => {
    cancel();
    read();
    return cancel;
  }, [read, nonce]);

  // A chat event: one trailing read, not before REFETCH_GAP since the last.
  useEffect(() => {
    if (seenSignal.current === signal) return;
    seenSignal.current = signal;
    if (pending.current !== null) return;
    const wait = Math.max(REFETCH_DELAY, lastRead.current + REFETCH_GAP - Date.now());
    pending.current = window.setTimeout(() => {
      pending.current = null;
      latestRead.current();
    }, wait);
  }, [signal]);

  const older = state.older;
  const loadOlder = useCallback(async () => {
    if (!older || loadingOlder) return;
    // An older page supersedes a read in flight, which asked for fewer items.
    const mine = ++gen.current;
    setLoadingOlder(true);
    try {
      const url = `${apiBase}/peers/${encodeURIComponent(peerId)}/timeline?limit=${page}&before=${encodeURIComponent(older)}`;
      const res = await fetchOn(url, target, { credentials: "include" });
      if (!res.ok) throw new Error(`Error ${res.status}`);
      const body = (await res.json()) as TimelineBody;
      if (mine !== gen.current) return;
      setState((prev) => {
        const seen = new Set(prev.items.map((item) => item.id));
        const items = [...(body.items ?? []).filter((item) => !seen.has(item.id)), ...prev.items];
        depth.current = items.length;
        return { ...prev, items, older: body.next_before ?? null };
      });
    } catch (err) {
      if (mine === gen.current) setState((prev) => ({ ...prev, error: err instanceof Error ? err.message : "failed to load older work" }));
    } finally {
      setLoadingOlder(false);
    }
  }, [apiBase, peerId, target, page, older, loadingOlder]);

  return { ...state, reload: () => setNonce((n) => n + 1), hasOlder: Boolean(older), loadingOlder, loadOlder };
}

interface TimelineBody {
  items?: TimelineItem[];
  history_status?: string;
  history_message?: string;
  next_before?: string | null;
}
