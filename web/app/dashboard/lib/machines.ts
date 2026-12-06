// The owner's machines (rfcs/machines.md): GET /machines on the daemon the
// dashboard talks to, and PUT /machines/home to move home on purpose.

import { useCallback, useEffect, useRef, useState } from "react";
import type { Machine, MachinesResponse, Peer, RemoteRef } from "../types";
import { timeAgo } from "./utils";

/**
 * Home is offline, said the same everywhere (the banner, a refused send),
 * from the relay's and daemon's home_id and home_seen_at, never their prose.
 */
export function homeOfflineText(homeId?: string, seenAt?: string): string {
  const home = homeId ? `Your home machine, ${homeId},` : "Your home machine";
  const seen = seenAt ? timeAgo(seenAt) : null;
  return `${home} is offline${seen ? ` (last seen ${seen})` : ""}. Your inbox and messages wait there until it is back.`;
}

/** Home is offline (503 home_offline): the relay names it and the machines still online. */
export interface HomeOffline {
  homeId: string;
  seenAt?: string;
  online: string[];
}

export interface MachinesState {
  machines: Machine[];
  homeId: string;
  /** The machine that answers the dashboard's untargeted requests: home through the relay, else this daemon. */
  selfId: string;
  relayError?: string;
  homeOffline: HomeOffline | null;
  /** The other online machines whose agents are read through the tunnel. */
  others: string[];
  /** False until a daemon with GET /machines answers: an older one shows no machine UI. */
  available: boolean;
  /** True once the first read has answered, whatever it said: who self and home are is known. */
  settled: boolean;
  error: string | null;
  reload: () => void;
}

/** Reads GET /machines, again whenever `signal` changes. */
export function useMachines(apiBase: string, signal: number): MachinesState {
  const [data, setData] = useState<MachinesResponse | null>(null);
  const [homeOffline, setHomeOffline] = useState<HomeOffline | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [tick, setTick] = useState(0);
  const [settled, setSettled] = useState(false);
  const gen = useRef(0);
  useEffect(() => {
    const mine = ++gen.current;
    void (async () => {
      try {
        const res = await fetch(`${apiBase}/machines`);
        if (mine !== gen.current) return;
        if (res.status === 404) {
          // A daemon before machines: nothing to show, nothing wrong.
          setData(null);
          setHomeOffline(null);
          setError(null);
          return;
        }
        const body = (await res.json().catch(() => null)) as
          | (MachinesResponse & { detail?: string; error?: string; home_seen_at?: string })
          | null;
        if (mine !== gen.current) return;
        if (res.status === 503 && body?.error === "home_offline") {
          // The relay answers for home: the other machines are still reachable by name.
          const online = Array.isArray(body.machines) ? (body.machines as unknown[]).filter((m): m is string => typeof m === "string") : [];
          setHomeOffline({ homeId: body.home_id ?? "", seenAt: body.home_seen_at, online });
          setData(null);
          setError(null);
          return;
        }
        setHomeOffline(null);
        if (!res.ok || !body || !Array.isArray(body.machines)) {
          setError(body?.detail ?? `Error ${res.status}`);
          return;
        }
        setData(body);
        setError(null);
      } catch (e) {
        if (mine === gen.current) setError(e instanceof Error ? e.message : "Request failed");
      } finally {
        if (mine === gen.current) setSettled(true);
      }
    })();
  }, [apiBase, signal, tick]);
  const reload = useCallback(() => setTick((t) => t + 1), []);
  // Home offline: untargeted requests are home's, so home stands for this
  // machine (its last-read rows stay local; the others' agents are aimed).
  const selfId = data?.self ?? homeOffline?.homeId ?? "";
  const others = homeOffline ? homeOffline.online : (data?.machines ?? []).map((m) => m.id).filter((id) => id && id !== selfId);
  return {
    machines: data?.machines ?? [],
    homeId: data?.home_id ?? homeOffline?.homeId ?? "",
    selfId,
    relayError: data?.relay_error,
    homeOffline,
    others,
    available: data !== null,
    settled,
    error,
    reload,
  };
}

/** Moves home to `id` (PUT /machines/home). Home never moves by itself. */
export async function setHome(apiBase: string, id: string): Promise<string | null> {
  try {
    const res = await fetch(`${apiBase}/machines/home`, {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ id }),
    });
    if (res.ok) return null;
    const body = (await res.json().catch(() => null)) as { detail?: string; error?: string } | null;
    return body?.detail ?? body?.error ?? `Error ${res.status}`;
  } catch (e) {
    return e instanceof Error ? e.message : "Request failed";
  }
}

/** The capability flags a machine has, in a fixed order. */
export const CAPABILITIES = ["spawn", "inbox", "push", "schedules", "conversation", "remote"] as const;

export function capabilitiesOf(machine: Machine): string[] {
  return CAPABILITIES.filter((c) => machine.capabilities?.[c]);
}

/** The header that aims a request at a machine through the relay's tunnel. */
export const MACHINE_HEADER = "X-Repowire-Machine";

/**
 * fetch, aimed at `machine` with the X-Repowire-Machine header, as every
 * client sends it. No machine: as is, for the machine that answers untargeted
 * requests.
 */
export function fetchOn(url: string, machine?: string | null, init?: RequestInit): Promise<Response> {
  if (!machine) return init ? fetch(url, init) : fetch(url);
  const headers = new Headers(init?.headers);
  headers.set(MACHINE_HEADER, machine);
  return fetch(url, { ...init, headers });
}

/**
 * `path` aimed at `machine` with `?machine=` (the relay strips it). Only for
 * EventSource, which can't send a header; every other request uses fetchOn.
 */
