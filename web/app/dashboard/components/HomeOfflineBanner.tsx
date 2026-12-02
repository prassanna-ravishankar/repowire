"use client";

// Home is offline (503 home_offline): the human's inbox lives there, so say
// so plainly, with the machines still online (rfcs/machines.md; the app's
// banner says the same).

import { CloudOff } from "lucide-react";
import { homeOfflineText, type HomeOffline } from "../lib/machines";

function list(ids: string[]): string {
  if (ids.length <= 1) return ids.join("");
  return `${ids.slice(0, -1).join(", ")} and ${ids[ids.length - 1]}`;
}

export function HomeOfflineBanner({ offline }: { offline: HomeOffline }) {
  return (
    <div role="status" data-testid="home-offline" className="flex items-start gap-2 border-b border-warning/40 bg-warning/10 px-4 py-2 text-sm text-on-surface md:px-6">
      <CloudOff className="mt-0.5 h-4 w-4 shrink-0 text-warning" aria-hidden="true" />
      <p>
        {homeOfflineText(offline.homeId, offline.seenAt)}{" "}
        {offline.online.length ? `Online: ${list(offline.online)}.` : "No other machine is online."}
      </p>
    </div>
  );
}

/** A machine still online whose agents could not be read just now: its rows
 *  stay as last read, and this says so rather than dropping them. */
export function UnreadMachinesNotice({ machines }: { machines: string[] }) {
  return (
    <div role="status" data-testid="machines-unread" className="flex items-start gap-2 border-b border-warning/40 bg-warning/10 px-4 py-2 text-sm text-on-surface md:px-6">
      <CloudOff className="mt-0.5 h-4 w-4 shrink-0 text-warning" aria-hidden="true" />
      <p>{`Could not read the agents on ${list(machines)} just now; they show as last read.`}</p>
    </div>
  );
}
