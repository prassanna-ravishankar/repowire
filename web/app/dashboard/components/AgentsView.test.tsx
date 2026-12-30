import { fireEvent, render, screen, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { AgentsView, agentSections, circleTitle, machinesOf } from "./AgentsView";
import type { Peer } from "../types";
import type { ConversationRow } from "../lib/conversation";

const peer = (over: Partial<Peer>): Peer => ({
  peer_id: `repow-${over.name}`,
  name: over.name ?? "x",
  display_name: over.name ?? "x",
  status: "online",
  machine: "m",
  path: "/work/x",
  circle: "1",
  backend: "claude-code",
  ...over,
});

const ORCH = peer({ name: "orchestrator", role: "orchestrator", circle: "1" });
const BUSY = peer({ name: "builder", turn_state: "working", description: "rebasing #749" });
const IDLE = peer({ name: "idle", description: "standing by" });
const GONE = peer({ name: "gone", status: "offline", last_seen: "2026-12-01T00:00:00Z" });
const ASKER = peer({ name: "asker" });

const ROW = (peer: string, asks: number, unread = 0, over: Partial<ConversationRow> = {}): ConversationRow => ({ peer, display_name: peer, open_asks_count: asks, unread_count: unread, ...over });
const ASKING = ROW(ASKER.peer_id, 1, 2);

function view(peers: Peer[], rows: ConversationRow[] = [], handlers: Partial<Record<"onOpen" | "onSettings" | "onSpawn" | "onBroadcast", () => void>> = {}) {
  return render(
    <AgentsView
      peers={peers}
      rows={rows}
      onOpen={handlers.onOpen ?? (() => {})}
      onSettings={handlers.onSettings ?? (() => {})}
      onSpawn={handlers.onSpawn ?? (() => {})}
      onBroadcast={handlers.onBroadcast ?? (() => {})}
      selfId="laptop"
    />,
  );
}

describe("agentSections", () => {
  it("pins the orchestrator, orders working first and offline last, and calls one circle All agents", () => {
    const sections = agentSections([GONE, IDLE, ORCH, BUSY]);
    expect(sections.map((s) => s.title)).toEqual(["Orchestrator", "All agents"]);
    expect(sections[1].peers.map((p) => p.name)).toEqual(["builder", "idle", "gone"]);
    expect(sections[1].collapsible).toBe(false);
  });

  it("gives each circle a collapsible section, a bare number reading as a session", () => {
    const sections = agentSections([IDLE, peer({ name: "other", circle: "research" })]);
    expect(sections.map((s) => s.title)).toEqual(["research", "Session 1"]);
    expect(sections.every((s) => s.collapsible)).toBe(true);
    expect(circleTitle("")).toBe("Default");
  });
});

describe("AgentsView: an agent on another machine that needs you", () => {
  it("shows its needs-you count, matched by its remote parts (the id is opaque)", () => {
    // Remote because it was read from desk, not because its host's name differs.
    const far = peer({ name: "far@desk", machine: "desk", readOn: "desk" });
    const near = peer({ name: "near", machine: "laptop.local" });
    view([far, near], [ROW("opaque-7f3", 1, 0, { remote: { machine: "desk", peer_id: far.peer_id } })]);
    const row = (name: string) => screen.getByRole("button", { name: new RegExp(`^Open ${name}:`) });
    expect(row("far@desk").textContent).toContain("1 needs you");
    expect(row("near").textContent).not.toContain("needs you");
  });
});

describe("agentSections by machine", () => {
  const LAPTOP = peer({ name: "a", machine: "laptop.local", circle: "team" });
  const DESK = peer({ name: "b", machine: "desk.local", readOn: "desk", circle: "team" });
  const DESK2 = peer({ name: "c", machine: "desk.local", readOn: "desk", circle: "1" });

  it("groups by machine, the orchestrator still pinned", () => {
    const sections = agentSections([ORCH, LAPTOP, DESK, DESK2], "machine", "laptop");
    expect(sections.map((s) => s.title)).toEqual(["Orchestrator", "desk", "laptop"]);
    expect(sections[1].peers.map((p) => p.name).sort()).toEqual(["b", "c"]);
    expect(sections[1].key).toBe("machine:desk");
  });

  it("lists the machines once, sorted", () => {
    expect(machinesOf([LAPTOP, DESK, DESK2], "laptop")).toEqual(["desk", "laptop"]);
    // Without /machines nothing names home's machine, so home's agents have none.
    expect(machinesOf([LAPTOP, DESK, DESK2])).toEqual(["desk"]);
  });
});

describe("AgentsView without /machines (an older daemon)", () => {
  it("names no machine, not even the host's: no grouping choice, no row machine", () => {
    window.localStorage.setItem("repowire.agents.groupBy", "machine");
    render(<AgentsView peers={[peer({ name: "a", machine: "my-laptop.local" }), peer({ name: "b", machine: "3f9c2a1b7d0e" })]} onOpen={() => {}} onSettings={() => {}} onSpawn={() => {}} onBroadcast={() => {}} />);
    expect(screen.queryByRole("radiogroup", { name: "Group agents by" })).toBeNull();
    expect(screen.queryByTestId("row-machine")).toBeNull();
    expect(document.body.textContent).not.toMatch(/my-laptop\.local|3f9c2a1b7d0e/);
    window.localStorage.clear();
  });
});

describe("AgentsView across machines", () => {
  const LAPTOP = peer({ name: "a", machine: "laptop.local", circle: "team" });
  // As GET /peers?machines=all gives another machine's agent: its name says where.
  const DESK = peer({ name: "b@desk", machine: "desk", readOn: "desk", circle: "team" });

  it("on one machine: no grouping choice and no machine on rows", () => {
    window.localStorage.clear();
    view([IDLE, BUSY]);
    expect(screen.queryByRole("radiogroup", { name: "Group agents by" })).toBeNull();
    expect(screen.queryByTestId("row-machine")).toBeNull();
  });

  it("across machines: another machine's row says where by its name, this machine's adds nothing, and By machine regroups (and is remembered)", () => {
    window.localStorage.clear();
    const { unmount } = view([LAPTOP, DESK]);
    expect(screen.getByRole("button", { name: /^Open a:/ }).textContent).not.toContain("laptop");
    expect(screen.getByRole("button", { name: /^Open b@desk:/ })).toBeTruthy();
    expect(screen.queryByTestId("row-machine")).toBeNull();
    expect(screen.getByRole("region", { name: "All agents" })).toBeTruthy();

    fireEvent.click(screen.getByRole("radio", { name: "By machine" }));
    expect(screen.getByRole("region", { name: "desk" })).toBeTruthy();
    expect(screen.getByRole("region", { name: "laptop" })).toBeTruthy();
    // The section names the machine, so the rows don't repeat it.
    expect(screen.queryByTestId("row-machine")).toBeNull();

    unmount();
    view([LAPTOP, DESK]);
    expect(screen.getByRole("radio", { name: "By machine" }).getAttribute("aria-checked")).toBe("true");
    window.localStorage.clear();
  });

  it("by machine, rows add no machine even where the section names none (the orchestrator, a lone group)", () => {
    window.localStorage.setItem("repowire.agents.groupBy", "machine");
    const O1 = peer({ name: "orch", peer_id: "repow-o1", role: "orchestrator", machine: "laptop.local" });
    const O2 = peer({ name: "orch@desk", peer_id: "repow-o2", role: "orchestrator", machine: "desk", readOn: "desk" });
    view([O1, O2, LAPTOP, DESK]);
    const orchestrators = within(screen.getByRole("region", { name: "Orchestrator" }));
    expect(orchestrators.getByRole("button", { name: /^Open orch:/ }).textContent).not.toContain("laptop");
    expect(orchestrators.getByRole("button", { name: /^Open orch@desk:/ })).toBeTruthy();
    expect(within(screen.getByRole("region", { name: "desk" })).queryByTestId("row-machine")).toBeNull();
    // A search that leaves one machine's group: still no machine added to this machine's row.
    fireEvent.change(screen.getByLabelText("Search agents"), { target: { value: "laptop" } });
    expect(within(screen.getByRole("region", { name: "All agents" })).getByRole("button", { name: /^Open a:/ })).toBeTruthy();
    expect(screen.queryByTestId("row-machine")).toBeNull();
    window.localStorage.clear();
  });

  it("a machine search finds home's agents once /machines names home", () => {
    const props = { onOpen: () => {}, onSettings: () => {}, onSpawn: () => {}, onBroadcast: () => {} };
    // The same peers throughout: only the machine answering becomes known.
    const peers = [LAPTOP, DESK];
    const { rerender } = render(<AgentsView {...props} peers={peers} />);
    fireEvent.change(screen.getByLabelText("Search agents"), { target: { value: "laptop" } });
    expect(screen.queryByRole("button", { name: /^Open a:/ })).toBeNull();
    rerender(<AgentsView {...props} peers={peers} selfId="laptop" />);
    expect(screen.getByRole("button", { name: /^Open a:/ })).toBeTruthy();
  });

  it("search finds an agent by its machine", () => {
    view([LAPTOP, DESK]);
    fireEvent.change(screen.getByLabelText("Search agents"), { target: { value: "laptop" } });
    expect(screen.queryByRole("button", { name: /^Open b@desk:/ })).toBeNull();
    expect(screen.getByRole("button", { name: /^Open a:/ })).toBeTruthy();
  });
});

describe("local only", () => {
  it("badges a section that names a reserved circle, from circle_shared; absent is unknown, so no badge", () => {
    const sections = agentSections([
      peer({ name: "a", circle: "1", circle_shared: false }),
      peer({ name: "b", circle: "team", circle_shared: true }),
      peer({ name: "c", circle: "old" }),
    ]);
    expect(sections.filter((s) => s.localOnly).map((s) => s.title)).toEqual(["Session 1"]);
  });

  it("a single section reads All agents and names no circle, so no badge", () => {
    expect(agentSections([peer({ name: "a", circle: "1", circle_shared: false })])[0].localOnly).toBe(false);
  });

  it("shows the badge on the section and a Machines button only when machines exist", () => {
    const onMachines = vi.fn();
    render(
      <AgentsView
        peers={[peer({ name: "a", circle: "1", circle_shared: false }), peer({ name: "b", circle: "team", circle_shared: true })]}
        onOpen={() => {}}
        onMachines={onMachines}
        onSettings={() => {}}
        onSpawn={() => {}}
        onBroadcast={() => {}}
      />,
    );
    expect(within(screen.getByRole("region", { name: "Session 1" })).getByTestId("local-only")).toBeTruthy();
    expect(within(screen.getByRole("region", { name: "team" })).queryByTestId("local-only")).toBeNull();
    fireEvent.click(screen.getByLabelText("Machines"));
    expect(onMachines).toHaveBeenCalled();
  });

  it("no Machines button on a daemon without machines", () => {
    view([IDLE]);
    expect(screen.queryByLabelText("Machines")).toBeNull();
  });
});

describe("AgentsView", () => {
  // #1399: a new hook that has not taken over from the old one is said, not hidden.
  it("says when an agent's hook handover has stalled", () => {
    view([peer({ name: "stalled", description: "standing by", handover_pending_since: "2026-12-15T10:00:00Z" }), IDLE]);
    const row = (name: string) => screen.getByRole("button", { name: new RegExp(`^Open ${name}:`) });
    expect(row("stalled").textContent).toContain("Hook handover stalled");
    expect(row("idle").textContent).not.toContain("Hook handover stalled");
  });

  it("shows each agent's state, status line and counts", () => {
    view([ORCH, BUSY, IDLE, GONE, ASKER], [ASKING]);
    const row = (name: string) => screen.getByRole("button", { name: new RegExp(`^Open ${name}:`) });
    expect(within(row("builder")).getByTestId("badge-working")).toBeTruthy();
    expect(row("builder").textContent).toContain("Working · rebasing #749");
    expect(within(row("asker")).getByTestId("badge-asking")).toBeTruthy();
    expect(within(row("asker")).getByTestId("count-asks").textContent).toBe("1 needs you");
    expect(within(row("asker")).getByTestId("count-unread").textContent).toBe("2");
    expect(within(row("idle")).getByTestId("badge-online")).toBeTruthy();
    expect(row("idle").textContent).toContain("standing by");
    expect(row("gone").textContent).toContain("Last seen");
    expect(within(row("idle")).getByTestId("agent-runtime").textContent).toBe("Claude Code");
  });

  it("searches by name, description and circle, and opens an agent", () => {
    const onOpen = vi.fn();
    view([ORCH, BUSY, IDLE], [], { onOpen });
    fireEvent.change(screen.getByLabelText("Search agents"), { target: { value: "rebasing" } });
    expect(screen.queryByRole("button", { name: /^Open idle:/ })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /^Open builder:/ }));
    expect(onOpen).toHaveBeenCalledWith(BUSY);
  });

  it("carries Settings in its header (Jobs is hidden for now), and spawn and broadcast in More", () => {
    const handlers = { onSettings: vi.fn(), onSpawn: vi.fn(), onBroadcast: vi.fn() };
    view([IDLE], [], handlers);
    expect(screen.queryByRole("button", { name: "Jobs" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Settings" }));
    fireEvent.click(screen.getByRole("button", { name: "More" }));
    fireEvent.click(screen.getByRole("menuitem", { name: /Spawn/ }));
    fireEvent.click(screen.getByRole("button", { name: "More" }));
    fireEvent.click(screen.getByRole("menuitem", { name: /Broadcast/ }));
    expect(handlers.onSettings).toHaveBeenCalled();
    expect(handlers.onSpawn).toHaveBeenCalled();
    expect(handlers.onBroadcast).toHaveBeenCalled();
  });

  it("collapses a circle", () => {
    view([IDLE, peer({ name: "other", circle: "research" })]);
    fireEvent.click(screen.getByRole("button", { name: /Session 1/ }));
    expect(screen.queryByRole("button", { name: /^Open idle:/ })).toBeNull();
    expect(screen.getByRole("button", { name: /^Open other:/ })).toBeTruthy();
  });
});

describe("AgentsView labels (#832)", () => {
  it("a row reads by its label (another machine's says where); no label, the display name; this machine's add nothing", () => {
    const LAB = peer({ name: "repowire-3-claude-code", label: "Repowire 3", machine: "laptop.local" });
    const FAR = peer({ name: "bob-claude-code@desk", label: "Bob on desk", machine: "desk", readOn: "desk" });
    const PLAIN = peer({ name: "plain" });
    view([LAB, FAR, PLAIN]);
    expect(screen.getByRole("button", { name: /^Open Repowire 3:/ }).textContent).toContain("R3");
    expect(screen.getByRole("button", { name: /^Open Bob on desk:/ })).toBeTruthy();
    expect(screen.getByRole("button", { name: /^Open plain:/ })).toBeTruthy();
  });
});

describe("AgentsView without labels (a daemon before #832)", () => {
  it("a row reads by its display name, bare (@ is for handles), a blank label included", () => {
    view([peer({ name: "plain" }), peer({ name: "blank", label: "" })]);
    expect(screen.getByRole("button", { name: /^Open plain:/ }).textContent).not.toContain("@");
    expect(screen.getByRole("button", { name: /^Open blank:/ }).textContent).not.toContain("@");
  });
});

describe("AgentsView search with labels (#832)", () => {
  it("finds an agent by the label its row shows, and still by its handle", () => {
    view([peer({ name: "repowire-3-claude-code", label: "Repowire 3" }), peer({ name: "plain" })]);
    fireEvent.change(screen.getByLabelText("Search agents"), { target: { value: "Repowire 3" } });
    expect(screen.getByRole("button", { name: /^Open Repowire 3:/ })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /^Open plain:/ })).toBeNull();
    fireEvent.change(screen.getByLabelText("Search agents"), { target: { value: "repowire-3" } });
    expect(screen.getByRole("button", { name: /^Open Repowire 3:/ })).toBeTruthy();
  });
});

describe("AgentsView: lines each agent changed (GET /peers/changes)", () => {
  it("ends the row with +N −M, only the numbers tinted, as one unit; nothing before the first edit", () => {
    const changes = { [BUSY.peer_id]: { session_id: "s1", added: 120, removed: 34, files: 5 }, [IDLE.peer_id]: { session_id: "s2", added: 0, removed: 0, files: 0 } };
    render(<AgentsView peers={[BUSY, IDLE]} changes={changes} onOpen={() => {}} onSettings={() => {}} onSpawn={() => {}} onBroadcast={() => {}} />);
    const counts = screen.getAllByTestId("change-counts");
    expect(counts).toHaveLength(1);
    expect(counts[0].textContent).toBe("+120 −34");
    expect(counts[0].className).toContain("whitespace-nowrap");
    expect(counts[0].querySelector(".text-success")?.textContent).toBe("+120");
    expect(counts[0].querySelector(".text-danger")?.textContent).toBe("−34");
    const row = screen.getByRole("button", { name: /Open builder/ });
    expect(row.getAttribute("aria-label")).toContain("120 lines added, 34 removed");
    expect(row.textContent).toContain("rebasing #749 · +120");
  });
});
