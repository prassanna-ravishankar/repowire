import { afterEach, expect, it, vi } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import ManagedPage from "./page";
const member = {
  github_id: "2",
  login: "developer",
  linked: true,
  owner_session: true,
  role: "member",
  revision: 5,
  monthly_cents: 0,
  status: "pending",
};
const admin = { ...member, github_id: "1", login: "operator", role: "admin" };
afterEach(() => vi.unstubAllGlobals());
it("offers only GitHub when signed out", async () => {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("", { status: 401 })));
  render(<ManagedPage />);
  expect((await screen.findByText("Continue with GitHub")).closest("a")?.getAttribute("href")).toBe(
    "/managed/github/start",
  );
  expect(screen.queryByText("Managed access")).toBeNull();
});
it("keeps an ordinary member pending without loading the admin list", async () => {
  const fetcher = vi.fn().mockResolvedValue(Response.json(member));
  vi.stubGlobal("fetch", fetcher);
  render(<ManagedPage />);
  await screen.findByText(/Waiting for administrator/);
  expect(fetcher).toHaveBeenCalledTimes(1);
  expect(screen.queryByText("Managed access")).toBeNull();
});
it("confirms the ceiling, submits the displayed revision and refreshes the list", async () => {
  const requests: unknown[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (path: string, init: RequestInit) => {
      if (path === "/managed/me") return Response.json(admin);
      if (init.body) {
        requests.push(JSON.parse(String(init.body)));
        return Response.json({ saved: true });
      }
      return Response.json({
        accounts: [admin, requests.length ? { ...member, status: "approved", monthly_cents: 525 } : member],
        events: [],
      });
    }),
  );
  render(<ManagedPage />);
  fireEvent.click(await screen.findByRole("button", { name: "Manage developer" }));
  fireEvent.change(screen.getByLabelText(/Monthly ceiling/), { target: { value: "5.25" } });
  fireEvent.click(screen.getByText("Approve access"));
  expect(requests).toHaveLength(0);
  fireEvent.click(screen.getByText("Confirm"));
  await screen.findByText("$5.25/mo");
  expect(requests).toEqual([{ github_id: "2", revision: 5, status: "approved", monthly_cents: 525 }]);
});
it("keeps role changes separate from compute grants", async () => {
  const fetcher = vi
    .fn()
    .mockResolvedValueOnce(Response.json(admin))
    .mockResolvedValueOnce(Response.json({ accounts: [member], events: [] }))
    .mockResolvedValueOnce(new Response("", { status: 409 }));
  vi.stubGlobal("fetch", fetcher);
  render(<ManagedPage />);
  fireEvent.click(await screen.findByRole("button", { name: "Manage developer" }));
  fireEvent.click(screen.getByText("Grant admin role"));
  fireEvent.click(screen.getByText("Confirm"));
  await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("Refresh"));
  expect(JSON.parse(fetcher.mock.calls[2][1].body)).toEqual({ github_id: "2", revision: 5, role: "admin" });
});
