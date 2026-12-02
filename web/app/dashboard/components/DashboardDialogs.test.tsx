import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { OrphanPanesList, SettingsDialog, SpawnDialog, spawnMachines } from "./DashboardDialogs";
import type { DaemonHealth, Machine, Peer } from "../types";

const SERVICE_PEER: Peer = {
  peer_id: "peer-telegram",
  name: "telegram-claude-code",
  display_name: "telegram-claude-code",
  status: "online",
  machine: "host",
  path: "/telegram",
  backend: "claude-code",
  circle: "default",
  role: "service",
};

const HEALTH: DaemonHealth = {
  status: "ok",
  version: "0.14.3",
  relay_mode: true,
  channel: {
    status: "ready",
    configured: true,
    runtime_available: true,
    last_error: null,
  },
  acp_broker: {
    status: "degraded",
    enabled: true,
    sdk_available: false,
    manager_initialized: false,
    configured_peers: 0,
    active_clients: 0,
    in_flight: 0,
    last_error: "agent-client-protocol SDK not installed",
    permissions: { pending: 2, last_error: null },
  },
};

describe("SettingsDialog", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("shows daemon health as read-only status", async () => {
    const fetchMock = vi.fn(async () => new Response(JSON.stringify(HEALTH), {
      status: 200,
      headers: { "Content-Type": "application/json" },
    }));
    vi.stubGlobal("fetch", fetchMock);

    render(
      <SettingsDialog
        apiBase="http://daemon.test"
        isConnected
        peers={[SERVICE_PEER]}
        onClose={() => {}}
      />,
    );

    expect(await screen.findByText("0.14.3")).toBeInTheDocument();
    expect(screen.getByText("Enabled")).toBeInTheDocument();
    expect(screen.getByText("ready")).toBeInTheDocument();
    expect(screen.getByText("degraded")).toBeInTheDocument();
    expect(screen.getByText("agent-client-protocol SDK not installed")).toBeInTheDocument();
    expect(screen.getByText("2")).toBeInTheDocument();
    expect(screen.queryByRole("switch")).not.toBeInTheDocument();
    expect(screen.queryByPlaceholderText("rw_...")).not.toBeInTheDocument();
    expect(fetchMock).toHaveBeenCalledWith("http://daemon.test/health");
  });

  it("reports health fetch failures without changing connection status", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response("nope", { status: 500 })));

    render(
      <SettingsDialog
        apiBase="http://daemon.test"
        isConnected
        peers={[]}
        onClose={() => {}}
      />,
    );

    expect(screen.getByText("Running")).toBeInTheDocument();
    await waitFor(() => expect(screen.getByText("Unknown")).toBeInTheDocument());
    expect(screen.getByText("Error 500")).toBeInTheDocument();
  });
});

describe("OrphanPanesList", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("renders unlinked panes with a copyable link command", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () =>
        new Response(
          JSON.stringify({
            panes: [
              {
                pane_id: "%5",
                command: "claude",
                cwd: "/tmp/proj",
                detected_backend: "claude-code",
                confidence: "hint",
              },
            ],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        ),
      ),
    );

    render(<OrphanPanesList apiBase="http://daemon.test" />);

    expect(await screen.findByText("%5")).toBeInTheDocument();
    expect(
      screen.getByText("repowire link --pane %5 --backend claude-code"),
    ).toBeInTheDocument();
  });

  it("renders nothing when there are no orphan panes", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response(JSON.stringify({ panes: [] }), { status: 200 })),
    );

    const { container } = render(<OrphanPanesList apiBase="http://daemon.test" />);
    await waitFor(() => expect(container.querySelector('[data-testid="orphan-panes"]')).toBeNull());
  });

  it("uses a <backend> placeholder when detection is only a guess", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () =>
        new Response(
          JSON.stringify({
            panes: [
              {
                pane_id: "%6",
                command: "zsh",
                cwd: "/tmp/x",
                detected_backend: "unknown",
                confidence: "unknown",
              },
            ],
          }),
          { status: 200 },
        ),
      ),
    );

    render(<OrphanPanesList apiBase="http://daemon.test" />);
    expect(
      await screen.findByText("repowire link --pane %6 --backend <backend>"),
    ).toBeInTheDocument();
  });
});

