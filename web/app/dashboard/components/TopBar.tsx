import Image from "next/image";
import { cn } from "../lib/utils";
import type { ConnectionState } from "../lib/useEventStream";

const PLACES = [
  { id: "inbox", label: "Inbox" },
  { id: "talk", label: "Conversation" },
  { id: "agents", label: "Agents" },
] as const;

/**
 * The top bar, as the app's tab bar on a wide screen: the three places and a
 * connection dot. Everything else lives in Agents (Jobs, Settings, spawn,
 * broadcast) or in Cmd-K.
 */
export function TopBar({
  connection,
  activeView,
  needsYou,
  onChange,
}: {
  connection: ConnectionState;
  activeView: "talk" | "inbox" | "agents";
  /** The Inbox badge: open asks to the human, as on every surface. */
  needsYou: number;
  onChange: (view: "talk" | "inbox" | "agents") => void;
}) {
  const badge = connectionBadge(connection);
  return (
    <header className="sticky top-0 z-30 flex min-h-[calc(48px+env(safe-area-inset-top))] items-center gap-3 border-b border-border-faint bg-surface-dim px-3 pt-[env(safe-area-inset-top)] md:static md:h-[52px] md:min-h-0 md:px-5 md:pt-0">
      <div className="flex shrink-0 items-center gap-3">
        <Image src="/brand/logo-mark.svg" alt="" width={22} height={24} priority />
        <span className="font-headline text-xs font-bold tracking-[0.16em] text-on-surface">REPOWIRE</span>
      </div>

      <nav aria-label="Places" className="mx-auto hidden overflow-hidden rounded-full border border-border md:flex">
        {PLACES.map((place) => (
          <button
            key={place.id}
            onClick={() => onChange(place.id)}
            aria-current={activeView === place.id ? "page" : undefined}
            aria-label={place.id === "inbox" && needsYou > 0 ? `Inbox, ${needsYou} need${needsYou === 1 ? "s" : ""} you` : place.label}
            className={cn(
              "relative h-8 px-4 text-sm transition-colors",
              activeView === place.id ? "bg-surface-container-high font-semibold text-on-surface" : "text-outline hover:text-on-surface",
            )}
          >
            {place.label}
            {place.id === "inbox" && needsYou > 0 && (
              <span className="ml-1.5 rounded-full bg-primary px-1.5 font-mono text-[10px] font-bold text-on-primary">{needsYou}</span>
            )}
          </button>
        ))}
      </nav>

      <span
        role="status"
        aria-label={badge.title}
        title={badge.title}
        className="ml-auto flex h-6 w-6 shrink-0 items-center justify-center md:ml-0"
        data-testid="connection-dot"
      >
        <span className={cn("h-2.5 w-2.5 rounded-full", badge.dot)} />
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

