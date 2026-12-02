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
  error: string | null;
  reload: () => void;
}

/** Reads GET /machines, again whenever `signal` changes. */
export function useMachines(apiBase: string, signal: number): MachinesState {
  const [data, setData] = useState<MachinesResponse | null>(null);
  const [homeOffline, setHomeOffline] = useState<HomeOffline | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [tick, setTick] = useState(0);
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
 * The machine to aim an agent's own reads at: none when it runs where
 * untargeted requests land. With the answering machine unknown (a daemon
 * without GET /machines, or machines not read yet) there is one machine as
 * far as the dashboard knows, so none: every agent's row still names its
 * host in machine, and that is not another machine.
 */
export function targetOf(peer: { machine?: string }, selfId: string): string | undefined {
  if (!selfId) return undefined;
  return peer.machine && peer.machine !== selfId ? peer.machine : undefined;
}

/**
 * Whether a party in one of home's records (inbox items, asks, events) is
 * this agent. Home names an agent on another machine by an opaque remote id
 * and says it in parts beside it (remote, from_remote, to_remote): that agent
 * is matched by those parts, never by reading or building the id. A local
 * agent is its peer_id.
 */
/** How the human addresses an agent: peer_id@machine for one on another
 *  machine (from the parts home says beside its opaque id), else the id. */
export function agentAddress(id: string, ref?: RemoteRef): string {
  return ref ? `${ref.peer_id}@${ref.machine}` : id;
}

export function isAgent(id: string | undefined, ref: RemoteRef | undefined, peerId: string, machine?: string): boolean {
  return machine ? ref?.machine === machine && ref.peer_id === peerId : id === peerId;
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

/**
 * Another machine's agents (GET /peers through the tunnel). Kept only when
 * a row says it is from that machine (or says nothing: an older daemon), so a
 * daemon that ignores the parameter can't pass its own rows off as another's.
 * An offline machine (404 machine_offline) gives none; a read that fails any
 * other way gives null, so the caller can keep what it last read and say so.
 */
export async function peersOn(apiBase: string, machine: string): Promise<Peer[] | null> {
  try {
    const res = await fetchOn(`${apiBase}/peers`, machine);
    if (!res.ok) {
      const body = (await res.json().catch(() => ({}))) as { error?: string };
      return res.status === 404 && body.error === "machine_offline" ? [] : null;
    }
    const data = (await res.json()) as { peers?: Peer[] } | Peer[];
    const rows = Array.isArray(data) ? data : data.peers ?? [];
    return rows.filter((p) => !p.machine || p.machine === machine).map((p) => ({ ...p, machine: p.machine || machine }));
  } catch {
    return null;
  }
}
