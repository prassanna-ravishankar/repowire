import { useCallback, useEffect, useRef, useState } from "react";
import { Check, Circle, CircleHelp, Clock3, Minus, Play, RefreshCw, X } from "lucide-react";
import type { JobRun } from "../types";
import { fetchJobRuns, runTimestamp } from "../lib/jobRuns";
import { cn } from "../lib/utils";

function runId(run: JobRun): string { return run.work_id || run.job_id || ""; }

/** Equal-sized marks describe recorded states, never durations or missing fires. */
function runAppearance(state?: string) {
  switch (state) {
    case "completed": return { Icon: Check, label: "Completed", tone: "text-success bg-success-soft" };
    case "failed": return { Icon: X, label: "Failed", tone: "text-danger bg-danger-soft" };
    case "unavailable": return { Icon: CircleHelp, label: "Unavailable", tone: "text-warning bg-warning-soft" };
    case "running": case "delivered": return { Icon: Play, label: state === "running" ? "Running" : "Delivered", tone: "text-info bg-info-soft" };
    case "waiting_input": case "blocked": return { Icon: CircleHelp, label: state === "waiting_input" ? "Waiting for input" : "Blocked", tone: "text-warning bg-warning-soft" };
    case "cancelled": case "expired": return { Icon: Minus, label: state === "cancelled" ? "Cancelled" : "Expired", tone: "text-fg-muted bg-sunken" };
    case "queued": return { Icon: Clock3, label: "Queued", tone: "text-fg-muted bg-sunken" };
    default: return { Icon: Circle, label: state || "Unknown state", tone: "text-fg-muted bg-sunken" };
  }
}

type HistoryProps = {
  apiBase: string;
  calendarId: string;
  refreshSignal: number;
  onOpenRun: (run: JobRun, trigger: HTMLButtonElement) => void;
};

export function JobRunHistory(props: HistoryProps) {
  return <History key={`${props.apiBase}\0${props.calendarId}`} {...props} />;
}

