import { cn } from "../lib/utils";

export type MobileTab = "talk" | "inbox" | "agents";

/** The three places at the bottom of a phone, as in the app. */
export function MobileTabs({
  activeTab,
  needsYou,
  onChange,
}: {
  activeTab: MobileTab;
  /** The Inbox badge: open asks to the human, as on every surface. */
  needsYou: number;
  onChange: (tab: MobileTab) => void;
}) {
  return (
    <nav aria-label="Places" className="sticky bottom-0 z-30 flex border-t border-border-faint bg-surface-dim pb-[max(env(safe-area-inset-bottom),0.5rem)] md:hidden">
      <MobileTabButton active={activeTab === "inbox"} label="Inbox" badge={needsYou} onClick={() => onChange("inbox")} />
      <MobileTabButton active={activeTab === "talk"} label="Conversation" onClick={() => onChange("talk")} />
      <MobileTabButton active={activeTab === "agents"} label="Agents" onClick={() => onChange("agents")} />
    </nav>
  );
}

function MobileTabButton({ active, label, badge = 0, onClick }: { active: boolean; label: string; badge?: number; onClick: () => void }) {
  return (
    <button
      onClick={onClick}
      aria-current={active ? "page" : undefined}
      className={cn("flex flex-1 items-center justify-center gap-1.5 border-t-2 px-3 py-3 text-sm", active ? "border-primary font-semibold text-on-surface" : "border-transparent text-outline")}
    >
      {label}
      {badge > 0 && <span className="rounded-full bg-primary px-1.5 font-mono text-[10px] font-bold text-on-primary">{badge}</span>}
    </button>
  );
}
