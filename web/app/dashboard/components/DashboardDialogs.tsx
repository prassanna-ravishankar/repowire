import { useEffect, useState, type ReactNode } from "react";
import { Bot, Play, RefreshCw, X } from "lucide-react";
import { cn } from "../lib/utils";
import { fetchOn } from "../lib/machines";
import type { DaemonHealth, Machine, Peer } from "../types";
import { labelOf, peerLabel } from "../types";
import { StatusLabel } from "./status";
import { ThemeToggle } from "../../ui";

interface SpawnConfig {
  enabled: boolean;
  commands?: Record<string, string>;
  profiles?: Record<string, Record<string, { args?: string[]; description?: string | null }>>;
  allowed_paths: string[];
  /** Where a new agent on this machine should land (#808); empty: ask. Absent on older daemons. */
  default_circle?: string;
}

function backendOptions(config: SpawnConfig | null): string[] {
  if (!config) return [];
  return Object.keys(config.commands ?? {});
}

function profileOptions(config: SpawnConfig | null, backend: string): string[] {
  if (!config || !backend) return [];
  return Object.keys(config.profiles?.[backend] ?? {});
}

const inputClass = "w-full rounded border border-border-faint bg-surface-container-lowest px-3 py-2 font-mono text-base text-on-surface outline-none placeholder:text-outline focus:border-primary focus:ring-1 focus:ring-primary md:text-sm";

/**
 * The machines a spawn can go to: those that say they can spawn, and those
 * that report no capabilities at all (a daemon from before them), whose own
 * /spawn/config then says whether spawn is on. A machine that reports its
 * capabilities without spawn can't (a daemon leaves spawn out when it has no
 * spawn commands).
 */
export function spawnMachines(machines: Machine[] | undefined): Machine[] {
  return (machines ?? []).filter((m) => {
    const caps = m.capabilities;
    if (!caps || Object.keys(caps).length === 0) return true;
    return caps.spawn === true;
  });
}

