import { cn } from "../lib/utils";

export type MobileTab = "talk" | "peers" | "mesh" | "inbox" | "jobs";

export function MobileTabs({
  activeTab,
  counts,
  eventCount,
  unread,
  onChange,
}: {
  activeTab: MobileTab;
  counts: Record<"online" | "busy" | "offline", number>;
  eventCount: number;
  unread: number;
  onChange: (tab: MobileTab) => void;
}) {
  return (
    <nav className="sticky bottom-0 z-30 col-span-full flex border-t border-border-faint bg-surface-dim pb-[max(env(safe-area-inset-bottom),0.5rem)] md:hidden">
      <MobileTabButton active={activeTab === "talk"} label="TALK" sub="conversations" onClick={() => onChange("talk")} />
      <MobileTabButton active={activeTab === "peers"} label="PEERS" sub={`${counts.online} online · ${counts.busy} busy`} onClick={() => onChange("peers")} />
      <MobileTabButton active={activeTab === "mesh"} label="MESH" sub={`${eventCount} events`} onClick={() => onChange("mesh")} />
      <MobileTabButton active={activeTab === "inbox"} label="INBOX" sub={`${unread} unread`} onClick={() => onChange("inbox")} />
      <MobileTabButton active={activeTab === "jobs"} label="JOBS" sub="tracked work" onClick={() => onChange("jobs")} />
    </nav>
  );
}

function MobileTabButton({ active, label, sub, onClick }: { active: boolean; label: string; sub: string; onClick: () => void }) {
  return (
    <button onClick={onClick} className={cn("flex flex-1 flex-col items-center gap-1 border-t-2 px-3 py-2", active ? "border-primary text-primary-fixed" : "border-transparent text-outline")}>
      <span className="font-mono text-[11px] font-semibold tracking-[0.18em]">{label}</span>
      <span className="font-mono text-[10px]">{sub}</span>
    </button>
  );
}
