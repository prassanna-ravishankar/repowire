import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { JobsView } from "./JobsView";
import type { JobsResponse } from "../types";

/** The jobs list, as the first (paged) request or a legacy one. */
function isJobsList(url: string): boolean {
  return /\/jobs\?view=summary(&|$)/.test(url);
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

const QUEUED_JOB = {
  job_id: "work-1",
  title: "Audit docs",
  kind: "review",
  state: "queued",
  circle: "default",
  created_at: "2026-05-01T10:00:00Z",
  updated_at: "2026-05-01T10:05:00Z",
  due_at: "2026-05-01T11:00:00Z",
  execution: {
    prompt: { body: "Review the docs IA." },
    target: { path: "/repo/repowire", backend: "codex", profile: "fast" },
    delivery: { kind: "ask" },
  },
};

const RECURRING_JOB = {
  calendar_id: "cal-1",
  title: "Nightly maintenance",
  kind: "maintenance",
  state: "active",
  cron: "@daily",
  circle: "default",
  created_at: "2026-05-01T09:00:00Z",
  updated_at: "2026-05-01T09:00:00Z",
  next_due_at: "2026-05-02T09:00:00Z",
  execution: {
    prompt: { body: "Run the maintenance pass." },
    target: { path: "/repo/repowire", backend: "claude-code" },
    delivery: { kind: "notify" },
  },
};

const FAILED_JOB = {
  ...QUEUED_JOB,
  job_id: "work-failed",
  title: "Fix CI",
  state: "failed",
  result_summary: "pytest failed" as string | null,
  progress_events: [{ at: "2026-05-01T10:10:00Z", note: "runner failed" }],
};

const UNAVAILABLE_JOB = {
  ...QUEUED_JOB,
  job_id: "work-unavailable",
  title: "Recover peer",
  state: "unavailable",
  result_summary: "peer offline",
};

const COMPLETED_JOB = {
  ...QUEUED_JOB,
  job_id: "work-completed",
  title: "Ship release",
  state: "completed",
  result_summary: "done",
};

const CANCELLED_RECURRING_JOB = {
  ...RECURRING_JOB,
  calendar_id: "cal-cancelled",
  title: "Old schedule",
  state: "cancelled",
};

describe("JobsView", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("renders daemon jobs and recurring templates", async () => {
    const payload: JobsResponse = {
      work: [{ ...QUEUED_JOB, execution: { target: QUEUED_JOB.execution.target, delivery: QUEUED_JOB.execution.delivery } }],
      recurring: [{ ...RECURRING_JOB, execution: { target: RECURRING_JOB.execution.target, delivery: RECURRING_JOB.execution.delivery } }],
    };
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (isJobsList(url)) return jsonResponse(payload);
      if (url.endsWith("/jobs/work-1/status")) return jsonResponse({ status: QUEUED_JOB });
      if (url.endsWith("/jobs/cal-1/status")) return jsonResponse({ status: RECURRING_JOB });
      return jsonResponse({ detail: "not found" }, 404);
    });
    vi.stubGlobal("fetch", fetchMock);

    render(<JobsView apiBase="http://daemon.test" refreshSignal={0} />);

    expect((await screen.findAllByText("Audit docs")).length).toBeGreaterThan(0);
    expect(screen.getByText("Nightly maintenance")).toBeInTheDocument();
    expect(await screen.findByText("Review the docs IA.")).toBeInTheDocument();
    expect(screen.getAllByText("active").length).toBeGreaterThan(0);
    expect(fetchMock).toHaveBeenCalledWith("http://daemon.test/jobs?view=summary&limit=100");
    expect(fetchMock).toHaveBeenCalledWith(
      "http://daemon.test/jobs/work-1/status",
      expect.any(Object),
    );

    fireEvent.click(screen.getByText("Nightly maintenance"));
    expect(await screen.findByText("Run the maintenance pass.")).toBeInTheDocument();
    expect(fetchMock).toHaveBeenCalledWith(
      "http://daemon.test/jobs/cal-1/status",
      expect.any(Object),
    );
  });

  it("cancels a recurring template through the jobs control route", async () => {
    let current = RECURRING_JOB;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (isJobsList(url)) return jsonResponse({ work: [], recurring: [current] });
      if (url.endsWith("/jobs/cal-1/status")) return jsonResponse({ status: current });
      if (url.endsWith("/jobs/cal-1/cancel") && init?.method === "POST") {
        current = { ...RECURRING_JOB, state: "cancelled" };
        return jsonResponse({ status: current });
      }
      return jsonResponse({ detail: "not found" }, 404);
    });
    vi.stubGlobal("fetch", fetchMock);

    render(<JobsView apiBase="http://daemon.test" refreshSignal={0} />);

    fireEvent.click(await screen.findByRole("button", { name: /cancel/i }));

    await waitFor(() => {
      expect(fetchMock).toHaveBeenCalledWith(
        "http://daemon.test/jobs/cal-1/cancel",
        expect.objectContaining({
          method: "POST",
          body: JSON.stringify({ reason: "dashboard" }),
        }),
      );
    });
    await waitFor(() => expect(screen.getAllByText("cancelled").length).toBeGreaterThan(0));
  });

  it("offers retry and run controls for failed work jobs", async () => {
    let current = FAILED_JOB;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (isJobsList(url)) return jsonResponse({ work: [current], recurring: [] });
      if (url.endsWith("/jobs/work-failed/status")) return jsonResponse({ status: current });
      if (url.endsWith("/jobs/work-failed/retry") && init?.method === "POST") {
        current = { ...FAILED_JOB, state: "queued", result_summary: null };
        return jsonResponse({ status: current });
      }
      return jsonResponse({ detail: "not found" }, 404);
    });
    vi.stubGlobal("fetch", fetchMock);

    render(<JobsView apiBase="http://daemon.test" refreshSignal={0} />);

    expect(await screen.findByRole("button", { name: /retry/i })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /run now/i })).toBeInTheDocument();
    expect(screen.getByText("runner failed")).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /retry/i }));

    await waitFor(() => {
      expect(fetchMock).toHaveBeenCalledWith(
        "http://daemon.test/jobs/work-failed/retry",
        expect.objectContaining({ method: "POST" }),
      );
    });
    await waitFor(() => expect(screen.getAllByText("queued").length).toBeGreaterThan(0));
  });

  it("separates retryable terminal work from closed jobs", async () => {
    const payload: JobsResponse = {
      work: [FAILED_JOB, COMPLETED_JOB],
      recurring: [],
    };
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (isJobsList(url)) return jsonResponse(payload);
      if (url.endsWith("/jobs/work-failed/status")) return jsonResponse({ status: FAILED_JOB });
      if (url.endsWith("/jobs/work-completed/status")) return jsonResponse({ status: COMPLETED_JOB });
      return jsonResponse({ detail: "not found" }, 404);
    });
    vi.stubGlobal("fetch", fetchMock);

    render(<JobsView apiBase="http://daemon.test" refreshSignal={0} />);

    expect(await screen.findByText("needs attention")).toBeInTheDocument();
    expect(screen.getAllByText("closed").length).toBeGreaterThan(0);
    expect(screen.getAllByText("Fix CI").length).toBeGreaterThan(0);
    expect(screen.getByText("Ship release")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /retry/i })).toBeInTheDocument();
  });

  it("groups, counts and labels by the daemon's group: a months-old failure is closed, not needs attention", async () => {
    const payload: JobsResponse = {
      work: [
        { ...FAILED_JOB, group: "closed" },
        { ...QUEUED_JOB, group: "attention" },
        { ...COMPLETED_JOB, group: "closed" },
      ],
      recurring: [{ ...RECURRING_JOB, group: "active" }],
    };
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) =>
      isJobsList(String(input)) ? jsonResponse(payload) : jsonResponse({ detail: "not found" }, 404)));

    render(<JobsView apiBase="http://daemon.test" refreshSignal={0} />);

    const attention = (await screen.findByText("needs attention")).closest("section")!;
    expect(attention.textContent).toContain("Audit docs");
    expect(attention.textContent).not.toContain("Fix CI");
    const metric = (label: string) => screen.getAllByText(label).map((el) => el.previousElementSibling?.textContent).find((v) => v !== undefined && v !== null);
    expect(metric("attention")).toBe("1");
    expect(metric("active")).toBe("1");
    expect(metric("closed")).toBe("2");
  });

  it("an older daemon without group: grouped by state, as before", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) =>
      isJobsList(String(input)) ? jsonResponse({ work: [FAILED_JOB, QUEUED_JOB], recurring: [] }) : jsonResponse({ detail: "not found" }, 404)));
    render(<JobsView apiBase="http://daemon.test" refreshSignal={0} />);
    const attention = (await screen.findByText("needs attention")).closest("section")!;
    expect(attention.textContent).toContain("Fix CI");
    expect(attention.textContent).not.toContain("Audit docs");
  });

  it("shows an explicit detail error while keeping summary rows usable", async () => {
    const payload: JobsResponse = {
      work: [QUEUED_JOB],
      recurring: [RECURRING_JOB],
    };
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (isJobsList(url)) return jsonResponse(payload);
      if (url.endsWith("/jobs/work-1/status")) return jsonResponse({ detail: "stale daemon" }, 500);
      if (url.endsWith("/jobs/cal-1/status")) return jsonResponse({ status: RECURRING_JOB });
      return jsonResponse({ detail: "not found" }, 404);
    });
    vi.stubGlobal("fetch", fetchMock);

    render(<JobsView apiBase="http://daemon.test" refreshSignal={0} />);

    await waitFor(() => expect(screen.getAllByText("Audit docs").length).toBeGreaterThan(0));
    expect(await screen.findByText("detail unavailable")).toBeInTheDocument();
    expect(screen.getByText(/The list is still loaded from the jobs summary view/)).toBeInTheDocument();

    fireEvent.click(screen.getByText("Nightly maintenance"));

    expect(await screen.findByText("Run the maintenance pass.")).toBeInTheDocument();
  });

  it("ignores a detail response that arrives after the selection moved on", async () => {
    const payload: JobsResponse = {
      work: [QUEUED_JOB],
      recurring: [RECURRING_JOB],
    };
    let failStale: () => void = () => {};
    const staleDetail = new Promise<Response>((resolve) => {
      failStale = () => resolve(jsonResponse({ detail: "stale daemon" }, 500));
    });
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (isJobsList(url)) return jsonResponse(payload);
      // Like a real network response racing an abort, this ignores the signal.
      if (url.endsWith("/jobs/work-1/status")) return staleDetail;
      if (url.endsWith("/jobs/cal-1/status")) return jsonResponse({ status: RECURRING_JOB });
      return jsonResponse({ detail: "not found" }, 404);
    });
    vi.stubGlobal("fetch", fetchMock);

    render(<JobsView apiBase="http://daemon.test" refreshSignal={0} />);

    await waitFor(() => expect(fetchMock).toHaveBeenCalledWith("http://daemon.test/jobs/work-1/status", expect.any(Object)));
    fireEvent.click(screen.getByText("Nightly maintenance"));
    expect(await screen.findByText("Run the maintenance pass.")).toBeInTheDocument();

    await act(async () => {
      failStale();
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
    // The stale request's failure must not land on the job now selected.
    expect(screen.queryByText(/Error 500/)).not.toBeInTheDocument();
    expect(screen.queryByText("detail unavailable")).not.toBeInTheDocument();
    expect(screen.getByText("Run the maintenance pass.")).toBeInTheDocument();
  });

  it("filters jobs by attention and recurring rows", async () => {
    const payload: JobsResponse = {
      work: [QUEUED_JOB, FAILED_JOB, UNAVAILABLE_JOB, COMPLETED_JOB],
      recurring: [RECURRING_JOB, CANCELLED_RECURRING_JOB],
    };
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (isJobsList(url)) return jsonResponse(payload);
      if (url.endsWith("/jobs/work-1/status")) return jsonResponse({ status: QUEUED_JOB });
      if (url.endsWith("/jobs/work-failed/status")) return jsonResponse({ status: FAILED_JOB });
      if (url.endsWith("/jobs/work-unavailable/status")) return jsonResponse({ status: UNAVAILABLE_JOB });
      if (url.endsWith("/jobs/work-completed/status")) return jsonResponse({ status: COMPLETED_JOB });
      if (url.endsWith("/jobs/cal-1/status")) return jsonResponse({ status: RECURRING_JOB });
      if (url.endsWith("/jobs/cal-cancelled/status")) return jsonResponse({ status: CANCELLED_RECURRING_JOB });
      return jsonResponse({ detail: "not found" }, 404);
    });
    vi.stubGlobal("fetch", fetchMock);

    render(<JobsView apiBase="http://daemon.test" refreshSignal={0} />);

    await waitFor(() => expect(screen.getAllByText("Audit docs").length).toBeGreaterThan(0));
    fireEvent.click(screen.getByRole("button", { name: "Attention" }));

    expect(screen.getAllByText("Fix CI").length).toBeGreaterThan(0);
    expect(screen.getByText("Recover peer")).toBeInTheDocument();
    expect(screen.queryByText("Audit docs")).not.toBeInTheDocument();
    expect(screen.queryByText("Ship release")).not.toBeInTheDocument();
    expect(await screen.findByText("runner failed")).toBeInTheDocument();
    expect(fetchMock).toHaveBeenCalledWith(
      "http://daemon.test/jobs/work-failed/status",
      expect.any(Object),
    );

    fireEvent.click(screen.getByRole("button", { name: "Recurring" }));

    expect(screen.getAllByText("Nightly maintenance").length).toBeGreaterThan(0);
    expect(screen.getByText("Old schedule")).toBeInTheDocument();
    expect(screen.queryByText("Fix CI")).not.toBeInTheDocument();
    expect(await screen.findByText("Run the maintenance pass.")).toBeInTheDocument();
    expect(fetchMock).toHaveBeenCalledWith(
      "http://daemon.test/jobs/cal-1/status",
      expect.any(Object),
    );
  });

  it("clears detail when a filter has no matching jobs", async () => {
    const payload: JobsResponse = {
      work: [QUEUED_JOB],
      recurring: [],
    };
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (isJobsList(url)) return jsonResponse(payload);
      if (url.endsWith("/jobs/work-1/status")) return jsonResponse({ status: QUEUED_JOB });
      return jsonResponse({ detail: "not found" }, 404);
    });
    vi.stubGlobal("fetch", fetchMock);

    render(<JobsView apiBase="http://daemon.test" refreshSignal={0} />);

    expect(await screen.findByText("Review the docs IA.")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Attention" }));

    expect(screen.getByText("no matching jobs")).toBeInTheDocument();
    expect(screen.getByText("select a job")).toBeInTheDocument();
    expect(screen.queryByText("Review the docs IA.")).not.toBeInTheDocument();
  });

  it("pages a daemon that answers with next_cursor, by group, with load older", async () => {
    const older = { ...COMPLETED_JOB, job_id: "work-older", title: "Old release", updated_at: "2026-04-01T10:00:00Z" };
    const calls: string[] = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      calls.push(url);
      const q = new URL(url).searchParams;
      if (url.includes("/jobs?")) {
        if (q.get("group") === "attention") return jsonResponse({ work: [FAILED_JOB], recurring: [], next_cursor: null });
        if (q.get("cursor") === "c1") return jsonResponse({ work: [older, COMPLETED_JOB], recurring: [], next_cursor: null });
        return jsonResponse({ work: [QUEUED_JOB, COMPLETED_JOB], recurring: [RECURRING_JOB], next_cursor: "c1" });
      }
      return jsonResponse({ status: QUEUED_JOB });
    });
    vi.stubGlobal("fetch", fetchMock);

    render(<JobsView apiBase="http://daemon.test" refreshSignal={0} />);
    expect((await screen.findAllByText("Audit docs")).length).toBeGreaterThan(0);
    expect(screen.getAllByText("1+").length).toBeGreaterThan(0);

    fireEvent.click(screen.getByRole("button", { name: /load older jobs/i }));
    expect(await screen.findByText("Old release")).toBeInTheDocument();
    expect(calls).toContain("http://daemon.test/jobs?view=summary&limit=100&cursor=c1");
    // merged by id: the completed job from both pages is listed once
    expect(screen.getAllByText("Ship release")).toHaveLength(1);
    expect(screen.queryByRole("button", { name: /load older jobs/i })).not.toBeInTheDocument();
    expect(screen.getByText("Nightly maintenance")).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /^attention$/i }));
    expect((await screen.findAllByText("Fix CI")).length).toBeGreaterThan(0);
    expect(calls).toContain("http://daemon.test/jobs?view=summary&limit=100&group=attention");
  });

  it("falls back to the complete list for an older daemon, even when it starts on a filtered tab", async () => {
    const calls: string[] = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      calls.push(url);
      if (new URL(url).searchParams.has("group")) return jsonResponse({ detail: "unexpected" }, 400);
      if (isJobsList(url)) return jsonResponse({ work: [QUEUED_JOB, FAILED_JOB], recurring: [] });
      return jsonResponse({ status: QUEUED_JOB });
    });
    vi.stubGlobal("fetch", fetchMock);

    render(<JobsView apiBase="http://daemon.test" refreshSignal={0} />);
    expect((await screen.findAllByText("Audit docs")).length).toBeGreaterThan(0);
    fireEvent.click(screen.getByRole("button", { name: /^attention$/i }));
    expect((await screen.findAllByText("Fix CI")).length).toBeGreaterThan(0);
    expect(calls.some((u) => u.includes("group="))).toBe(false);
    expect(screen.queryByRole("button", { name: /load older jobs/i })).not.toBeInTheDocument();
    expect(screen.queryByText(/\d\+$/)).not.toBeInTheDocument();
  });

  it("ignores a tab's first page that arrives after a later tab's", async () => {
    const held: Record<string, (r: Response) => void> = {};
    const fetchMock = vi.fn((input: RequestInfo | URL) => {
      const url = String(input);
      const q = new URL(url).searchParams;
      if (!url.includes("/jobs?")) return Promise.resolve(jsonResponse({ status: FAILED_JOB }));
      const group = q.get("group");
      if (!group) return Promise.resolve(jsonResponse({ work: [COMPLETED_JOB], recurring: [], next_cursor: null }));
      return new Promise<Response>((resolve) => { held[group] = resolve; });
    });
    vi.stubGlobal("fetch", fetchMock);

    render(<JobsView apiBase="http://daemon.test" refreshSignal={0} />);
    expect((await screen.findAllByText("Ship release")).length).toBeGreaterThan(0);
    fireEvent.click(screen.getByRole("button", { name: /^active$/i }));
    await waitFor(() => expect(held.active).toBeDefined());
    fireEvent.click(screen.getByRole("button", { name: /^attention$/i }));
    await waitFor(() => expect(held.attention).toBeDefined());

    await act(async () => held.attention(jsonResponse({ work: [FAILED_JOB], recurring: [], next_cursor: null })));
    await act(async () => held.active(jsonResponse({ work: [QUEUED_JOB], recurring: [], next_cursor: "from-active" })));

    expect((await screen.findAllByText("Fix CI")).length).toBeGreaterThan(0);
    expect(screen.queryByText("Audit docs")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /load older jobs/i })).not.toBeInTheDocument();
  });

  it("drops a load-older page that a refresh made stale, and continues from the fresh cursor", async () => {
    const older = { ...COMPLETED_JOB, job_id: "work-older", title: "Old release" };
    let heldOlder: ((r: Response) => void) | undefined;
    let firstPages = 0;
    const calls: string[] = [];
    const fetchMock = vi.fn((input: RequestInfo | URL) => {
      const url = String(input);
      calls.push(url);
      const q = new URL(url).searchParams;
      if (!url.includes("/jobs?")) return Promise.resolve(jsonResponse({ status: QUEUED_JOB }));
      if (q.get("cursor") === "c1") return new Promise<Response>((resolve) => { heldOlder = resolve; });
      if (q.get("cursor") === "fresh") return Promise.resolve(jsonResponse({ work: [older], recurring: [], next_cursor: null }));
      firstPages += 1;
      return Promise.resolve(jsonResponse({ work: [QUEUED_JOB], recurring: [], next_cursor: firstPages === 1 ? "c1" : "fresh" }));
    });
    vi.stubGlobal("fetch", fetchMock);

    render(<JobsView apiBase="http://daemon.test" refreshSignal={0} />);
    fireEvent.click(await screen.findByRole("button", { name: /load older jobs/i }));
    await waitFor(() => expect(heldOlder).toBeDefined());
    fireEvent.click(screen.getByRole("button", { name: /refresh jobs/i }));
    await waitFor(() => expect(firstPages).toBe(2));
    await act(async () => heldOlder!(jsonResponse({ work: [older], recurring: [], next_cursor: null })));

    expect(screen.queryByText("Old release")).not.toBeInTheDocument();
    fireEvent.click(await screen.findByRole("button", { name: /load older jobs/i }));
    expect(await screen.findByText("Old release")).toBeInTheDocument();
    expect(calls).toContain("http://daemon.test/jobs?view=summary&limit=100&cursor=fresh");
  });

  it("does not continue the previous tab's list while the new tab loads", async () => {
    const calls: string[] = [];
    let holdTab: ((r: Response) => void) | null = null;
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = String(input);
      calls.push(url);
      const q = new URL(url).searchParams;
      if (!url.includes("/jobs?")) return Promise.resolve(jsonResponse({ status: QUEUED_JOB }));
      if (q.get("group") === "attention") return new Promise<Response>((resolve) => { holdTab = resolve; });
      if (q.get("cursor")) return Promise.resolve(jsonResponse({ work: [COMPLETED_JOB], recurring: [], next_cursor: null }));
      return Promise.resolve(jsonResponse({ work: [QUEUED_JOB], recurring: [], next_cursor: "all-c1" }));
    }));
    render(<JobsView apiBase="http://daemon.test" refreshSignal={0} />);
    const older = await screen.findByRole("button", { name: /load older jobs/i });
    fireEvent.click(screen.getByRole("button", { name: /^attention$/i }));
    await waitFor(() => expect(holdTab).not.toBeNull());
    fireEvent.click(older);
    await act(async () => {
      holdTab!(jsonResponse({ work: [FAILED_JOB], recurring: [], next_cursor: null }));
    });
    expect((await screen.findAllByText("Fix CI")).length).toBeGreaterThan(0);
    expect(calls.some((u) => u.includes("cursor=all-c1"))).toBe(false);
    expect(screen.queryByText("Ship release")).not.toBeInTheDocument();
  });
});