describe("a machine that reports no capabilities (a daemon from before them)", () => {
  const m = (id: string, capabilities?: Record<string, boolean>): Machine => ({ id, kind: "daemon", backends: [], capabilities: capabilities as Record<string, boolean> });

  it("is offered for spawn, to ask its own config; one that reports them without spawn is not", () => {
    const machines = [m("new", { spawn: true, conversation: true }), m("old", {}), m("older"), m("nospawn", { conversation: true }), m("off", { spawn: false })];
    expect(spawnMachines(machines).map((x) => x.id)).toEqual(["new", "old", "older"]);
  });

  it("spawn off where requests land is named too: the answering machine, else this machine", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      if (String(input) === "/spawn/config") return new Response(JSON.stringify({ enabled: false, commands: {}, allowed_paths: [] }), { status: 200 });
      return new Response(JSON.stringify({ panes: [] }), { status: 200 });
    }));
    const { unmount } = render(<SpawnDialog apiBase="" machines={[m("laptop", {})]} selfId="laptop" onClose={() => {}} onSpawned={() => {}} />);
    expect(await screen.findByText("Spawn is disabled on laptop.")).toBeTruthy();
    unmount();
    render(<SpawnDialog apiBase="" onClose={() => {}} onSpawned={() => {}} />);
    expect(await screen.findByText("Spawn is disabled on this machine.")).toBeTruthy();
  });

  it("whose config says spawn is off: the sheet says so there, with the hint, and can't spawn", async () => {
    const posts: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const aimed = new Headers(init?.headers).get("X-Repowire-Machine");
      if (init?.method === "POST") posts.push(url);
      if (url === "/machines") return new Response(JSON.stringify({ machines: [], home_id: "laptop", self: aimed ?? "laptop" }), { status: 200 });
      if (url === "/spawn/config") return new Response(JSON.stringify({ enabled: false, commands: {}, allowed_paths: [] }), { status: 200 });
      return new Response(JSON.stringify({ panes: [] }), { status: 200 });
    }));
    render(<SpawnDialog apiBase="" machines={[m("laptop", { conversation: true }), m("old", {})]} selfId="laptop" onClose={() => {}} onSpawned={() => {}} />);
    expect((screen.getByLabelText("Machine") as HTMLSelectElement).value).toBe("old");
    expect(await screen.findByText("Spawn is disabled on old.")).toBeTruthy();
    expect(screen.getByText(/Set daemon.spawn.commands and daemon.spawn.allowed_paths in ~\/.repowire\/config.yaml there/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Spawn" })).toBeNull();
    expect(posts).toEqual([]);
  });
});

