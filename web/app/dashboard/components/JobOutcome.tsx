import { useEffect, useState } from "react";
import type { JobStatus } from "../types";

type RecordedResult = { state?: string; result_state?: string; summary?: string | null; artifacts?: unknown[]; data?: unknown; error?: unknown };

/** The existing result route is read only for the run currently being inspected. */
export function JobOutcome({ apiBase, run, refreshSignal }: { apiBase: string; run: JobStatus; refreshSignal: number }) {
  const id = run.work_id || run.job_id || "";
  const [read, setRead] = useState<{ key: string; result: RecordedResult | null; error: string | null } | null>(null);
  const [reload, setReload] = useState(0);
  const requestKey = `${apiBase}\0${id}\0${refreshSignal}\0${reload}\0${run.state || ""}\0${run.updated_at || ""}`;
  const current = read?.key === requestKey ? read : null;
  const result = current?.result;
  const error = current?.error;
  const loading = !current;
  useEffect(() => {
    const controller = new AbortController();
    fetch(`${apiBase}/jobs/${encodeURIComponent(id)}/result`, { signal: controller.signal })
      .then(async response => {
        if (!response.ok) throw new Error(`Error ${response.status}`);
        const envelope: unknown = await response.json();
        const value = envelope && typeof envelope === "object" && !Array.isArray(envelope)
          ? (envelope as { result?: unknown }).result : null;
        if (!value || typeof value !== "object" || Array.isArray(value)) throw new Error("Missing or invalid job result");
        const result = value as Record<string, unknown>;
        if ((typeof result.state !== "string" && typeof result.result_state !== "string")
          || (result.summary != null && typeof result.summary !== "string")
          || (result.artifacts != null && !Array.isArray(result.artifacts))) throw new Error("Missing or invalid job result");
        return result as RecordedResult;
      })
      .then(value => { if (!controller.signal.aborted) setRead({ key: requestKey, result: value, error: null }); })
      .catch(err => { if (!controller.signal.aborted) setRead({ key: requestKey, result: null, error: err instanceof Error ? err.message : "Report read failed" }); });
    return () => controller.abort();
  }, [apiBase, id, requestKey]);
  const summary = result?.summary || run.result_summary;
  const attempts = Array.isArray(run.runner?.attempts) ? run.runner.attempts : [];
  const outputs = result?.artifacts || [];
  return (
    <div className="mt-5 border-t border-border-faint pt-4">
      <h3 className="text-sm font-semibold text-fg">Recorded outcome</h3>
      {summary && <p className="mt-2 max-w-prose whitespace-pre-wrap break-words text-sm leading-6 text-fg">{summary}</p>}
      {!summary && <p className="mt-2 text-sm text-fg-muted">{loading ? "Reading the recorded report…" : result?.result_state === "not_ready" ? "No final report yet." : error ? "The report could not be read." : "No final report text recorded."}</p>}
      {summary && <p className="mt-1 text-xs text-fg-subtle">Agent’s recorded summary</p>}
      {error && <p role="alert" className="mt-2 text-sm text-danger">Report unavailable: {error}. <button type="button" onClick={() => setReload(n => n + 1)} className="min-h-11 underline underline-offset-4 focus-visible:outline-2 focus-visible:outline-accent">Reload report</button></p>}
      {outputs.length > 0 && <div className="mt-4"><h4 className="text-xs font-semibold text-fg-muted">Recorded outputs</h4><ul className="mt-2 space-y-1 text-sm text-fg">{outputs.map((value, index) => {
        const output = value && typeof value === "object" ? value as Record<string, unknown> : {};
        const name = typeof value === "string" ? value : typeof output.name === "string" ? output.name : typeof output.path === "string" ? output.path : `Output ${index + 1}`;
        return <li key={index} className="break-all font-mono text-xs">{name}</li>;
      })}</ul></div>}
      {attempts.length > 0 && <details className="mt-4 text-xs text-fg-muted"><summary className="min-h-11 w-fit cursor-pointer py-3 focus-visible:outline-2 focus-visible:outline-accent">Recorded attempts ({attempts.length})</summary><ol className="mt-2 space-y-2">{attempts.map((value, index) => {
        const attempt = value && typeof value === "object" ? value as Record<string, unknown> : {};
        return <li key={typeof attempt.attempt_id === "string" ? attempt.attempt_id : index}>Attempt {index + 1} · {typeof attempt.status === "string" ? attempt.status : "State unknown"}{typeof attempt.phase === "string" && <span> · {attempt.phase}</span>}</li>;
      })}</ol></details>}
      {result?.error && typeof result.error === "object" && Object.keys(result.error).length > 0 ? <details className="mt-4 text-xs text-fg-muted"><summary className="min-h-11 w-fit cursor-pointer py-3">Recorded error</summary><pre className="mt-2 overflow-auto whitespace-pre-wrap break-words">{JSON.stringify(result.error, null, 2)}</pre></details> : null}
    </div>
  );
}
