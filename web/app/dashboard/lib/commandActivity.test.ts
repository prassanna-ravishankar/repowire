import { describe, expect, it } from "vitest";
import { observation } from "./commandActivity.fixtures";
import { activityRows, emptyActivity, mergeActivity, type ActivityScope } from "./commandActivity";

const scope: ActivityScope = { key: "owner/machine", peerId: "p", runtimeSessionId: "runtime", durableSessionId: "durable" };
const marker = () => observation("conflict", { id: "conflict", observation: undefined, conflict_phase: "completed", authority: "daemon_recorded", state: { lifecycle: "unknown", outcome: "unknown", conflict: true } });

describe("observed command reducer", () => {
  it("joins live and retained observations without reopening a terminal call", () => {
    const state = mergeActivity(emptyActivity(scope.key), [observation("completed"), observation(), observation("completed")], scope);
    const rows = activityRows(state);
    expect(rows).toHaveLength(1);
    expect(rows[0]).toMatchObject({ lifecycle: "ended", outcome: "succeeded", output: "<script>not HTML</script>", firstAt: "2026-12-05T10:00:00.000Z" });
  });
  it("keeps references-only conflicts sticky in either order", () => {
    for (const events of [[marker(), observation(), observation("completed")], [observation("completed"), marker(), observation()]]) {
      expect(activityRows(mergeActivity(emptyActivity(scope.key), events, scope))[0]).toMatchObject({ lifecycle: "ended", outcome: "unknown", conflict: true });
    }
  });
  it("rejects foreign scope, unknown profiles and oversized previews", () => {
    const wrong = [observation("started", { peer_id: "other" }), observation("started", { runtime_session_id: "other" }), observation("started", { version: 2 })];
    const huge = observation(); huge.observation.command = "x".repeat(4097); wrong.push(huge);
    expect(activityRows(mergeActivity(emptyActivity(scope.key), wrong, scope))).toEqual([]);
  });
  it("keeps null exit unknown and declined distinct", () => {
    const event = observation("completed"); event.observation.exit_code = null;
    event.state.outcome = "unknown";
    expect(activityRows(mergeActivity(emptyActivity(scope.key), [event], scope))[0].outcome).toBe("unknown");
    event.observation.status = "declined"; event.state.outcome = "declined";
    expect(activityRows(mergeActivity(emptyActivity(scope.key), [event], scope))[0].outcome).toBe("declined");
  });
  it("bounds bytes and evicts whole subjects, never clearing uncertainty", () => {
    const events = Array.from({ length: 100 }, (_, i) => { const e = observation("completed", { id: `e${i}`, subject_id: `s${i}` }); e.observation.output = "x".repeat(16000); return e; });
    const state = mergeActivity(emptyActivity(scope.key), events, scope);
    expect(new TextEncoder().encode(JSON.stringify(state)).length).toBeLessThanOrEqual(512 * 1024);
    expect(state.clipped).toBe(true);
    expect(activityRows(state).length).toBeLessThan(100);
  });
});

it("marks different content under the same event ID as conflict while preserving the first result", () => {
  const first = observation("completed");
  const changed = observation("completed"); changed.observation.output = "different";
  const row = activityRows(mergeActivity(emptyActivity(scope.key), [first, changed], scope))[0];
  expect(row).toMatchObject({ outcome: "unknown", conflict: true, output: "<script>not HTML</script>" });
});

it("does not collapse two identical commands with distinct subject IDs", () => {
  const row = observation("completed", { id: "second", subject_id: "other" });
  expect(activityRows(mergeActivity(emptyActivity(scope.key), [observation("completed"), row], scope))).toHaveLength(2);
});

it("rejects reference-only markers claiming execution", () => {
  for (const lifecycle of ["running", "ended"]) {
    const malformed = { ...marker(), state: { lifecycle, outcome: "unknown", conflict: true } };
    expect(activityRows(mergeActivity(emptyActivity(scope.key), [malformed], scope))).toEqual([]);
  }
  expect(activityRows(mergeActivity(emptyActivity(scope.key), [marker()], scope))[0].lifecycle).toBe("unknown");
});
