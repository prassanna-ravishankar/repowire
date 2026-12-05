// Synthetic examples matching daemon14651 source-derived profile; not runtime recordings.
export const observation = (phase = "started", extra: Record<string, unknown> = {}) => ({
  id: `act-${phase}`, type: "runtime_activity", timestamp: phase === "started" ? "2026-12-05T10:00:00Z" : "2026-12-05T10:01:00Z",
  peer_id: "p", session_id: "durable", version: 1, family: "tool", kind: "command", subject_id: "subject",
  runtime_session_id: "runtime", repowire_session_id: "durable", turn_id: "turn", authority: "bridge_observed", coverage: "partial", freshness: "last_observed",
  observation: { type: "activity_observation", profile: "codex-command-0.172.0-v1", runtime_session_id: "runtime", turn_id: "turn", item_id: "item", phase,
    status: phase === "started" ? "inProgress" : "completed", command: "printf '<script>'", output: phase === "started" ? null : "<script>not HTML</script>", exit_code: phase === "started" ? null : 0,
    command_truncated: false, output_truncated: false },
  state: { lifecycle: phase === "started" ? "running" : "ended", outcome: phase === "started" ? "unknown" : "succeeded", conflict: false }, ...extra,
});
