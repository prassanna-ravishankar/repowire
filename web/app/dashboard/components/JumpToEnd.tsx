"use client";

import { ArrowDown } from "lucide-react";

/** The way back to the newest item, with how many arrived meanwhile. */
export function JumpToEnd({ unseen, onJump }: { unseen: number; onJump: () => void }) {
  const label = unseen > 0 ? `${unseen} new` : "Latest";
  return (
    <div className="pointer-events-none absolute inset-x-0 bottom-3 flex justify-center">
      <button
        onClick={onJump}
        aria-label={unseen > 0 ? `Jump to the newest, ${unseen} new` : "Jump to the newest"}
        data-testid="jump-to-end"
        className="pointer-events-auto inline-flex items-center gap-1.5 rounded-full border border-border bg-overlay px-3 py-1.5 font-mono text-[11px] font-semibold text-fg shadow-md transition-colors hover:border-accent/50 hover:text-accent"
      >
        <ArrowDown className="h-3.5 w-3.5" />
        {label}
      </button>
    </div>
  );
}
