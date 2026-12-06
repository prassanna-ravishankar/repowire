import Image from "next/image";
import { cn } from "../lib/utils";
import type { ConnectionState } from "../lib/useEventStream";

export type Place = "chat" | "agents";

export const PLACES: { id: Place; label: string; key: string }[] = [
  { id: "chat", label: "Chat", key: "C" },
  { id: "agents", label: "Agents", key: "A" },
];

/**
 * The top bar on a wide screen: the two places and a connection dot. Chat
 * carries the needs-you count, as on every surface. Everything else is in
 * Agents (Machines, Settings, spawn, broadcast) or in Cmd-K.
 */
export function TopBar({
  connection,
  activeView,
  needsYou,
  onChange,
}: {
  connection: ConnectionState;
  activeView: Place;
  /** Open asks to the human, across every agent. */
  needsYou: number;
  onChange: (view: Place) => void;
}) {
  const badge = connectionBadge(connection);
  return (
    <header className="flex min-h-[calc(44px+env(safe-area-inset-top))] shrink-0 items-center gap-3 border-b border-border-faint bg-page px-3 pt-[env(safe-area-inset-top)] md:h-11 md:min-h-0 md:px-5 md:pt-0">
      <div className="flex shrink-0 items-center gap-2.5">
        <Image src="/brand/logo-mark.svg" alt="" width={18} height={20} priority />
        <span className="font-mono text-[11px] font-bold tracking-[0.18em] text-fg">REPOWIRE</span>
      </div>

      <nav aria-label="Places" className="ml-4 hidden items-center gap-1 md:flex">
        {PLACES.map((place) => (
          <button
            key={place.id}
            onClick={() => onChange(place.id)}
            aria-current={activeView === place.id ? "page" : undefined}
            aria-label={place.id === "chat" && needsYou > 0 ? `Chat, ${needsYou} need${needsYou === 1 ? "s" : ""} you` : place.label}
            title={`${place.label} (${place.key})`}
            className={cn(
              "relative inline-flex h-7 items-center gap-1.5 rounded px-2.5 text-[13px] transition-colors",
              activeView === place.id ? "bg-raised font-semibold text-fg shadow-[inset_0_0_0_1px_var(--rds-border)]" : "text-fg-subtle hover:text-fg",
            )}
          >
            {place.label}
            {place.id === "chat" && needsYou > 0 && (
              <span className="rounded-full bg-warning px-1.5 font-mono text-[10px] font-bold text-on-warning" data-testid="needs-you-total">{needsYou}</span>
            )}
          </button>
        ))}
      </nav>

      <span className="ml-auto hidden font-mono text-[10px] text-fg-subtle md:inline">⌘K</span>
      <span
        role="status"
        aria-label={badge.title}
        title={badge.title}
        className="ml-auto flex h-6 w-6 shrink-0 items-center justify-center md:ml-0"
        data-testid="connection-dot"
      >
        <span className={cn("h-2 w-2 rounded-full", badge.dot)} />
      </span>
    </header>
  );
}

interface BadgeSpec {
  className: string;
  dot: string;
  long: string;
  short: string;
  title: string;
}

function connectionBadge(state: ConnectionState): BadgeSpec {
  if (state.status === "live") {
    return {
      className: "border-secondary/25 bg-secondary/10 text-secondary",
      dot: "bg-secondary pulse-online",
      long: "MESH CONNECTED",
      short: "LIVE",
      title: "Connected to daemon event stream",
    };
  }
  if (state.status === "reconnecting") {
    return {
      className: "border-tertiary-fixed-dim/30 bg-tertiary-fixed-dim/10 text-tertiary-fixed-dim",
      dot: "bg-tertiary-fixed-dim glow-busy",
      long: `RECONNECTING ${state.retryInSec}s`,
      short: `${state.retryInSec}s`,
      title: `Connection dropped. Retrying in ${state.retryInSec}s.`,
    };
  }
  return {
    className: "border-error/25 bg-error/10 text-error",
    dot: "bg-error",
    long: "DISCONNECTED",
    short: "DOWN",
    title: "Not connected to daemon event stream",
  };
}

