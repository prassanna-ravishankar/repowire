import type { JobRun, JobRunsPage } from "../types";
import { fetchOn } from "./machines";

export interface JobRunsOptions {
  limit?: number;
  cursor?: string | null;
  machine?: string | null;
  signal?: AbortSignal;
}

/** One daemon-owned page, unchanged: no local regrouping, sorting or metrics. */
export async function fetchJobRuns(apiBase: string, calendarId: string, options: JobRunsOptions = {}): Promise<JobRunsPage> {
  const query = new URLSearchParams();
  if (options.limit !== undefined) query.set("limit", String(options.limit));
  if (options.cursor) query.set("cursor", options.cursor);
  const path = `${apiBase}/jobs/${encodeURIComponent(calendarId)}/runs`;
  const url = query.size ? `${path}?${query}` : path;
  const response = await fetchOn(url, options.machine, options.signal ? { signal: options.signal } : undefined);
  if (!response.ok) {
    let detail = `Error ${response.status}`;
    try {
      const body = await response.json();
      if (typeof body?.detail === "string") detail = body.detail;
    } catch {
      // A non-JSON error is still a failed read, never an empty history.
    }
    throw new Error(detail);
  }
  return (await response.json()) as JobRunsPage;
}

/** The selected source must be a real RFC3339 timestamp, never an inferred date. */
function parseTimestamp(value: string | null | undefined): Date | null {
  if (!value) return null;
  const parts = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.\d+)?(Z|[+-]\d{2}:\d{2})$/.exec(value);
  if (!parts) return null;
  const [, yearText, monthText, dayText, hourText, minuteText, secondText, zone] = parts;
  const year = Number(yearText), month = Number(monthText), day = Number(dayText);
  const leap = year % 4 === 0 && (year % 100 !== 0 || year % 400 === 0);
  const days = [31, leap ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31];
  if (month < 1 || month > 12 || day < 1 || day > days[month - 1]) return null;
  if (Number(hourText) > 23 || Number(minuteText) > 59 || Number(secondText) > 59) return null;
  if (zone !== "Z" && (Number(zone.slice(1, 3)) > 23 || Number(zone.slice(4, 6)) > 59)) return null;
  const instant = Date.parse(value);
  if (!Number.isFinite(instant)) return null;
  const date = new Date(instant);
  // Offset normalization must stay in the daemon's four-digit UTC year range.
  const utcYear = date.getUTCFullYear();
  return utcYear >= 0 && utcYear <= 9999 ? date : null;
}

/** Basis identifies the source, not its validity; invalid/unknown stays unknown. */
export function runTimestamp(run: JobRun): Date | null {
  if (run.timestamp_basis === "scheduled") return parseTimestamp(run.scheduled_due_at);
  if (run.timestamp_basis === "created") return parseTimestamp(run.created_at);
  return null;
}