function History({ apiBase, calendarId, refreshSignal, onOpenRun }: HistoryProps) {
  const [runs, setRuns] = useState<JobRun[]>([]);
  const [next, setNext] = useState<string | null>(null);
  const [settledKey, setSettledKey] = useState("");
  const [olderLoadingKey, setOlderLoadingKey] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [reload, setReload] = useState(0);
  const requestKey = `${refreshSignal}:${reload}`;
  const loading = settledKey !== requestKey;
  const loadingOlder = olderLoadingKey === requestKey;
  const generation = useRef(0);
  const olderRequest = useRef<AbortController | null>(null);

  const readFirstPage = useCallback((controller: AbortController) => {
    const gen = ++generation.current;
    olderRequest.current?.abort();
    olderRequest.current = null;
    fetchJobRuns(apiBase, calendarId, { limit: 12, signal: controller.signal })
      .then(page => {
        if (controller.signal.aborted || generation.current !== gen) return;
        const seen = new Set<string>();
        setRuns(page.work.filter(run => { const id = runId(run); if (!id || seen.has(id)) return false; seen.add(id); return true; }));
        setNext(page.next_cursor);
        setError(null);
        setSettledKey(requestKey);
      })
      .catch(err => {
        if (!controller.signal.aborted && generation.current === gen) {
          setError(err instanceof Error ? err.message : "History read failed");
          setNext(null);
          setSettledKey(requestKey);
        }
      });
  }, [apiBase, calendarId, requestKey]);
  useEffect(() => {
    const controller = new AbortController();
    readFirstPage(controller);
    return () => { controller.abort(); olderRequest.current?.abort(); };
  }, [readFirstPage, refreshSignal, reload]);

  const loadOlder = useCallback(async () => {
    if (!next || loading || olderRequest.current) return;
    const gen = generation.current;
    const controller = new AbortController();
    olderRequest.current = controller;
    setOlderLoadingKey(requestKey);
    setError(null);
    try {
      const page = await fetchJobRuns(apiBase, calendarId, { limit: 12, cursor: next, signal: controller.signal });
      if (controller.signal.aborted || generation.current !== gen) return;
      setRuns(previous => {
        const seen = new Set(previous.map(runId));
        return [...previous, ...page.work.filter(run => { const id = runId(run); if (!id || seen.has(id)) return false; seen.add(id); return true; })];
      });
      setNext(page.next_cursor);
    } catch (err) {
      if (!controller.signal.aborted && generation.current === gen) setError(err instanceof Error ? err.message : "Older runs read failed");
    } finally {
      if (olderRequest.current === controller) olderRequest.current = null;
      if (!controller.signal.aborted && generation.current === gen) setOlderLoadingKey(null);
    }
  }, [apiBase, calendarId, next, loading, requestKey]);

  return (
    <section aria-label="Recorded runs" className="border border-border-faint bg-surface p-4">
      <div className="flex items-start justify-between gap-4">
        <div>
          <h3 className="font-headline text-base font-semibold text-fg">Recorded runs</h3>
          <p className="mt-1 text-sm text-fg-muted">Newest first. Equal spacing represents runs, not elapsed time.</p>
        </div>
        <button type="button" aria-label="Refresh run history" disabled={loading || loadingOlder} onClick={() => setReload(n => n + 1)} className="inline-flex size-11 shrink-0 items-center justify-center rounded border border-border text-fg-muted hover:bg-sunken focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:opacity-50">
          <RefreshCw aria-hidden="true" className="size-4" />
        </button>
      </div>
      {loading && runs.length > 0 && <p role="status" className="mt-3 text-xs text-fg-subtle">Refreshing recorded runs…</p>}
      {loading && runs.length === 0 ? (
        <div role="status" className="my-5 flex gap-2 text-sm text-fg-subtle">Reading recorded runs…</div>
      ) : runs.length > 0 ? (
        <>
          <div className="mt-5 overflow-x-auto pb-2" aria-busy={loading}>
            <ol aria-label="Runs, newest first" className="flex w-max min-w-full gap-1.5">
              {runs.map(run => {
                const { Icon, label, tone } = runAppearance(run.state);
                const at = runTimestamp(run);
                const time = at ? at.toLocaleString([], { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" }) : "Time unknown";
                const basis = at ? (run.timestamp_basis === "scheduled" ? "Scheduled" : "Created") : "";
                return (
                  <li key={runId(run)} className="flex-none">
                    <button type="button" onClick={event => onOpenRun(run, event.currentTarget)} aria-label={`Open ${label.toLowerCase()} run, ${basis ? basis.toLowerCase() + " " : ""}${time}, ${runId(run)}`} title={`${label} · ${basis} ${time}`} className="group flex min-h-24 w-20 flex-col items-center gap-1.5 rounded px-1 py-2 hover:bg-sunken focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent">
                      <span className={cn("flex h-10 w-7 items-center justify-center rounded-sm border border-current", tone)}><Icon aria-hidden="true" className="size-3.5" /></span>
                      <span className="max-w-full break-words text-center font-mono text-[10px] text-fg-muted">{label}</span>
                      <span className="font-mono text-[10px] tabular-nums text-fg-subtle">{at ? at.toLocaleDateString([], { month: "short", day: "numeric" }) : "Unknown"}</span>
                    </button>
                  </li>
                );
              })}
            </ol>
          </div>
          <p className="mt-2 text-xs text-fg-subtle">Select a mark to open that run’s details. Scroll to browse older marks.</p>
        </>
      ) : !error && <p className="my-5 text-sm text-fg-muted">No retained runs recorded for this job. This does not imply a run was missed.</p>}
      {error && !loading && <div role="alert" className="mt-4 text-sm text-danger"><p>{runs.length ? "Could not refresh or load older runs." : "Run history unavailable."} {error}</p><button type="button" onClick={() => next ? void loadOlder() : setReload(n => n + 1)} className="mt-1 min-h-11 underline underline-offset-4 focus-visible:outline-2 focus-visible:outline-accent">Try again</button></div>}
      {next && !loading && <button type="button" onClick={() => void loadOlder()} disabled={loadingOlder} className="mt-4 min-h-11 rounded border border-border px-3 text-sm text-fg hover:bg-sunken focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:opacity-50">{loadingOlder ? "Loading older runs…" : "Load older runs"}</button>}
      <details className="mt-4 border-t border-border-faint pt-3 text-xs leading-5 text-fg-subtle">
        <summary className="min-h-11 w-fit cursor-pointer py-3 text-fg-muted focus-visible:outline-2 focus-visible:outline-accent">About this history</summary>
        <p className="mt-2 max-w-prose">Each equal-sized mark is one recorded run, not an attempt or a measure of time. Retries belong to the same run. Older records may have expired; this is not a complete schedule ledger. Completed means the agent recorded a final report, not that its outcome was independently verified.</p>
      </details>
    </section>
  );
}
