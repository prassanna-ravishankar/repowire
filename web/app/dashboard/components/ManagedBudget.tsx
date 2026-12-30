"use client";

import { useState } from "react";
import { Button, inputClass, labelClass, Modal } from "../../ui";

type Usage = { spent_day_usd: number; spent_month_usd: number; estimated_day_usd: number; held_usd: number };
type Budget = {
  ceiling_usd_per_month?: number | null;
  caps: { ownerUsdPerDay: number; ownerUsdPerMonth: number; agentUsdPerDay: number; runUsdMax: number };
  owner: Usage;
  agents: (Usage & { agent: string; usd_per_day: number; own_cap: boolean })[];
};
const money = new Intl.NumberFormat("en-US", { style: "currency", currency: "USD", maximumFractionDigits: 6 });
const usd = (n: number) => money.format(n);
const labels = {
  ownerUsdPerDay: "Account per day",
  ownerUsdPerMonth: "Account per month",
  runUsdMax: "Per run",
  agentUsdPerDay: "Default per agent daily",
};
const capKeys = Object.keys(labels) as (keyof typeof labels)[];

function UsageRow({ label, spent, held, cap }: { label: string; spent: number; held: number; cap: number }) {
  return (
    <div className="space-y-1">
      <div className="flex flex-wrap justify-between gap-1">
        <strong className="break-all">{label}</strong>
        <span className="font-mono">{usd(Math.max(0, cap - spent - held))} left</span>
      </div>
      <div className="h-1 overflow-hidden rounded bg-border" aria-hidden="true">
        <div className="h-full bg-accent" style={{ width: (cap ? Math.min(100, 100 * (spent + held) / cap) : 100) + "%" }} />
      </div>
      <p className="text-fg-muted">{usd(spent)} spent · {usd(held)} reserved · {usd(cap)} limit</p>
    </div>
  );
}

export function ManagedBudget() {
  const [open, setOpen] = useState(false);
  const [budget, setBudget] = useState<Budget | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [saved, setSaved] = useState(false);
  const [draft, setDraft] = useState<Record<string, string>>({});

  async function load(patch?: Record<string, unknown>) {
    setBusy(true);
    setSaved(false);
    setError("");
    try {
      const response = await fetch("/dashboard/managed-budget", {
        cache: "no-store", credentials: "same-origin",
        ...(patch && { method: "PATCH", headers: { "Content-Type": "application/json" }, body: JSON.stringify(patch) }),
      });
      if (response.status === 401 || response.status === 403) throw new Error("Open the Managed account page and check your GitHub sign-in and linked relay.");
      if (response.status === 404) throw new Error("Open the relay dashboard with the owner key to manage spending.");
      if (response.status === 400) throw new Error("Check the amounts and agent names, then try again.");
      if (!response.ok) throw new Error();
      const { budget: result } = await response.json();
      if (!result?.caps || !Array.isArray(result.agents)) throw new Error();
      setBudget(result);
      setDraft({});
      setSaved(Boolean(patch));
    } catch (e) {
      setError(e instanceof Error && e.message.startsWith("Open the") ? e.message :
        e instanceof Error && e.message.startsWith("Check the") ? e.message :
        patch ? "Could not confirm changes. Reopen to check current limits." : "Could not load spending limits. Try again.");
    } finally {
      setBusy(false);
    }
  }

  function field(key: string, label: string, current: number | null) {
    const run = key === "runUsdMax";
    return (
      <label className="block min-w-0">
        <span className={labelClass}>{label}</span>
        <input aria-label={label} type="number" inputMode="decimal" min="0" max={run ? 100 : 10000}
          step={run ? 0.0001 : 0.01} required={!key.startsWith("agent:")} className={inputClass + " mt-1"}
          value={draft[key] ?? current ?? ""} placeholder="Use default"
          onChange={e => {
            setSaved(false);
            setError("");
            setDraft({ ...draft, [key]: e.target.value });
          }} />
      </label>
    );
  }

  function save() {
    const patch: Record<string, unknown> = {};
    const agents = [];
    for (const [key, value] of Object.entries(draft)) {
      if (key.startsWith("agent:")) agents.push([key.slice(6), value === "" ? null : Number(value)]);
      else patch[key] = Number(value);
    }
    if (agents.length) patch.agents = Object.fromEntries(agents);
    void load(patch);
  }

  return (
    <div className="mt-3 pl-6">
      <Button variant="secondary" onClick={() => { setOpen(true); setBudget(null); void load(); }}>Spending limits</Button>
      {open && <Modal title="Managed spending" onClose={() => { if (!busy) setOpen(false); }}>
        {budget && <form className="space-y-4 text-xs text-fg" onSubmit={e => { e.preventDefault(); save(); }}>
          <UsageRow label="Today" cap={budget.caps.ownerUsdPerDay} spent={budget.owner.spent_day_usd} held={budget.owner.held_usd} />
          <UsageRow label="This month" cap={Math.min(budget.caps.ownerUsdPerMonth, budget.ceiling_usd_per_month ?? Infinity)} spent={budget.owner.spent_month_usd} held={budget.owner.held_usd} />
          {budget.ceiling_usd_per_month != null && <p>Administrator ceiling {usd(budget.ceiling_usd_per_month)}/month. The lower limit applies.</p>}
          {budget.owner.estimated_day_usd > 0 && <p>Today includes {usd(budget.owner.estimated_day_usd)} in estimated usage.</p>}
          <fieldset disabled={busy} className="space-y-3">
            <legend className="font-semibold">Model limits in USD</legend>
            <div className="grid grid-cols-2 gap-3">
              {capKeys.map(k => <div key={k}>{field(k, labels[k], budget.caps[k])}</div>)}
            </div>
            <p className="text-fg-muted">Zero blocks new runs. Active runs keep their reservations. Limits reset at midnight UTC, monthly on the first. The pilot also caps each run at $0.01. Runs require enough room for the full cost estimate.</p>
            {budget.agents.map(a => <div key={a.agent} className="space-y-2 border-t border-border pt-3">
              <UsageRow label={a.agent} cap={a.usd_per_day} spent={a.spent_day_usd} held={a.held_usd} />
              {field("agent:" + a.agent, a.agent + " daily override", a.own_cap ? a.usd_per_day : null)}
            </div>)}
            <p className="text-fg-muted">Leave an override blank to use the default. Account limits still apply.</p>
            <div className="flex items-center justify-between gap-2">
              <Button variant="ghost" onClick={() => setOpen(false)}>Close</Button>
              <Button type="submit" variant="primary" disabled={!Object.keys(draft).length}>Save limits</Button>
            </div>
          </fieldset>
        </form>}
        {busy && <p role="status">{budget ? "Saving…" : "Loading…"}</p>}
        {saved && <p role="status" className="mt-2 text-sm">Limits saved.</p>}
        {error && <p role="alert" className="mt-2 text-sm text-danger">{error}{error.startsWith("Open the Managed") && <a className="ml-1 underline" href="/managed">Managed account</a>}</p>}
      </Modal>}
    </div>
  );
}
