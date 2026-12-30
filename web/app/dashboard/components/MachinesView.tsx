"use client";

// The owner's machines (rfcs/machines.md): where agents run. One row each,
// home first: its id, what it is and runs, what it can do, and since when it
// is connected. Home is the human's inbox; it moves only when asked to here.

import { useState } from "react";
import { House, Server } from "lucide-react";
import { capabilitiesOf, setHome, type MachinesState } from "../lib/machines";
import { runtimeName } from "../lib/utils";
import type { Machine } from "../types";
import { EmptyState } from "../../ui";
import { When } from "./When";
import { ManagedBudget } from "./ManagedBudget";

function ordered(machines: Machine[], homeId: string): Machine[] {
  return [...machines].sort((a, b) => Number(b.id === homeId) - Number(a.id === homeId) || a.id.localeCompare(b.id));
}

export function MachinesView({ apiBase, state }: { apiBase: string; state: MachinesState }) {
  const [confirming, setConfirming] = useState<string | null>(null);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const makeHome = async (id: string) => {
    setPending(true);
    setError(null);
    const err = await setHome(apiBase, id);
    setPending(false);
    if (err) {
      setError(err);
      return;
    }
    setConfirming(null);
    state.reload();
  };

  const rows = ordered(state.machines, state.homeId);
  return (
    <div className="flex min-h-0 flex-1 flex-col" data-testid="machines-view">
      <div className="border-b border-border-faint px-4 py-3 md:px-6">
        <h1 className="font-headline text-2xl font-semibold text-on-surface">Machines</h1>
        <p className="mt-1 text-xs text-outline">
          Where your agents run. Home holds your inbox: agents on every machine reach you there.
        </p>
        {state.relayError && (
          <div className="mt-2 text-xs text-warning" data-testid="machines-relay-error">
            <p>The relay isn&apos;t answering, so only this machine is listed.</p>
            <details className="mt-1 text-outline">
              <summary className="cursor-pointer">Details</summary>
              <p className="mt-1 break-words font-mono">{state.relayError}</p>
            </details>
          </div>
        )}
        {state.error && <p className="mt-2 text-xs text-error">{state.error}</p>}
      </div>
      <div className="min-h-0 flex-1 overflow-y-auto">
        {rows.length === 0 ? (
          <EmptyState icon={<Server className="h-5 w-5" />} title="no machines">
            the daemon lists its machines once it is connected
          </EmptyState>
        ) : (
          <ul>
            {rows.map((m) => {
              const isHome = m.id === state.homeId;
              const caps = capabilitiesOf(m);
              return (
                <li key={m.id} className="border-b border-border-faint px-4 py-3 md:px-6" data-testid="machine-row">
                  <div className="flex flex-wrap items-center gap-2">
                    {isHome ? <House className="h-4 w-4 text-primary" aria-hidden="true" /> : <Server className="h-4 w-4 text-outline" aria-hidden="true" />}
                    <span data-testid="machine-id" className="font-mono text-sm font-semibold text-on-surface">{m.id}</span>
                    {isHome && <Chip tone="primary">home</Chip>}
                    {m.self && <Chip>this machine</Chip>}
                    {m.connected_at && (
                      <span className="ml-auto text-xs text-outline">
                        connected <When at={m.connected_at} />
                      </span>
                    )}
                  </div>
                  <dl className="mt-1.5 grid grid-cols-[auto_1fr] gap-x-3 gap-y-0.5 pl-6 text-xs">
                    <dt className="text-outline">Kind</dt>
                    <dd className="text-on-surface-variant">{m.kind || "daemon"}</dd>
                    <dt className="text-outline">Version</dt>
                    <dd className="font-mono text-on-surface-variant">
                      {m.version || "unknown"}
                      {m.schema ? ` · schema ${m.schema}` : ""}
                    </dd>
                    <dt className="text-outline">Runs</dt>
                    <dd className="text-on-surface-variant">{m.backends?.length ? m.backends.map(runtimeName).join(", ") : "no backends to spawn"}</dd>
                    <dt className="text-outline">Can</dt>
                    <dd className="text-on-surface-variant">{caps.length ? caps.join(", ") : "nothing advertised (an older daemon)"}</dd>
                  </dl>
                  {m.kind === "managed" ? <ManagedBudget /> : !isHome && state.homeId && (
                    <div className="mt-2 pl-6 text-xs">
                      {confirming === m.id ? (
                        <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
                          <span className="text-on-surface-variant">
                            Make {m.id} home? Your inbox moves there, and agents on every machine reach you through it.
                          </span>
                          <button disabled={pending} onClick={() => void makeHome(m.id)} className="font-semibold text-primary hover:underline disabled:opacity-50">
                            {pending ? "moving…" : "Make home"}
                          </button>
                          <button disabled={pending} onClick={() => setConfirming(null)} className="text-outline hover:text-on-surface">
                            Cancel
                          </button>
                        </span>
                      ) : (
                        <button
                          onClick={() => {
                            setError(null);
                            setConfirming(m.id);
                          }}
                          disabled={!m.capabilities?.inbox}
                          title={m.capabilities?.inbox ? undefined : "This machine has no inbox"}
                          className="text-primary hover:underline disabled:text-outline disabled:no-underline"
                        >
                          Make home…
                        </button>
                      )}
                      {confirming === m.id && error && <p className="mt-1 text-error">{error}</p>}
                    </div>
                  )}
                </li>
              );
            })}
          </ul>
        )}
      </div>
    </div>
  );
}

function Chip({ children, tone }: { children: React.ReactNode; tone?: "primary" }) {
  return (
    <span className={tone === "primary" ? "rounded-full border border-primary/40 px-2 py-0.5 font-mono text-[10px] text-primary" : "rounded-full border border-border px-2 py-0.5 font-mono text-[10px] text-outline"}>
      {children}
    </span>
  );
}
