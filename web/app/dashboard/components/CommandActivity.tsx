import { useState } from "react";
import type { CommandRow } from "../lib/commandActivity";

/** Plain observed facts. Output is never Markdown, a link, or a command control. */
export function CommandActivity({ row }: { row: CommandRow }) {
  const [open, setOpen] = useState(false);
  const lifecycle = row.lifecycle === "running" ? "Last observed running" : row.lifecycle === "ended" ? "Ended" : "Execution unknown";
  const metadata = row.kind === "mcp" || row.kind === "dynamic";
  const title = metadata ? row.metadata ? [row.metadata.server ?? row.metadata.namespace, row.metadata.tool].filter(Boolean).join(" · ") : "Tool labels unavailable" : row.command || "Command preview unavailable";
  const outcome = row.conflict ? "Conflicting observations · outcome unknown" : row.outcome === "unknown" ? "Outcome unknown" : metadata ? `Tool-reported ${row.outcome === "succeeded" ? "success" : "failure"}` : row.outcome;
  return <section className="my-2 min-w-0 rounded border border-border-faint bg-surface-container-low p-3" aria-label={metadata ? `Observed ${row.kind === "mcp" ? "MCP" : "dynamic tool"} activity` : "Observed command activity"}>
    <button type="button" aria-expanded={open} onClick={() => setOpen(!open)} className="w-full min-w-0 text-left text-sm focus-visible:outline-2 focus-visible:outline-primary">
      <span className="line-clamp-3 break-all font-mono">{title}</span>
      <span className="block text-xs text-outline">{lifecycle} · {outcome} · Partial coverage</span>
      <span className="text-xs text-primary">{open ? "Hide observed details" : "Show observed details"}</span>
    </button>
    {open && <div className="mt-3 space-y-2 text-xs">
      <p className="text-outline">{metadata ? `Codex ${row.kind === "mcp" ? "MCP" : "dynamic tool"} observation.` : "Codex command observation."} This does not prove current execution or complete history.</p>
      {row.incomplete && <p>Earlier observations were clipped; outcome may be incomplete.</p>}
      {row.sourceInconsistent && <p>Source facts inconsistent · outcome unknown.</p>}
      {metadata ? <>
        <p>{row.kind === "mcp" ? "MCP tool" : "Dynamic tool"}{row.metadata?.labelsLimited ? " · Labels shortened" : ""}</p>
        {row.metadata && <dl className="space-y-1 break-all">
          {row.metadata.server !== null && <div><dt>Server</dt><dd className="whitespace-pre-wrap">{row.metadata.server}</dd></div>}
          {row.metadata.namespace !== null && <div><dt>Namespace</dt><dd className="whitespace-pre-wrap">{row.metadata.namespace || "Not supplied"}</dd></div>}
          <div><dt>Tool</dt><dd className="whitespace-pre-wrap">{row.metadata.tool}</dd></div>
        </dl>}
        <p>Arguments, result text and error text not captured.</p>
      </> : <>
      <div><p>Command{row.commandCut ? " · preview truncated" : ""}</p><pre className="max-h-64 overflow-auto whitespace-pre-wrap break-all font-mono">{row.command ?? "Command not supplied"}</pre></div>
      <div><p>Output{row.outputCut ? " · preview truncated" : ""}</p><pre className="max-h-80 overflow-auto whitespace-pre-wrap break-all font-mono">{row.output === undefined || row.output === null ? "Output not supplied" : row.output === "" ? "Empty output" : row.output}</pre></div>
      <p>{row.exit === undefined || row.exit === null ? "Exit code unavailable" : `Exit code: ${row.exit}`}</p>
      </>}
      <p className="break-all text-outline">Source turn: {row.turn}</p>
    </div>}
  </section>;
}
