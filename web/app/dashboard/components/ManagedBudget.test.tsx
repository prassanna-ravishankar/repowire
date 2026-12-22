import { fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { ManagedBudget } from "./ManagedBudget";

afterEach(() => vi.unstubAllGlobals());

const usage = { spent_day_usd: 0.1, spent_month_usd: 1, estimated_day_usd: 0.05, held_usd: 0.2 };
const budget = {
  owner: usage,
  caps: { ownerUsdPerDay: 2, ownerUsdPerMonth: 20, agentUsdPerDay: 1, runUsdMax: 0.01 },
  agents: [
    { ...usage, agent: "scout", usd_per_day: 1, own_cap: false },
    { ...usage, agent: "helper", usd_per_day: 2, own_cap: true },
  ],
};

it("reads on demand, counts reservations and saves only edited fields including zero and reset", async () => {
  const fetcher = vi.fn().mockResolvedValueOnce(Response.json({ budget })).mockResolvedValueOnce(Response.json({
    budget: { ...budget, caps: { ...budget.caps, runUsdMax: 0.008, ownerUsdPerDay: 0 } },
  }));
  vi.stubGlobal("fetch", fetcher);
  render(<ManagedBudget />);
  expect(fetcher).not.toHaveBeenCalled();
  fireEvent.click(screen.getByText("Spending limits"));
  expect(await screen.findAllByText("$1.70 left")).toHaveLength(2);
  for (const [label, value] of [["Per run", "0.008"], ["Account per day", "0"], ["scout daily override", "0.29"], ["helper daily override", ""]]) {
    fireEvent.change(screen.getByLabelText(label), { target: { value } });
  }
  fireEvent.click(screen.getByText("Save limits"));
  await screen.findByText("Limits saved.");
  expect(fetcher.mock.calls[1][1].method).toBe("PATCH");
  expect(JSON.parse(fetcher.mock.calls[1][1].body)).toEqual({ runUsdMax: 0.008, ownerUsdPerDay: 0, agents: { scout: 0.29, helper: null } });
  expect(screen.getByText("$0.00 left")).toBeTruthy();
});

it("keeps edits after failure and requires an explicit retry", async () => {
  const fetcher = vi.fn().mockResolvedValueOnce(Response.json({ budget })).mockResolvedValueOnce(new Response("", {status:503}));
  vi.stubGlobal("fetch", fetcher);
  render(<ManagedBudget />);
  fireEvent.click(screen.getByText("Spending limits"));
  const field = await screen.findByLabelText("Account per month") as HTMLInputElement;
  fireEvent.change(field, {target:{value:"5"}});
  fireEvent.click(screen.getByText("Save limits"));
  await screen.findByRole("alert");
  expect(field.value).toBe("5");
  expect(fetcher).toHaveBeenCalledTimes(2);
});