export function SpawnDialog({
  apiBase,
  machines,
  selfId = "",
  onClose,
  onSpawned,
}: {
  apiBase: string;
  /** The owner's machines (GET /machines); none: spawn where requests land, as before. */
  machines?: Machine[];
  /** The machine answering untargeted requests. */
  selfId?: string;
  onClose: () => void;
  /** Called with the machine spawned on, when it isn't the answering one. */
  onSpawned: (machine?: string) => void;
}) {
  const choices = spawnMachines(machines);
  // The machine picked here, while it is still offered; else the one answering
  // if it can spawn, else the first that can. Machines may arrive after the sheet opens.
  const [picked, setPicked] = useState<string | null>(null);
  const machine = picked && choices.some((m) => m.id === picked)
    ? picked
    : choices.some((m) => m.id === selfId) ? selfId : choices[0]?.id ?? "";
  // Aimed at a machine only when it isn't the one answering.
  const target = machine && machine !== selfId ? machine : undefined;
  const [config, setConfig] = useState<SpawnConfig | null>(null);
  // Why the picked machine can't be reached: gone, or this dashboard talks to a daemon directly.
  const [unreachable, setUnreachable] = useState<"offline" | "direct" | null>(null);
  // The machine the shown config, backend and circle were read for. Until it is
  // the current target (picked, or changed by machines arriving or leaving),
  // the form is loading and can't spawn: never one machine's settings on another.
  const [loadedFor, setLoadedFor] = useState<string | null>(null);
  const targetKey = target ?? "";
  const loading = loadedFor !== targetKey;
  const [path, setPath] = useState("");
  const [backend, setBackend] = useState("");
  const [profile, setProfile] = useState("");
  const [circle, setCircle] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [spawning, setSpawning] = useState(false);

  // Each machine has its own backends, paths and circles: read its config.
  useEffect(() => {
    let cancelled = false;
    const read = async (path: string) => {
      const res = await fetchOn(`${apiBase}${path}`, target);
      if (!res.ok) {
        const body = await res.json().catch(() => null);
        // A current daemon reached directly refuses another machine (421
        // machine_mismatch); an older one answers as itself (below).
        throw new Error(body?.error === "machine_offline" ? "offline" : body?.error === "machine_mismatch" ? "direct" : `${res.status}`);
      }
      return res.json();
    };
    // Only the relay acts on the machine header; a daemon reached directly
    // ignores it and would spawn on itself. So first ask who answers there.
    const routed = target
      ? read("/machines").then((m: { self?: string }) => {
          if (m.self !== target) throw new Error("direct");
        })
      : Promise.resolve();
    routed
      .then(() => read("/spawn/config"))
      .then((data: SpawnConfig) => {
        if (cancelled) return;
        setUnreachable(null);
        setConfig(data);
        setBackend(backendOptions(data)[0] ?? "");
        setProfile("");
        // The machine's own suggestion (empty: ask). An older daemon says
        // nothing: no circle is sent and it applies its own default.
        setCircle(data.default_circle ?? "");
        setLoadedFor(target ?? "");
      })
      .catch((e: Error) => {
        if (cancelled) return;
        setUnreachable(e.message === "offline" || e.message === "direct" ? e.message : null);
        setConfig({ enabled: false, commands: {}, allowed_paths: [] });
        setBackend("");
        setProfile("");
        setLoadedFor(target ?? "");
      });
    return () => {
      cancelled = true;
    };
  }, [apiBase, target]);

  // A circle is asked for only when the daemon says so (default_circle "").
  const circleReady = config?.default_circle === undefined || circle.trim() !== "";

  const pickMachine = (id: string) => {
    setPicked(id);
    setError(null);
  };

  const handleSpawn = async () => {
    if (loading || !path.trim() || !backend || !circleReady || spawning) return;
    setError(null);
    setSpawning(true);
    try {
      const res = await fetchOn(`${apiBase}/spawn`, target, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ path: path.trim(), backend, profile: profile || undefined, circle: circle.trim() || undefined }),
      });
      const data = await res.json();
      if (!res.ok) setError(data.error === "machine_offline" ? `${machine} is offline` : data.detail || `Error ${res.status}`);
      else {
        onSpawned(target);
        onClose();
      }
    } catch (e) {
      setError(e instanceof Error ? e.message : "Spawn failed");
    } finally {
      setSpawning(false);
    }
  };

  return (
    <Modal title="Spawn an agent" onClose={onClose}>
      {(choices.length > 1 || target) && (
        <div className="mb-4">
          <Field label="Machine">
            <select value={machine} onChange={(event) => pickMachine(event.target.value)} className={inputClass}>
              {choices.map((m) => (
                <option key={m.id} value={m.id}>
                  {m.id}
                  {m.id === selfId ? " (this machine)" : ""}
                </option>
              ))}
            </select>
          </Field>
        </div>
      )}
      {loading ? (
        <div className="flex items-center justify-center py-8 font-mono text-sm text-outline">
          <RefreshCw className="mr-2 h-4 w-4 animate-spin" /> Loading config...
        </div>
      ) : unreachable === "offline" ? (
        <p className="py-4 text-sm text-on-surface-variant" data-testid="spawn-offline">{machine} is offline.</p>
      ) : unreachable === "direct" ? (
        <p className="py-4 text-sm text-on-surface-variant" data-testid="spawn-direct">
          This dashboard talks to {selfId || "this machine"} directly, so it can only spawn there. To spawn on {machine}, open the dashboard through the relay, or on {machine}.
        </p>
      ) : config && !config.enabled ? (
        <div className="space-y-2 py-4 text-sm text-outline">
          <p className="text-on-surface-variant">Spawn is disabled on {machine || selfId || "this machine"}.</p>
          <p className="font-mono text-xs">Set daemon.spawn.commands and daemon.spawn.allowed_paths in ~/.repowire/config.yaml{target ? ` there` : ""}</p>
        </div>
      ) : (
        <div className="space-y-4">
          <Field label="Project path">
            <input value={path} onChange={(event) => setPath(event.target.value)} placeholder="~/git/my-project" className={inputClass} />
          </Field>
          <Field label="Backend">
            <select value={backend} onChange={(event) => {
              setBackend(event.target.value);
              setProfile("");
            }} className={inputClass}>
              {backendOptions(config).map((name) => <option key={name} value={name}>{name}</option>)}
            </select>
          </Field>
          {profileOptions(config, backend).length > 0 && (
            <Field label="Profile">
              <select value={profile} onChange={(event) => setProfile(event.target.value)} className={inputClass}>
                <option value="">default</option>
                {profileOptions(config, backend).map((name) => (
                  <option key={name} value={name}>{name}</option>
                ))}
              </select>
            </Field>
          )}
          <Field label="Circle">
            <input value={circle} onChange={(event) => setCircle(event.target.value)} placeholder={config?.default_circle === undefined ? "the machine's default" : "name a circle"} className={inputClass} />
          </Field>
          {config && config.allowed_paths.length > 0 && (
            <p className="font-mono text-[10px] text-outline">Allowed: {config.allowed_paths.join(", ")}</p>
          )}
        </div>
      )}
      {error && <p className="mt-3 font-mono text-xs text-error">{error}</p>}
      {!loading && config?.enabled && (
        <div className="mt-5 flex justify-end">
          <button
            onClick={handleSpawn}
            disabled={!path.trim() || !backend || !circleReady || spawning}
            className="inline-flex items-center gap-2 rounded bg-primary px-4 py-2 font-mono text-xs font-bold uppercase tracking-[0.12em] text-on-primary transition-[filter,transform] hover:brightness-110 active:scale-[0.98] disabled:opacity-40"
          >
            {spawning ? <RefreshCw className="h-4 w-4 animate-spin" /> : <Play className="h-4 w-4" />}
            Spawn
          </button>
        </div>
      )}
      {/* Unlinked panes are this machine's; another machine's are adopted there. */}
      {!target && <OrphanPanesList apiBase={apiBase} />}
    </Modal>
  );
}