it("opens exact history run outside the list page in existing detail and retains the strip on back", async () => {
  const template = { ...RECURRING_JOB, last_occurrence_work_id: "work-latest" };
  const historyRun = (id: string) => ({ work_id: id, title: "Nightly maintenance", state: "completed", scheduled_due_at: "2026-05-01T09:00:00Z", timestamp_basis: "scheduled" });
  const fetchMock = vi.fn(async (input: RequestInfo | URL, _init?: RequestInit) => {
    const url = String(input);
    if (isJobsList(url)) return jsonResponse({ work: [], recurring: [template] });
    if (url.includes("/jobs/cal-1/runs")) return jsonResponse({ work: [historyRun(url.includes("cursor=") ? "work-older" : "work-latest")], next_cursor: url.includes("cursor=") ? null : "next" });
    if (url.endsWith("/jobs/cal-1/status")) return jsonResponse({ status: template });
    if (url.endsWith("/jobs/work-older/status")) return jsonResponse({ status: { ...historyRun("work-older"), execution: { prompt: { body: "Older occurrence prompt" } } } });
    if (url.endsWith("/jobs/work-older/result")) return jsonResponse({ result: { work_id: "work-older", state: "completed", summary: "Older recorded report", artifacts: [{ name: "audit.txt" }] } });
    return jsonResponse({}, 404);
  });
  vi.stubGlobal("fetch", fetchMock);
  render(<JobsView apiBase="/api" refreshSignal={0} />);
  fireEvent.click(await screen.findByRole("button", { name: "Load older runs" }));
  fireEvent.click(await screen.findByRole("button", { name: /Open completed run.*work-older$/ }));
  expect(await screen.findByText("Older recorded report")).toBeInTheDocument();
  expect(await screen.findByText("Older occurrence prompt")).toBeInTheDocument();
  expect(screen.getByText("audit.txt")).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "Back to Nightly maintenance" })).toHaveFocus();
  expect(fetchMock.mock.calls.filter(([input]) => String(input).includes("/jobs/work-latest/"))).toHaveLength(0);
  await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Back to Nightly maintenance" })); });
  expect(screen.getByRole("button", { name: /Open completed run.*work-older$/ })).toBeInTheDocument();
  expect(fetchMock.mock.calls.filter(([input]) => String(input).includes("/jobs/cal-1/runs"))).toHaveLength(2);
  expect(fetchMock.mock.calls.every(([, init]) => !init?.method || init.method === "GET")).toBe(true);
});