describe("SpawnDialog across machines", () => {
  const machine = (id: string, spawn: boolean): Machine => ({ id, kind: "daemon", backends: ["claude-code"], capabilities: { spawn, inbox: true } });
  const MACHINES = [machine("laptop", true), machine("desk", true), machine("pi", false)];
  const CONFIGS: Record<string, unknown> = {
    laptop: { enabled: true, commands: { "claude-code": "claude" }, allowed_paths: ["~/git"], default_circle: "team" },
    desk: { enabled: true, commands: { codex: "codex", "claude-code": "claude" }, allowed_paths: ["/srv"], default_circle: "" },
  };

  /** `direct`: a daemon reached without the relay, which ignores the machine header. */
  function mock({ direct = false } = {}) {
    const calls: { url: string; body: unknown }[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const aimed = new Headers(init?.headers).get("X-Repowire-Machine");
      const url = aimed ? `${String(input)} @${aimed}` : String(input);
      calls.push({ url, body: init?.body ? JSON.parse(String(init.body)) : null });
      const m = direct ? "laptop" : aimed ?? "laptop";
      if (url.startsWith("/machines")) {
        if (m === "gone") return new Response(JSON.stringify({ error: "machine_offline" }), { status: 404 });
        return new Response(JSON.stringify({ machines: [], home_id: "laptop", self: m }), { status: 200 });
      }
      if (url.startsWith("/spawn/config")) {
        if (m === "gone") return new Response(JSON.stringify({ error: "machine_offline" }), { status: 404 });
        return new Response(JSON.stringify(CONFIGS[m]), { status: 200 });
      }
      if (url.startsWith("/spawn")) return new Response(JSON.stringify({ ok: true }), { status: 200 });
      return new Response(JSON.stringify({ panes: [] }), { status: 200 });
    }));
    return calls;
  }

  it("picks a spawn-capable machine first, then reads that machine's backends and circle", async () => {
    const calls = mock();
    const spawned = vi.fn();
    render(<SpawnDialog apiBase="" machines={MACHINES} selfId="laptop" onClose={() => {}} onSpawned={spawned} />);
    const pick = screen.getByLabelText("Machine") as HTMLSelectElement;
    expect([...pick.options].map((o) => o.textContent)).toEqual(["laptop (this machine)", "desk"]);
    await waitFor(() => expect((screen.getByLabelText("Circle") as HTMLInputElement).value).toBe("team"));
    expect(calls.filter((c) => c.url.startsWith("/spawn/config")).map((c) => c.url)).toEqual(["/spawn/config"]);

    fireEvent.change(pick, { target: { value: "desk" } });
    await waitFor(() => expect(calls.some((c) => c.url === "/spawn/config @desk")).toBe(true));
    await waitFor(() => expect([...(screen.getByLabelText("Backend") as HTMLSelectElement).options].map((o) => o.value)).toEqual(["codex", "claude-code"]));
    // desk suggests no circle: the sheet asks, and won't spawn without one.
    expect((screen.getByLabelText("Circle") as HTMLInputElement).value).toBe("");
    expect((screen.getByLabelText("Circle") as HTMLInputElement).placeholder).toBe("name a circle");
    fireEvent.change(screen.getByLabelText("Project path"), { target: { value: "/srv/app" } });
    expect((screen.getByRole("button", { name: "Spawn" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.change(screen.getByLabelText("Circle"), { target: { value: "ops" } });
    fireEvent.click(screen.getByRole("button", { name: "Spawn" }));
    await waitFor(() => expect(spawned).toHaveBeenCalledWith("desk"));
    const post = calls.find((c) => c.url.startsWith("/spawn @"));
    expect(post).toEqual({ url: "/spawn @desk", body: { path: "/srv/app", backend: "codex", circle: "ops" } });
    // Unlinked panes are this machine's: not listed for desk.
    expect(calls.filter((c) => c.url.startsWith("/panes/orphans"))).toHaveLength(1);
  });

  it("without machines it spawns where requests land, as before", async () => {
    const calls = mock();
    const spawned = vi.fn();
    render(<SpawnDialog apiBase="" onClose={() => {}} onSpawned={spawned} />);
    expect(screen.queryByLabelText("Machine")).toBeNull();
    await waitFor(() => expect((screen.getByLabelText("Circle") as HTMLInputElement).value).toBe("team"));
    fireEvent.change(screen.getByLabelText("Project path"), { target: { value: "~/git/x" } });
    fireEvent.click(screen.getByRole("button", { name: "Spawn" }));
    await waitFor(() => expect(spawned).toHaveBeenCalledWith(undefined));
    expect(calls.find((c) => c.url.startsWith("/spawn") && c.body)?.url).toBe("/spawn");
  });

  it("an older daemon suggests no circle: none is named or sent, and the daemon applies its own", async () => {
    const posts: Record<string, unknown>[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.startsWith("/spawn/config")) return new Response(JSON.stringify({ enabled: true, commands: { "claude-code": "claude" }, allowed_paths: [] }), { status: 200 });
      if (url === "/spawn" && init?.method === "POST") {
        posts.push(JSON.parse(String(init.body)));
        return new Response(JSON.stringify({ ok: true }), { status: 200 });
      }
      return new Response(JSON.stringify({ panes: [] }), { status: 200 });
    }));
    render(<SpawnDialog apiBase="" onClose={() => {}} onSpawned={() => {}} />);
    const circle = (await screen.findByLabelText("Circle")) as HTMLInputElement;
    expect(circle.value).toBe("");
    expect(circle.placeholder).toBe("the machine's default");
    fireEvent.change(screen.getByLabelText("Project path"), { target: { value: "~/git/x" } });
    fireEvent.click(screen.getByRole("button", { name: "Spawn" }));
    await waitFor(() => expect(posts).toHaveLength(1));
    expect(posts[0]).not.toHaveProperty("circle");
  });

  it("says a machine that went away is offline", async () => {
    mock();
    render(<SpawnDialog apiBase="" machines={[machine("laptop", true), machine("gone", true)]} selfId="laptop" onClose={() => {}} onSpawned={() => {}} />);
    await waitFor(() => expect((screen.getByLabelText("Circle") as HTMLInputElement).value).toBe("team"));
    fireEvent.change(screen.getByLabelText("Machine"), { target: { value: "gone" } });
    expect((await screen.findByTestId("spawn-offline")).textContent).toBe("gone is offline.");
  });
});

