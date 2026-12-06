import { cn } from "../lib/utils";

export type AgentViewMode = "simplified" | "expanded";

const LABEL: Record<AgentViewMode, string> = { simplified: "Simplified", expanded: "Expanded" };

/**
 * Two views of one agent: Simplified is the conversation (asks and replies),
 * Expanded its work as a tree. Chat opens in Simplified; an agent opened from
 * the Agents list opens in Expanded.
 */
export function ViewSwitch({ view, onChange, className }: { view: AgentViewMode; onChange: (view: AgentViewMode) => void; className?: string }) {
  return (
    <div role="radiogroup" aria-label="View" data-testid="view-switch" className={cn("flex w-fit shrink-0 overflow-hidden rounded-md border border-border font-mono text-[10px] uppercase tracking-[0.14em]", className)}>
      {(["simplified", "expanded"] as const).map((mode) => (
        <button
          key={mode}
          role="radio"
          aria-checked={view === mode}
          onClick={() => view !== mode && onChange(mode)}
          className={cn("px-2.5 py-1", view === mode ? "bg-surface-container-high text-on-surface" : "text-outline hover:text-on-surface")}
        >
          {LABEL[mode]}
        </button>
      ))}
    </div>
  );
}
