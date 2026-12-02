// The owner's machines (rfcs/machines.md): GET /machines on the daemon the
// dashboard talks to, and PUT /machines/home to move home on purpose.

import { useCallback, useEffect, useRef, useState } from "react";
import type { Machine, MachinesResponse } from "../types";

export interface MachinesState {
  machines: Machine[];
  homeId: string;
  selfId: string;
  relayError?: string;
  /** False until a daemon with GET /machines answers: an older one shows no machine UI. */
  available: boolean;
  error: string | null;
  reload: () => void;
}

/** Reads GET /machines, again whenever `signal` changes. */
export function useMachines(apiBase: string, signal: number): MachinesState {
  const [data, setData] = useState<MachinesResponse | null>(null);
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
          setError(null);
          return;
        }
        const body = (await res.json().catch(() => null)) as (MachinesResponse & { detail?: string }) | null;
        if (mine !== gen.current) return;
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
  return {
    machines: data?.machines ?? [],
    homeId: data?.home_id ?? "",
    selfId: data?.self ?? "",
    relayError: data?.relay_error,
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