describe("SpawnDialog on a daemon reached directly", () => {
  const machine = (id: string): Machine => ({ id, kind: "daemon", backends: ["claude-code"], capabilities: { spawn: true } });

  it("won't spawn on another machine when the header isn't honored (the daemon would spawn on itself)", async () => {
    const calls: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      calls.push(`${url} ${new Headers(init?.headers).get("X-Repowire-Machine")}`);
      // A daemon reached directly answers as itself, whatever machine is named.
      if (url === "/machines") return new Response(JSON.stringify({ machines: [], home_id: "laptop", self: "laptop" }), { status: 200 });
      if (url === "/spawn/config") return new Response(JSON.stringify({ enabled: true, commands: { "claude-code": "claude" }, allowed_paths: [], default_circle: "team" }), { status: 200 });
      return new Response(JSON.stringify({ panes: [] }), { status: 200 });
    }));
    render(<SpawnDialog apiBase="" machines={[machine("laptop"), machine("desk")]} selfId="laptop" onClose={() => {}} onSpawned={() => {}} />);
    await waitFor(() => expect((screen.getByLabelText("Circle") as HTMLInputElement).value).toBe("team"));
    fireEvent.change(screen.getByLabelText("Machine"), { target: { value: "desk" } });
    expect((await screen.findByTestId("spawn-direct")).textContent).toContain("talks to laptop directly");
    expect(screen.queryByRole("button", { name: "Spawn" })).toBeNull();
    // desk's config was never read, and nothing was spawned.
    expect(calls).not.toContain("/spawn/config desk");
    expect(calls.some((c) => c.startsWith("/spawn ") )).toBe(false);
  });

  it("a current daemon reached directly refuses another machine (421 machine_mismatch): the same explanation", async () => {
    const calls: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const aimed = new Headers(init?.headers).get("X-Repowire-Machine");
      calls.push(`${url} ${aimed}`);
      if (aimed === "desk") return new Response(JSON.stringify({ error: "machine_mismatch", self: "laptop", machine: "desk" }), { status: 421 });
      if (url === "/spawn/config") return new Response(JSON.stringify({ enabled: true, commands: { "claude-code": "claude" }, allowed_paths: [], default_circle: "team" }), { status: 200 });
      return new Response(JSON.stringify({ panes: [] }), { status: 200 });
    }));
    render(<SpawnDialog apiBase="" machines={[machine("laptop"), machine("desk")]} selfId="laptop" onClose={() => {}} onSpawned={() => {}} />);
    await waitFor(() => expect((screen.getByLabelText("Circle") as HTMLInputElement).value).toBe("team"));
    fireEvent.change(screen.getByLabelText("Machine"), { target: { value: "desk" } });
    expect((await screen.findByTestId("spawn-direct")).textContent).toContain("talks to laptop directly");
    expect(screen.queryByText(/Spawn is disabled/)).toBeNull();
    expect(calls).not.toContain("/spawn/config desk");
  });

  it("when the target changes by itself, the old machine's form can't spawn until the new one is checked", async () => {
    const posts: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const aimed = new Headers(init?.headers).get("X-Repowire-Machine");
      if (init?.method === "POST") posts.push(`${url} ${aimed}`);
      // desk's routing check never answers: the form stays on hold.
      if (url === "/machines" && aimed === "desk") return new Promise<Response>(() => {});
      if (url === "/spawn/config") return new Response(JSON.stringify({ enabled: true, commands: { "claude-code": "claude" }, allowed_paths: [], default_circle: "team" }), { status: 200 });
      return new Response(JSON.stringify({ panes: [] }), { status: 200 });
    }));
    const props = { apiBase: "", selfId: "laptop", onClose: () => {}, onSpawned: () => {} };
    const { rerender } = render(<SpawnDialog {...props} machines={[machine("laptop"), machine("desk")]} />);
    await screen.findByRole("button", { name: "Spawn" });
    fireEvent.change(screen.getByLabelText("Project path"), { target: { value: "~/git/x" } });
    // laptop stops offering spawn: the sheet moves to desk on its own.
    rerender(<SpawnDialog {...props} machines={[{ ...machine("laptop"), capabilities: { conversation: true } }, machine("desk")]} />);
    expect((screen.getByLabelText("Machine") as HTMLSelectElement).value).toBe("desk");
    expect(screen.queryByRole("button", { name: "Spawn" })).toBeNull();
    expect(screen.getByText(/Loading config/)).toBeTruthy();
    expect(posts).toEqual([]);
  });

  it("machines that arrive after the sheet opens are offered, and the one that can spawn is read", async () => {
    const calls: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const aimed = new Headers(init?.headers).get("X-Repowire-Machine");
      calls.push(`${url} ${aimed}`);
      if (url === "/machines") return new Response(JSON.stringify({ machines: [], home_id: "laptop", self: aimed ?? "laptop" }), { status: 200 });
      if (url === "/spawn/config") return new Response(JSON.stringify({ enabled: true, commands: { codex: "codex" }, allowed_paths: [], default_circle: "ops" }), { status: 200 });
      return new Response(JSON.stringify({ panes: [] }), { status: 200 });
    }));
    const { rerender } = render(<SpawnDialog apiBase="" onClose={() => {}} onSpawned={() => {}} />);
    expect(screen.queryByLabelText("Machine")).toBeNull();
    // Only desk can spawn; laptop answers.
    rerender(<SpawnDialog apiBase="" machines={[{ ...machine("laptop"), capabilities: { conversation: true } }, machine("desk")]} selfId="laptop" onClose={() => {}} onSpawned={() => {}} />);
    expect(((await screen.findByLabelText("Machine")) as HTMLSelectElement).value).toBe("desk");
    await waitFor(() => expect(calls).toContain("/spawn/config desk"));
    await waitFor(() => expect((screen.getByLabelText("Circle") as HTMLInputElement).value).toBe("ops"));
  });
});
