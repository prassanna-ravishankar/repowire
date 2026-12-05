import { describe, expect, it } from "vitest";
import fixtures from "./toolActivity.fixtures.json";
import { activityRows, emptyActivity, mergeActivity } from "./commandActivity";
import { observation } from "./commandActivity.fixtures";
const scope = { key: "fixture", peerId: "fixture-peer", runtimeSessionId: "fixture-thread", durableSessionId: "fixture-durable" };
export const toolEvent = (name: string) => structuredClone(fixtures.examples.find((e) => e.case === name)!.synthetic_event);
const rows = (events: unknown[]) => activityRows(mergeActivity(emptyActivity(scope.key), events, scope));

describe("source-shaped synthetic MCP/dynamic metadata", () => {
  it.each(fixtures.examples)("accepts canonical $case without claiming provider execution", ({ synthetic_event: e }) => {
    const row = rows([e])[0];
    expect(row).toBeDefined();
    expect(row).toMatchObject({ kind: e.kind, lifecycle: e.state.lifecycle, outcome: e.state.outcome, conflict: e.state.conflict });
    if (e.observation) expect(row.sourceInconsistent).toBe(e.observation.source_inconsistent);
  });
  it("keeps inconsistent starts sticky in both arrival orders and never reopens an ended call", () => {
    const start = toolEvent("dynamic-start-unexpected-success-inconsistent");
    const end = toolEvent("dynamic-explicit-success");
    end.subject_id = start.subject_id; end.turn_id = start.turn_id;
    for (const events of [[start, end], [end, start]]) {
      expect(rows(events)[0]).toMatchObject({ lifecycle: "ended", outcome: "unknown", sourceInconsistent: true, conflict: false });
    }
  });
  it("rejects bodies, missing required nullable facts, unknown profiles, false omission and unsafe labels", () => {
    const mutations = [
      (o: Record<string, unknown>) => { o.arguments = "private"; },
      (o: Record<string, unknown>) => { delete o.success; },
      (o: Record<string, unknown>) => { o.profile = "future"; },
      (o: Record<string, unknown>) => { o.result_text_omitted = false; },
      (o: Record<string, unknown>) => { o.tool = "é".repeat(65); },
      (o: Record<string, unknown>) => { o.tool = "bad\nlabel"; },
      (o: Record<string, unknown>) => { o.tool = "\uD800"; },
      (o: Record<string, unknown>) => { o.error_present = false; },
    ];
    for (const change of mutations) { const e = toolEvent("dynamic-explicit-success"); change(e.observation!); expect(rows([e])).toEqual([]); }
  });
  it("keeps journal conflicts distinct and refuses identity fusion by subject", () => {
    const first = toolEvent("dynamic-explicit-success"); const other = toolEvent("mcp-explicit-failed"); other.subject_id = first.subject_id;
    const row = rows([first, other])[0];
    expect(row).toMatchObject({ kind: "dynamic", conflict: true, outcome: "unknown", sourceInconsistent: false });
    const changedItem = structuredClone(first); changedItem.id = "other-item"; changedItem.observation!.item_id = "different";
    expect(rows([first, changedItem])[0]).toMatchObject({ conflict: true, outcome: "unknown" });
    const marker = { ...first, id: "conflict", observation: undefined, authority: "daemon_recorded", conflict_phase: "completed", state: { lifecycle: "unknown", outcome: "unknown", conflict: true } };
    delete (marker as { observation?: unknown }).observation;
    expect(rows([first, marker])[0]).toMatchObject({ conflict: true, sourceInconsistent: false, outcome: "unknown" });
  });
  it("shares one subject/byte window with commands and preserves uncertainty after eviction", () => {
    const command = observation("completed", { peer_id: scope.peerId, runtime_session_id: scope.runtimeSessionId, repowire_session_id: scope.durableSessionId, session_id: scope.durableSessionId });
    command.observation.runtime_session_id = scope.runtimeSessionId;
    const many = Array.from({ length: 260 }, (_, i) => ({ ...toolEvent("dynamic-explicit-success"), id: `event-${i}`, subject_id: `subject-${i}` }));
    const early = toolEvent("dynamic-start"); early.timestamp = "2026-12-04T00:00:00Z";
    const state = mergeActivity(emptyActivity(scope.key), [early, command, ...many], scope);
    expect(state.clipped).toBe(true); expect(activityRows(state).length).toBeLessThanOrEqual(256);
    expect(new TextEncoder().encode(JSON.stringify(state)).length).toBeLessThanOrEqual(512 * 1024);
    const end = toolEvent("dynamic-explicit-success"); end.subject_id = early.subject_id; end.timestamp = "2026-12-06T00:00:00Z";
    const replay = mergeActivity(state, [end], scope); expect(activityRows(replay).find((r) => r.id === early.subject_id)).toMatchObject({ incomplete: true, outcome: "unknown" });
  });
});


it("rejects malformed native identities even when the selected scope repeats them", () => {
  for (const bad of ["", "bad\nidentity", "bad\ridentity", "bad\0identity", "é".repeat(65), "\uD800"]) {
    const event = toolEvent("dynamic-explicit-success");
    event.runtime_session_id = bad; event.observation!.runtime_session_id = bad;
    expect(activityRows(mergeActivity(emptyActivity(scope.key), [event], { ...scope, runtimeSessionId: bad }))).toEqual([]);
    const turn = toolEvent("dynamic-explicit-success"); turn.turn_id = bad; turn.observation!.turn_id = bad;
    expect(rows([turn])).toEqual([]);
    const item = toolEvent("dynamic-explicit-success"); item.observation!.item_id = bad;
    expect(rows([item])).toEqual([]);
  }
});
it("requires actual absent metadata observations for reference-only markers", () => {
  const base = toolEvent("dynamic-explicit-success");
  const marker: Record<string, unknown> = { ...base, authority: "daemon_recorded", conflict_phase: "completed", state: { lifecycle: "unknown", outcome: "unknown", conflict: true } };
  for (const value of [null, [], "invalid", undefined]) { marker.observation = value; expect(rows([marker])).toEqual([]); }
  delete marker.observation; expect(rows([marker])).toHaveLength(1);
});