interface OrphanPane {
  pane_id: string;
  command: string;
  cwd: string;
  detected_backend: string;
  confidence: string;
}

/** Read-only list of unregistered tmux panes + the `repowire link` command to
 *  adopt each. Adoption itself is the explicit CLI step (no button in v1). */
export function OrphanPanesList({ apiBase }: { apiBase: string }) {
  const [panes, setPanes] = useState<OrphanPane[] | null>(null);

  useEffect(() => {
    let cancelled = false;
    fetch(`${apiBase}/panes/orphans`)
      .then((res) => (res.ok ? res.json() : { panes: [] }))
      .then((data: { panes: OrphanPane[] }) => {
        if (!cancelled) setPanes(data.panes ?? []);
      })
      .catch(() => {
        if (!cancelled) setPanes([]);
      });
    return () => {
      cancelled = true;
    };
  }, [apiBase]);

  if (panes === null || panes.length === 0) return null;

  return (
    <div className="mt-6 border-t border-border-faint pt-4" data-testid="orphan-panes">
      <p className="mb-2 font-mono text-[10px] uppercase tracking-[0.14em] text-outline">
        Unlinked panes — adopt with the CLI
      </p>
      <div className="space-y-2">
        {panes.map((p) => {
          const backend = p.confidence === "hint" ? p.detected_backend : "<backend>";
          return (
            <div key={p.pane_id} className="font-mono text-[11px]">
              <div className="flex items-center gap-2 text-on-surface-variant">
                <span className="font-bold text-on-surface">{p.pane_id}</span>
                <span className={p.confidence === "hint" ? "text-primary" : "text-outline"}>
                  {p.detected_backend}
                </span>
                <span className="min-w-0 flex-1 truncate text-outline">{p.command} · {p.cwd}</span>
              </div>
              <code className="mt-0.5 block select-all rounded bg-surface-container-lowest px-2 py-1 text-[10px] text-outline">
                repowire link --pane {p.pane_id} --backend {backend}
              </code>
            </div>
          );
        })}
      </div>
    </div>
  );
}

