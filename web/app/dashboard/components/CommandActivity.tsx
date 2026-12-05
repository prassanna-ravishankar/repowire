import { useState } from "react";
import type { CommandRow } from "../lib/commandActivity";

/** Plain observed facts. Output is never Markdown, a link, or a command control. */
export function CommandActivity({ row }: { row: CommandRow }) {
  const [open, setOpen] = useState(false);
  const lifecycle = row.lifecycle === "running" ? "Last observed running" : row.lifecycle === "ended" ? "Ended" : "Execution unknown";
  const outcome = row.conflict ? "Conflicting observations · outcome unknown" : row.outcome === "unknown" ? "Outcome unknown" : row.outcome;
  return <section className="my-2 min-w-0 rounded border border-border-faint bg-surface-container-low p-3" aria-label="Observed command activity">
    <button type="button" aria-expanded={open} onClick={() => setOpen(!open)} className="w-full min-w-0 text-left text-sm focus-visible:outline-2 focus-visible:outline-primary">
      <span className="line-clamp-3 break-all font-mono">{row.command || "Command preview unavailable"}</span>
      <span className="block text-xs text-outline">{lifecycle} · {outcome} · Partial coverage</span>
      <span className="text-xs text-primary">{open ? "Hide observed details" : "Show observed details"}</span>
    </button>
    {open && <div className="mt-3 space-y-2 text-xs">
      <p className="text-outline">Codex command observation. This does not prove current execution or complete history.</p>
      {row.incomplete && <p>Earlier observations were clipped; outcome may be incomplete.</p>}
      <div><p>Command{row.commandCut ? " · preview truncated" : ""}</p><pre className="max-h-64 overflow-auto whitespace-pre-wrap break-all font-mono">{row.command ?? "Command not supplied"}</pre></div>
      <div><p>Output{row.outputCut ? " · preview truncated" : ""}</p><pre className="max-h-80 overflow-auto whitespace-pre-wrap break-all font-mono">{row.output === undefined || row.output === null ? "Output not supplied" : row.output === "" ? "Empty output" : row.output}</pre></div>
      <p>{row.exit === undefined || row.exit === null ? "Exit code unavailable" : `Exit code: ${row.exit}`}</p>
      <p className="break-all text-outline">Source turn: {row.turn}</p>
    </div>}
  </section>;
}
