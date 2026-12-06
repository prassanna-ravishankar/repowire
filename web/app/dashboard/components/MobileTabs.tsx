import { cn } from "../lib/utils";
import type { Place } from "./TopBar";

/** The two places at the bottom of a phone, as in the app. */
export function MobileTabs({
  activeTab,
  needsYou,
  onChange,
}: {
  activeTab: Place;
  /** Open asks to the human, across every agent. */
  needsYou: number;
  onChange: (tab: Place) => void;
}) {
  return (
    <nav aria-label="Places" className="flex shrink-0 border-t border-border-faint bg-page pb-[max(env(safe-area-inset-bottom),0.25rem)] md:hidden">
      <MobileTabButton active={activeTab === "chat"} label="Chat" badge={needsYou} onClick={() => onChange("chat")} />
      <MobileTabButton active={activeTab === "agents"} label="Agents" onClick={() => onChange("agents")} />
    </nav>
  );
}

function MobileTabButton({ active, label, badge = 0, onClick }: { active: boolean; label: string; badge?: number; onClick: () => void }) {
  return (
    <button
      onClick={onClick}
      aria-current={active ? "page" : undefined}
      className={cn("flex flex-1 items-center justify-center gap-1.5 border-t-2 px-3 py-2.5 text-sm", active ? "border-accent font-semibold text-fg" : "border-transparent text-fg-subtle")}
    >
      {label}
      {badge > 0 && <span className="rounded-full bg-warning px-1.5 font-mono text-[10px] font-bold text-on-warning">{badge}</span>}
    </button>
  );
}
