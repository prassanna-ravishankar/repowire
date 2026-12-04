import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { JobOutcome } from "./JobOutcome";
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
afterEach(() => vi.unstubAllGlobals());
it("reads selected report, real outputs and attempts without fanout", async () => {
  const fetch = vi.fn().mockResolvedValue(json({ summary: "Fixed the race.", artifacts: [{ name: "patch.diff" }], error: {} }));
  vi.stubGlobal("fetch", fetch);
  render(<JobOutcome apiBase="/api" refreshSignal={0} run={{ work_id: "work/one", state: "completed", runner: { attempts: [{ attempt_id: "a", status: "failed" }, { attempt_id: "b", status: "completed" }] } }} />);
  expect(await screen.findByText("Fixed the race.")).toBeInTheDocument();
  expect(screen.getByText("patch.diff")).toBeInTheDocument();
  fireEvent.click(screen.getByText("Recorded attempts (2)"));
  expect(screen.getByText("Attempt 1 · failed")).toBeInTheDocument();
  expect(fetch).toHaveBeenCalledWith("/api/jobs/work%2Fone/result", expect.any(Object));
  expect(fetch).toHaveBeenCalledTimes(1);
});
it("retains summary evidence on failed result reads and permits another read", async () => {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(json({}, 503)).mockResolvedValueOnce(json({ summary: "Recorded report" })));
  render(<JobOutcome apiBase="/api" refreshSignal={0} run={{ work_id: "a", result_summary: "Recorded summary" }} />);
  expect(await screen.findByRole("alert")).toHaveTextContent("Error 503");
  expect(screen.getByText("Recorded summary")).toBeInTheDocument();
  fireEvent.click(screen.getByRole("button", { name: "Reload report" }));
  expect(await screen.findByText("Recorded report")).toBeInTheDocument();
});
it("keeps not-ready and missing terminal report text distinct", async () => {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(json({ result_state: "not_ready" })).mockResolvedValueOnce(json({ state: "completed", summary: null })));
  const view = render(<JobOutcome apiBase="/api" refreshSignal={0} run={{ work_id: "a" }} />);
  expect(await screen.findByText("No final report yet.")).toBeInTheDocument();
  view.rerender(<JobOutcome apiBase="/api" refreshSignal={0} run={{ work_id: "b" }} />);
  expect(await screen.findByText("No final report text recorded.")).toBeInTheDocument();
});
it("ignores a late prior-run response", async () => {
  let finish!: (response: Response) => void;
  vi.stubGlobal("fetch", vi.fn((input: string) => input.includes("/a/") ? new Promise<Response>(resolve => { finish = resolve; }) : Promise.resolve(json({ summary: "Current run" }))));
  const view = render(<JobOutcome apiBase="/api" refreshSignal={0} run={{ work_id: "a" }} />);
  view.rerender(<JobOutcome apiBase="/api" refreshSignal={0} run={{ work_id: "b" }} />);
  expect(await screen.findByText("Current run")).toBeInTheDocument();
  await act(async () => finish(json({ summary: "Stale run" })));
  expect(screen.queryByText("Stale run")).not.toBeInTheDocument();
});
