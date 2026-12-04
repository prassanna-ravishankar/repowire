import { afterEach, describe, expect, it, vi } from "vitest";
import type { JobRun, JobRunsPage } from "../types";
import { fetchJobRuns, runTimestamp } from "./jobRuns";

function run(overrides: Partial<JobRun> = {}): JobRun {
  return { work_id: "work-a", title: "Same title", state: "unavailable", scheduled_due_at: null, timestamp_basis: "created", ...overrides };
}

afterEach(() => vi.unstubAllGlobals());

describe("fetchJobRuns", () => {
  it("encodes the exact template and opaque cursor and targets the chosen machine", async () => {
    const page: JobRunsPage = {
      work: [run({ work_id: "work-b" }), run({ work_id: "work-a", state: "unknown-future-state" })],
      next_cursor: "server-next",
    };
    const fetch = vi.fn().mockResolvedValue(new Response(JSON.stringify(page)));
    vi.stubGlobal("fetch", fetch);
    const signal = new AbortController().signal;
    const received = await fetchJobRuns("/api", "cal/name ?", { limit: 2, cursor: "opaque+/=?&", machine: "desk", signal });
    const [path, init] = fetch.mock.calls[0];
    const url = new URL(path, "https://test.example");
    expect(url.pathname).toBe("/api/jobs/cal%2Fname%20%3F/runs");
    expect(url.searchParams.get("cursor")).toBe("opaque+/=?&");
    expect(url.searchParams.get("limit")).toBe("2");
    expect(new Headers(init.headers).get("X-Repowire-Machine")).toBe("desk");
    expect(init.signal).toBe(signal);
    // Same titles remain separate work identities, in server order and state.
    expect(received).toEqual(page);
    expect(received.work.map((row) => row.work_id)).toEqual(["work-b", "work-a"]);
    expect(fetch).toHaveBeenCalledTimes(1);
  });

  it("leaves defaults and final-page null cursor to the daemon", async () => {
    const page = { work: [], next_cursor: null };
    const fetch = vi.fn().mockResolvedValue(new Response(JSON.stringify(page)));
    vi.stubGlobal("fetch", fetch);
    expect(await fetchJobRuns("/api", "cal-one")).toEqual(page);
    expect(fetch).toHaveBeenCalledWith("/api/jobs/cal-one/runs");
  });

  it("preserves offset timestamp strings rather than grouping by local dates", async () => {
    const page = { work: [run({ scheduled_due_at: "2026-12-04T00:30:00+02:00", timestamp_basis: "scheduled" })], next_cursor: null };
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify(page))));
    expect(await fetchJobRuns("/api", "cal-one")).toEqual(page);
  });

  it("propagates a daemon error instead of pretending history is empty", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ detail: "Cursor belongs to another template" }), { status: 400 })));
    await expect(fetchJobRuns("/api", "cal-other", { cursor: "old" })).rejects.toThrow("Cursor belongs to another template");
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("missing", { status: 404 })));
    await expect(fetchJobRuns("/api", "cal-missing")).rejects.toThrow("Error 404");
  });

  it("propagates network and invalid-JSON failures", async () => {
    vi.stubGlobal("fetch", vi.fn().mockRejectedValue(new Error("offline")));
    await expect(fetchJobRuns("/api", "cal-one")).rejects.toThrow("offline");
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("not JSON")));
    await expect(fetchJobRuns("/api", "cal-one")).rejects.toThrow();
  });
});

describe("runTimestamp", () => {
  it("uses the explicit scheduled source and respects offsets", () => {
    expect(runTimestamp(run({ timestamp_basis: "scheduled", scheduled_due_at: "2026-12-04T00:30:00+02:00", created_at: "2020-01-01T00:00:00Z" }))?.toISOString()).toBe("2026-12-03T22:30:00.000Z");
  });

  it("uses a valid created fallback only when the daemon marks that basis", () => {
    expect(runTimestamp(run({ created_at: "2026-12-04T09:00:00.123456+00:00" }))?.toISOString()).toBe("2026-12-04T09:00:00.123Z");
    expect(runTimestamp(run({ timestamp_basis: "scheduled", scheduled_due_at: "invalid", created_at: "2026-12-04T09:00:00Z" }))).toBeNull();
  });

  it.each(["9999-12-31T23:00:00-02:00", "0000-01-01T00:00:00+01:00"])("keeps out-of-range normalized UTC timestamp %s unknown for either basis", (timestamp) => {
    expect(runTimestamp(run({ timestamp_basis: "created", created_at: timestamp }))).toBeNull();
    expect(runTimestamp(run({ timestamp_basis: "scheduled", scheduled_due_at: timestamp }))).toBeNull();
  });

  it.each(["0000-01-01T00:00:00Z", "9999-12-31T23:59:59Z"])("preserves valid UTC boundary year in %s", (timestamp) => {
    expect(runTimestamp(run({ timestamp_basis: "created", created_at: timestamp }))?.toISOString()).toBe(timestamp.replace("Z", ".000Z"));
    expect(runTimestamp(run({ timestamp_basis: "scheduled", scheduled_due_at: timestamp }))?.toISOString()).toBe(timestamp.replace("Z", ".000Z"));
  });

  it("keeps an unrecognized timestamp basis unknown", () => {
    const future = { ...run({ created_at: "2026-12-04T09:00:00Z" }), timestamp_basis: "future" } as unknown as JobRun;
    expect(runTimestamp(future)).toBeNull();
  });

  it.each([undefined, "", "invalid", "0", "2026-02-30T09:00:00Z", "2026-12-04T24:00:00Z", "2026-12-04T09:00:00+25:00", "2026-12-04"])("keeps invalid created source %s unknown", (created_at) => {
    expect(runTimestamp(run({ created_at }))).toBeNull();
  });
});
