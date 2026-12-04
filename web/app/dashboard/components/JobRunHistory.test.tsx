import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { JobRunHistory } from "./JobRunHistory";
import type { JobRun } from "../types";

const run = (id: string, state = "completed", extra: Partial<JobRun> = {}): JobRun => ({ work_id: id, title: "Same title", state, timestamp_basis: "scheduled", scheduled_due_at: "2026-12-04T09:00:00Z", ...extra });
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
const props = { apiBase: "/api", calendarId: "cal-a", refreshSignal: 0, onOpenRun: vi.fn() };
afterEach(() => vi.unstubAllGlobals());

describe("JobRunHistory", () => {
  it("keeps server order and exact run identity, with neutral cancelled and unknown time", async () => {
    const rows = [run("b", "cancelled"), run("a", "future_state", { timestamp_basis: "created", scheduled_due_at: null, created_at: "not-a-time" })];
    const fetch = vi.fn().mockResolvedValue(json({ work: rows, next_cursor: null }));
    vi.stubGlobal("fetch", fetch);
    const open = vi.fn();
    render(<JobRunHistory {...props} onOpenRun={open} />);
    const list = await screen.findByRole("list", { name: "Runs, newest first" });
    const buttons = within(list).getAllByRole("button");
    expect(buttons[0]).toHaveAccessibleName(/cancelled run.*b$/);
    expect(buttons[1]).toHaveAccessibleName(/future_state run.*Time unknown, a$/);
    fireEvent.click(buttons[1]);
    expect(open).toHaveBeenCalledWith(rows[1], buttons[1]);
    expect(fetch).toHaveBeenCalledTimes(1); // summary page only; no per-run fanout
    expect(screen.queryByRole("button", { name: "Load older runs" })).not.toBeInTheDocument();
    fireEvent.click(screen.getByText("About this history"));
    expect(screen.getByText(/one recorded run, not an attempt or a measure of time/)).toBeInTheDocument();
  });

  it("appends opaque cursor pages without re-sorting or duplicate IDs", async () => {
    const fetch = vi.fn(async (input: string) => input.includes("cursor=")
      ? json({ work: [run("b"), run("c")], next_cursor: null })
      : json({ work: [run("a"), run("b")], next_cursor: "opaque+/=" }));
    vi.stubGlobal("fetch", fetch);
    render(<JobRunHistory {...props} />);
    fireEvent.click(await screen.findByRole("button", { name: "Load older runs" }));
    await waitFor(() => expect(within(screen.getByRole("list", { name: "Runs, newest first" })).getAllByRole("button")).toHaveLength(3));
    expect(fetch.mock.calls[1][0]).toContain("cursor=opaque%2B%2F%3D");
    expect(within(screen.getByRole("list", { name: "Runs, newest first" })).getAllByRole("button").map(button => button.getAttribute("aria-label")?.slice(-1))).toEqual(["a", "b", "c"]);
  });

  it("retains loaded runs on older-page failure and retries the same cursor", async () => {
    let tries = 0;
    vi.stubGlobal("fetch", vi.fn(async (input: string) => {
      if (!input.includes("cursor=")) return json({ work: [run("a")], next_cursor: "next" });
      return ++tries === 1 ? json({ detail: "offline" }, 503) : json({ work: [run("b")], next_cursor: null });
    }));
    render(<JobRunHistory {...props} />);
    fireEvent.click(await screen.findByRole("button", { name: "Load older runs" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("offline");
    expect(screen.getByRole("button", { name: /Open completed run.*a$/ })).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(await screen.findByRole("button", { name: /Open completed run.*b$/ })).toBeInTheDocument();
    expect(tries).toBe(2);
  });

  it("ignores an older response after refresh resets its generation and cursor", async () => {
    let finish!: (response: Response) => void;
    let firstPages = 0;
    vi.stubGlobal("fetch", vi.fn((input: string) => input.includes("cursor=") ? new Promise<Response>(resolve => { finish = resolve; }) : Promise.resolve(json({ work: [run(++firstPages === 1 ? "a" : "new")], next_cursor: firstPages === 1 ? "next" : null }))));
    const view = render(<JobRunHistory {...props} />);
    fireEvent.click(await screen.findByRole("button", { name: "Load older runs" }));
    view.rerender(<JobRunHistory {...props} refreshSignal={1} />);
    expect(await screen.findByRole("button", { name: /Open completed run.*new$/ })).toBeInTheDocument();
    await act(async () => finish(json({ work: [run("stale")], next_cursor: "stale" })));
    expect(screen.queryByRole("button", { name: /stale/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Load older runs" })).not.toBeInTheDocument();
  });

  it("clears old marks immediately when the template or daemon changes", async () => {
    vi.stubGlobal("fetch", vi.fn((input: string) => input.startsWith("/api/") ? Promise.resolve(json({ work: [run("old")], next_cursor: null })) : new Promise<Response>(() => {})));
    const view = render(<JobRunHistory {...props} />);
    await screen.findByRole("button", { name: /old$/ });
    view.rerender(<JobRunHistory {...props} apiBase="/other" calendarId="cal-b" />);
    expect(screen.queryByRole("button", { name: /old$/ })).not.toBeInTheDocument();
    expect(screen.getByRole("status")).toHaveTextContent("Reading recorded runs");
  });

  it("distinguishes a failed read from no retained records", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(json({ detail: "No recurring job" }, 404)).mockResolvedValueOnce(json({ work: [], next_cursor: null })));
    render(<JobRunHistory {...props} />);
    expect(await screen.findByRole("alert")).toHaveTextContent("Run history unavailable");
    expect(screen.queryByText(/No retained runs recorded/)).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(await screen.findByText(/No retained runs recorded/)).toBeInTheDocument();
  });
});
