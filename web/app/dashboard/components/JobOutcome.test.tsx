import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { JobOutcome } from "./JobOutcome";
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
const resultJson = (result: unknown) => json({ result });
afterEach(() => vi.unstubAllGlobals());
it("reads selected report, real outputs and attempts without fanout", async () => {
  const fetch = vi.fn().mockResolvedValue(resultJson({ work_id: "work/one", state: "failed", summary: "Fixed the race.", artifacts: [{ name: "patch.diff" }], error: { code: "executor_died" } }));
  vi.stubGlobal("fetch", fetch);
  render(<JobOutcome apiBase="/api" refreshSignal={0} run={{ work_id: "work/one", state: "completed", runner: { attempts: [{ attempt_id: "a", status: "failed" }, { attempt_id: "b", status: "completed" }] } }} />);
  expect(await screen.findByText("Fixed the race.")).toBeInTheDocument();
  expect(screen.getByText("patch.diff")).toBeInTheDocument();
  fireEvent.click(screen.getByText("Recorded error"));
  expect(screen.getByText(/executor_died/)).toBeVisible();
  fireEvent.click(screen.getByText("Recorded attempts (2)"));
  expect(screen.getByText("Attempt 1 · failed")).toBeInTheDocument();
  expect(fetch).toHaveBeenCalledWith("/api/jobs/work%2Fone/result", expect.any(Object));
  expect(fetch).toHaveBeenCalledTimes(1);
});
it("retains summary evidence on failed result reads and permits another read", async () => {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(json({}, 503)).mockResolvedValueOnce(resultJson({ state: "completed", summary: "Recorded report" })));
  render(<JobOutcome apiBase="/api" refreshSignal={0} run={{ work_id: "a", result_summary: "Recorded summary" }} />);
  expect(await screen.findByRole("alert")).toHaveTextContent("Error 503");
  expect(screen.getByText("Recorded summary")).toBeInTheDocument();
  fireEvent.click(screen.getByRole("button", { name: "Reload report" }));
  expect(await screen.findByText("Recorded report")).toBeInTheDocument();
});
it("keeps not-ready and missing terminal report text distinct", async () => {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(resultJson({ result_state: "not_ready", status: { work_id: "a", state: "running" } })).mockResolvedValueOnce(resultJson({ state: "completed", summary: null })));
  const view = render(<JobOutcome apiBase="/api" refreshSignal={0} run={{ work_id: "a" }} />);
  expect(await screen.findByText("No final report yet.")).toBeInTheDocument();
  view.rerender(<JobOutcome apiBase="/api" refreshSignal={0} run={{ work_id: "b" }} />);
  expect(await screen.findByText("No final report text recorded.")).toBeInTheDocument();
});
it("ignores a late prior-run response", async () => {
  let finish!: (response: Response) => void;
  vi.stubGlobal("fetch", vi.fn((input: string) => input.includes("/a/") ? new Promise<Response>(resolve => { finish = resolve; }) : Promise.resolve(resultJson({ state: "completed", summary: "Current run" }))));
  const view = render(<JobOutcome apiBase="/api" refreshSignal={0} run={{ work_id: "a" }} />);
  view.rerender(<JobOutcome apiBase="/api" refreshSignal={0} run={{ work_id: "b" }} />);
  expect(await screen.findByText("Current run")).toBeInTheDocument();
  await act(async () => finish(resultJson({ state: "completed", summary: "Stale run" })));
  expect(screen.queryByText("Stale run")).not.toBeInTheDocument();
});

it.each([null, {}, { summary: "Bare result" }, { result: null }, { result: [] }, { result: {} }, { result: { state: "completed", summary: {} } }, { result: { state: "completed", artifacts: {} } }])("reports a missing or malformed result envelope as a failed read: %j", async body => {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(json(body)));
  render(<JobOutcome apiBase="/api" refreshSignal={0} run={{ work_id: "a" }} />);
  expect(await screen.findByRole("alert")).toHaveTextContent("Missing or invalid job result");
  expect(screen.queryByText("No final report text recorded.")).not.toBeInTheDocument();
});