export function SettingsDialog({ apiBase, isConnected, peers, onClose }: { apiBase: string; isConnected: boolean; peers: Peer[]; onClose: () => void }) {
  const [health, setHealth] = useState<DaemonHealth | null>(null);
  const [healthError, setHealthError] = useState<string | null>(null);
  const [healthLoading, setHealthLoading] = useState(true);
  const host = apiBase.replace(/^https?:\/\//, "");
  const servicePeers = peers.filter((peer) => peer.role === "service");

  useEffect(() => {
    let cancelled = false;
    fetch(`${apiBase}/health`)
      .then((res) => {
        if (!res.ok) throw new Error(`Error ${res.status}`);
        return res.json();
      })
      .then((data: DaemonHealth) => {
        if (!cancelled) {
          setHealth(data);
          setHealthError(null);
        }
      })
      .catch((err) => {
        if (!cancelled) setHealthError(err instanceof Error ? err.message : "Failed to load health");
      })
      .finally(() => {
        if (!cancelled) setHealthLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [apiBase]);

  return (
    <Modal title="Configuration" onClose={onClose} wide>
      <div className="space-y-5">
        <section className="flex items-center justify-between border border-border-faint bg-surface-container-low p-4">
          <h3 className="font-headline text-sm font-semibold text-on-surface">Appearance</h3>
          <ThemeToggle />
        </section>
        <section className="border border-border-faint bg-surface-container-low p-4">
          <div className="mb-4 flex items-start justify-between gap-4">
            <div>
              <p className="mb-1 font-mono text-[10px] uppercase tracking-[0.18em] text-outline">Service identity</p>
              <h3 className="font-headline text-lg font-semibold text-on-surface">Daemon status</h3>
            </div>
            <div className={cn("flex items-center gap-2 border px-2.5 py-1 font-mono text-[10px] uppercase tracking-[0.12em]", isConnected ? "border-secondary/25 bg-secondary/10 text-secondary" : "border-error/25 bg-error/10 text-error")}>
              <span className={cn("h-2 w-2 rounded-full", isConnected ? "bg-secondary pulse-online" : "bg-error")} />
              {isConnected ? "Running" : "Disconnected"}
            </div>
          </div>
          <div className="grid gap-3 sm:grid-cols-2">
            <Metric label="Host address" value={host} />
            <Metric label="Status" value={isConnected ? "Active" : "Unreachable"} />
          </div>
        </section>

        <section className="border border-border-faint bg-surface-container-low p-4">
          <div className="mb-4 flex items-start justify-between gap-4">
            <div>
              <p className="mb-1 font-mono text-[10px] uppercase tracking-[0.18em] text-outline">Runtime health</p>
              <h3 className="font-headline text-sm font-semibold text-on-surface">Daemon report</h3>
            </div>
            <HealthBadge status={health?.status ?? (healthLoading ? "loading" : "error")} />
          </div>
          <div className="grid gap-3 sm:grid-cols-2">
            <Metric label="Version" value={health?.version || "-"} />
            <Metric label="Relay mode" value={health ? (health.relay_mode ? "Enabled" : "Disabled") : "-"} />
            <Metric label="Channel" value={health?.channel?.status || "-"} />
            <Metric label="ACP broker" value={health?.acp_broker?.status || "-"} />
            <Metric label="ACP clients" value={String(health?.acp_broker?.active_clients ?? "-")} />
            <Metric label="Approvals pending" value={String(health?.acp_broker?.permissions?.pending ?? "-")} />
          </div>
          {health?.acp_broker?.last_error && (
            <p className="mt-3 break-words font-mono text-xs text-error">{health.acp_broker.last_error}</p>
          )}
          {health?.channel?.last_error && (
            <p className="mt-3 break-words font-mono text-xs text-error">{health.channel.last_error}</p>
          )}
          {healthError && <p className="mt-3 font-mono text-xs text-error">{healthError}</p>}
        </section>

        <section>
          <h3 className="mb-3 font-mono text-[10px] font-semibold uppercase tracking-[0.2em] text-outline">External integrations</h3>
          <div className="grid gap-3 sm:grid-cols-2">
            {servicePeers.length > 0 ? servicePeers.map((peer) => (
              <div key={peer.peer_id} className="border border-border-faint border-t-2 border-t-primary bg-surface-container-low p-4">
                <div className="mb-3 flex items-center justify-between">
                  <Bot className="h-5 w-5 text-on-surface-variant" />
                  <StatusLabel status={peer.status} />
                </div>
                <p className="font-headline text-sm font-semibold text-on-surface">{labelOf(peer) ?? peerLabel(peer)}</p>
                <p className="font-mono text-[10px] text-outline">{peer.backend || "service"} · {peer.circle}</p>
              </div>
            )) : (
              <div className="border border-border-faint bg-surface-container-low p-4 text-sm text-outline">No service-role peers connected</div>
            )}
          </div>
        </section>
      </div>
    </Modal>
  );
}

function Field({ label, children }: { label: string; children: ReactNode }) {
  return (
    <label className="mt-3 block space-y-1.5">
      <span className="font-mono text-[10px] font-semibold uppercase tracking-[0.18em] text-outline">{label}</span>
      {children}
    </label>
  );
}

function Metric({ label, value }: { label: string; value: string }) {
  return (
    <div className="border-l-2 border-primary/60 bg-surface-container-lowest p-3">
      <p className="mb-1 font-mono text-[10px] uppercase tracking-[0.14em] text-outline">{label}</p>
      <p className="font-mono text-sm text-primary-fixed">{value}</p>
    </div>
  );
}

function HealthBadge({ status }: { status: string }) {
  const ok = status === "ok";
  const loading = status === "loading";
  return (
    <div className={cn(
      "flex items-center gap-2 border px-2.5 py-1 font-mono text-[10px] uppercase tracking-[0.12em]",
      ok
        ? "border-secondary/25 bg-secondary/10 text-secondary"
        : loading
          ? "border-border-faint bg-surface-container-high text-outline"
          : "border-error/25 bg-error/10 text-error",
    )}>
      <span className={cn("h-2 w-2 rounded-full", ok ? "bg-secondary pulse-online" : loading ? "bg-outline" : "bg-error")} />
      {loading ? "Loading" : ok ? "Healthy" : "Unknown"}
    </div>
  );
}

function Modal({ title, onClose, children, wide }: { title: string; onClose: () => void; children: ReactNode; wide?: boolean }) {
  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 p-4" onClick={onClose}>
      <div
        className={cn("max-h-[90vh] w-full overflow-y-auto border border-border bg-surface-container-low shadow-[var(--shadow-xl)]", wide ? "max-w-2xl" : "max-w-md")}
        onClick={(event) => event.stopPropagation()}
      >
        <div className="flex items-center justify-between border-b border-border-faint px-5 py-4">
          <h2 className="font-mono text-xs font-bold uppercase tracking-[0.2em] text-primary">{title}</h2>
          <button onClick={onClose} className="text-outline transition-colors hover:text-on-surface" aria-label="Close">
            <X className="h-4 w-4" />
          </button>
        </div>
        <div className="p-5">{children}</div>
      </div>
    </div>
  );
}