export function onMachine(path: string, machine?: string | null): string {
  if (!machine) return path;
  return `${path}${path.includes("?") ? "&" : "?"}machine=${encodeURIComponent(machine)}`;
}

/**
 * The machine to aim an agent's own reads at: the other machine its row came
 * from (peersEverywhere, peersOn), none for home's rows. Never a row's machine
 * field read on its own: a row from GET /peers without ?machines=all names
 * its host (a container reports its own), not a machine id.
 */
export function targetOf(peer: { readOn?: string }): string | undefined {
  return peer.readOn;
}

/**
 * Where a send to an agent goes: the address its daemon gives (a /peers
 * row's address, else a record's remote.address), as given. A local agent
 * without one (relay off, an older daemon) is its id. An agent on another
 * machine without one gets null: the web never builds an address, so that
 * send can't go (noAddressText says why).
 */
export function sendAddress(id: string, opts: { address?: string; remote?: RemoteRef; elsewhere?: boolean } = {}): string | null {
  const given = opts.address || opts.remote?.address;
  if (given) return given;
  return opts.remote || opts.elsewhere ? null : id;
}

/** Why a send to an agent on another machine can't go: its machine gave no address (as the app says it). */
export function noAddressText(name: string): string {
  return `Can't send to ${name}: its machine didn't say where. Update Repowire there.`;
}

/**
 * Whether a party in one of home's records (inbox items, asks, events) is
 * this agent. Home names an agent on another machine by an opaque remote id
 * and says it in parts beside it (remote, from_remote, to_remote): that agent
 * is matched by those parts, never by reading or building the id. A local
 * agent is its peer_id.
 */
export function isAgent(id: string | undefined, ref: RemoteRef | undefined, peerId: string, machine?: string): boolean {
  return machine ? ref?.machine === machine && ref.peer_id === peerId : id === peerId;
}

/** Every machine's agents as home's daemon lists them (GET /peers?machines=all). */
export interface PeersEverywhere {
  peers: Peer[];
  /** Machines online but unreadable just now: keep what was last read from them. */
  partial: string[];
}

/**
 * Every machine's agents in one read: home's daemon reads each other online
 * machine's GET /peers through the relay (#820). A row whose machine is not
 * the daemon's own (`self`) is another machine's and is marked with it
 * (readOn), which is what makes it remote; an offline machine gives none.
 * A read that fails gives null, so the caller can keep what it last read.
 */
export async function peersEverywhere(apiBase: string): Promise<PeersEverywhere | null> {
  try {
    const res = await fetch(`${apiBase}/peers?machines=all`);
    if (!res.ok) return null;
    const data = (await res.json()) as { peers?: Peer[]; self?: string; partial?: string[] } | Peer[];
    if (Array.isArray(data)) return { peers: data, partial: [] };
    const self = data.self;
    const peers = (data.peers ?? []).map((p) => (self && p.machine && p.machine !== self ? { ...p, readOn: p.machine } : p));
    return { peers, partial: data.partial ?? [] };
  } catch (error) {
    console.error("Failed to fetch peers:", error);
    return null;
  }
}

/** The list to show: this read's rows, plus, for each machine it could not
 *  read, that machine's rows as last read (with a notice). */
export function keepUnread(read: PeersEverywhere, last: Peer[]): Peer[] {
  if (read.partial.length === 0) return read.peers;
  const unread = new Set(read.partial);
  return [...read.peers, ...last.filter((p) => p.readOn && unread.has(p.readOn))];
}

/**
 * Another machine's agents read from it directly (GET /peers through the
 * tunnel), for when home cannot read them (home unreachable). Each is marked
 * with its machine (readOn) and takes the name and label its own daemon gives
 * a viewer elsewhere (remote_name bob@desk, remote_label "Bob on desk"), the
 * shape home gives it, so every remote row has one shape. An offline machine (404 machine_offline) gives none, and so does a
 * daemon reached directly that refuses another machine (421
 * machine_mismatch). A read that fails any other way gives null, so the
 * caller can keep what it last read and say so.
 */
export async function peersOn(apiBase: string, machine: string): Promise<Peer[] | null> {
  try {
    const res = await fetchOn(`${apiBase}/peers`, machine);
    if (!res.ok) {
      const body = (await res.json().catch(() => ({}))) as { error?: string };
      return body.error === "machine_offline" || body.error === "machine_mismatch" ? [] : null;
    }
    const data = (await res.json()) as { peers?: Peer[] } | Peer[];
    const rows = Array.isArray(data) ? data : data.peers ?? [];
    // Named as a viewer elsewhere reads it, by its own daemon (remote_name,
    // remote_label), so it has the shape home gives it. A daemon too old to
    // give them: its handle is name@machine and it has no label (#867).
    // The one handle web builds, as iOS does: only for a daemon too old to send remote_name.
    const at = (name: string) => (name ? `${name}@${machine}` : name);
    return rows.map((p) => ({
      ...p,
      readOn: machine,
      name: p.remote_name || at(p.name),
      display_name: p.remote_name || at(p.display_name),
      label: p.remote_label || undefined,
    }));
  } catch {
    return null;
  }
}

/** One list from home's rows and each other machine's: home's first, then
 *  the rest in order, each agent once (by peer_id). */
export function mergePeers(home: Peer[], elsewhere: Peer[][]): Peer[] {
  const seen = new Set(home.map((p) => p.peer_id));
  const merged = [...home];
  for (const p of elsewhere.flat()) {
    if (seen.has(p.peer_id)) continue;
    seen.add(p.peer_id);
    merged.push(p);
  }
  return merged;
}
