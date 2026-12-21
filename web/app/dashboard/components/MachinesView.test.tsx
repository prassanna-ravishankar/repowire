import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { MachinesView } from "./MachinesView";
import type { MachinesState } from "../lib/machines";

afterEach(() => vi.unstubAllGlobals());

function state(over: Partial<MachinesState> = {}): MachinesState {
  return {
    machines: [
      { id: "zz-desk", kind: "daemon", backends: ["codex"], capabilities: { spawn: true, inbox: true, remote: true }, version: "0.22.0", schema: 24, connected_at: "2026-12-02T10:00:00Z" },
      { id: "laptop", kind: "daemon", backends: ["claude-code", "codex"], capabilities: { spawn: true, inbox: true }, version: "0.22.0", schema: 24, home: true, self: true },
      { id: "old", kind: "daemon", backends: [], capabilities: {} },
    ],
    homeId: "laptop",
    selfId: "laptop",
    homeOffline: null,
    others: ["zz-desk", "old"],
    available: true,
    settled: true,
    error: null,
    reload: vi.fn(),
    ...over,
  };
}

describe("MachinesView", () => {
  it("lists home first, with what each machine is, runs and can do", () => {
    render(<MachinesView apiBase="" state={state()} />);
    const rows = screen.getAllByTestId("machine-row");
    expect(screen.getAllByTestId("machine-id").map((e) => e.textContent)).toEqual(["laptop", "old", "zz-desk"]);
    // Connected since, only where the relay says.
    expect(rows[2].textContent).toContain("connected");
    expect(rows[1].textContent).not.toContain("connected");
    expect(within(rows[0]).getByText("home")).toBeTruthy();
    expect(within(rows[0]).getByText("this machine")).toBeTruthy();
    expect(rows[0].textContent).toContain("Claude Code, Codex");
    expect(rows[0].textContent).toContain("0.22.0 · schema 24");
    expect(rows[2].textContent).toContain("spawn, inbox, remote");
    // An older daemon advertises nothing.
    expect(rows[1].textContent).toContain("nothing advertised (an older daemon)");
    // Home has no "Make home"; a machine without an inbox can't become home.
    expect(within(rows[0]).queryByText(/Make home/)).toBeNull();
    expect((within(rows[1]).getByText("Make home…") as HTMLButtonElement).disabled).toBe(true);
  });

  it("Make home asks first, then PUTs and rereads", async () => {
    const calls: { url: string; init?: RequestInit }[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      calls.push({ url, init });
      return new Response("{}", { status: 200 });
    }));
    const s = state();
    render(<MachinesView apiBase="" state={s} />);
    const desk = screen.getAllByTestId("machine-row")[2];
    fireEvent.click(within(desk).getByText("Make home…"));
    expect(calls).toHaveLength(0);
    expect(desk.textContent).toContain("Make zz-desk home? Your inbox moves there");
    fireEvent.click(within(desk).getByText("Make home"));
    await waitFor(() => expect(s.reload).toHaveBeenCalled());
    expect(calls[0]).toMatchObject({ url: "/machines/home" });
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ id: "zz-desk" });
  });

  it("says when the relay isn't answering", () => {
    render(<MachinesView apiBase="" state={state({ relayError: "timeout", homeId: "" })} />);
    const note = screen.getByTestId("machines-relay-error");
    expect(note.querySelector("p")?.textContent).toBe("The relay isn't answering, so only this machine is listed.");
    // The relay's own words, behind a disclosure.
    const details = note.querySelector("details")!;
    expect(details.open).toBe(false);
    expect(details.textContent).toBe("Detailstimeout");
    // With home unknown, nothing offers to move it.
    expect(screen.queryByText(/Make home/)).toBeNull();
  });
});

it("offers spending controls only for the managed machine, without a home action", () => {
  render(<MachinesView apiBase="" state={state({machines:[
    { id: "laptop", kind: "daemon", home: true, backends: [], capabilities: {} },
    { id: "managed", kind: "managed", backends: ["managed"], capabilities: {} },
  ]})} />);
  expect(screen.getAllByText("Spending limits")).toHaveLength(1);
  expect(screen.queryByText("Make home…")).toBeNull();
});
