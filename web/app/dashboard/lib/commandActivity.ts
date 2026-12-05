/** Only the reviewed Codex command profile. These are observations, never controls. */
export interface ActivityScope { key: string; peerId: string; runtimeSessionId: string; durableSessionId: string }
type Lifecycle = "running" | "ended" | "unknown";
type Outcome = "unknown" | "succeeded" | "failed" | "declined";
interface Fact {
  id: string; subject: string; at: string; turn: string;
  lifecycle: Lifecycle; outcome: Outcome; conflict: boolean;
  command?: string; output?: string | null; exit?: number | null;
  commandCut?: boolean; outputCut?: boolean;
}
export interface CommandRow {
  id: string; firstAt: string; turn: string; lifecycle: Lifecycle; outcome: Outcome; conflict: boolean;
  command?: string; output?: string | null; exit?: number | null; commandCut?: boolean; outputCut?: boolean; incomplete: boolean;
}
export interface ActivityWindow { key: string; facts: Fact[]; evicted: string[]; conflicts: string[]; clipped: boolean; allUncertain: boolean }
export const emptyActivity = (key: string): ActivityWindow => ({ key, facts: [], evicted: [], conflicts: [], clipped: false, allUncertain: false });
const bytes = (value: unknown) => new TextEncoder().encode(JSON.stringify(value)).length;
const record = (v: unknown): Record<string, unknown> | null => typeof v === "object" && v !== null && !Array.isArray(v) ? v as Record<string, unknown> : null;
const id = (v: unknown): v is string => typeof v === "string" && v.length > 0 && bytes(v) <= 520 && !/[\r\n\0]/.test(v);
const compare = (a: Fact, b: Fact) => a.at.localeCompare(b.at) || a.id.localeCompare(b.id);

function decode(value: unknown, scope: ActivityScope): Fact | null {
  const e = record(value);
  if (!e || e.type !== "runtime_activity" || e.version !== 1 || e.family !== "tool" || e.kind !== "command" ||
    e.peer_id !== scope.peerId || e.runtime_session_id !== scope.runtimeSessionId || e.repowire_session_id !== scope.durableSessionId || e.session_id !== scope.durableSessionId ||
    e.coverage !== "partial" || e.freshness !== "last_observed" || !id(e.id) || !id(e.subject_id) || !id(e.turn_id) ||
    typeof e.timestamp !== "string" || !Number.isFinite(Date.parse(e.timestamp))) return null;
  const s = record(e.state);
  if (!s || !["running", "ended", "unknown"].includes(s.lifecycle as string) || !["unknown", "succeeded", "failed", "declined"].includes(s.outcome as string) || typeof s.conflict !== "boolean") return null;
  const fact: Fact = { id: e.id, subject: e.subject_id, at: new Date(e.timestamp).toISOString(), turn: e.turn_id, lifecycle: s.lifecycle as Lifecycle, outcome: s.outcome as Outcome, conflict: s.conflict };
  const o = record(e.observation);
  if (!o) return e.authority === "daemon_recorded" && s.conflict && s.lifecycle === "unknown" && s.outcome === "unknown" && ["started", "completed"].includes(e.conflict_phase as string) ? fact : null;
  if (e.authority !== "bridge_observed" || o.type !== "activity_observation" || o.profile !== "codex-command-0.172.0-v1" ||
    o.runtime_session_id !== scope.runtimeSessionId || o.turn_id !== e.turn_id || !id(o.item_id) ||
    typeof o.command !== "string" || new TextEncoder().encode(o.command).length > 4096 ||
    !(o.output === null || typeof o.output === "string") || (typeof o.output === "string" && new TextEncoder().encode(o.output).length > 16384) ||
    !(o.exit_code === null || (typeof o.exit_code === "number" && Number.isSafeInteger(o.exit_code))) ||
    typeof o.command_truncated !== "boolean" || typeof o.output_truncated !== "boolean" || bytes(o) > 24576) return null;
  if (o.phase === "started") {
    if (o.status !== "inProgress" || o.output !== null || o.exit_code !== null || fact.lifecycle !== "running" || fact.outcome !== "unknown") return null;
  } else if (o.phase === "completed" && ["completed", "failed", "declined"].includes(o.status as string)) {
    const outcome = o.status === "declined" ? "declined" : o.status === "failed" || (o.exit_code !== null && (o.exit_code as number) !== 0) ? "failed" : o.exit_code === 0 ? "succeeded" : "unknown";
    if (fact.lifecycle !== "ended" || fact.outcome !== outcome) return null;
  } else return null;
  return { ...fact, command: o.command, output: o.output as string | null, exit: o.exit_code as number | null, commandCut: o.command_truncated, outputCut: o.output_truncated };
}

export function mergeActivity(prior: ActivityWindow, incoming: readonly unknown[], scope: ActivityScope): ActivityWindow {
  const state: ActivityWindow = prior.key === scope.key ? { ...prior, facts: [...prior.facts], conflicts: [...prior.conflicts], evicted: [...prior.evicted] } : emptyActivity(scope.key);
  for (const raw of incoming) {
    const fact = decode(raw, scope);
    if (!fact) continue;
    const same = state.facts.find((f) => f.id === fact.id);
    if (same) {
      if (JSON.stringify(same) !== JSON.stringify(fact) && !state.conflicts.includes(same.subject)) state.conflicts.push(same.subject);
    } else if (!state.facts.some((f) => f.subject === fact.subject && f.turn !== fact.turn)) state.facts.push(fact);
    state.facts.sort(compare);
    while (state.facts.length > 500 || new Set(state.facts.map((f) => f.subject)).size > 256 || bytes(state) > 512 * 1024) {
      const subject = state.facts[0]?.subject;
      if (!subject) { state.conflicts = []; state.evicted = []; state.allUncertain = true; break; }
      state.clipped = true;
      state.facts = state.facts.filter((f) => f.subject !== subject);
      state.conflicts = state.conflicts.filter((s) => s !== subject);
      if (!state.evicted.includes(subject)) state.evicted.push(subject);
      if (state.evicted.length > 256) { state.evicted.shift(); state.allUncertain = true; }
    }
  }
  return state;
}

export function activityRows(state: ActivityWindow): CommandRow[] {
  const rows = new Map<string, CommandRow>();
  for (const fact of [...state.facts].sort(compare)) {
    const row = rows.get(fact.subject);
    const incomplete = state.allUncertain || state.evicted.includes(fact.subject);
    if (!row) {
      rows.set(fact.subject, { id: fact.subject, firstAt: fact.at, turn: fact.turn, lifecycle: fact.lifecycle, outcome: fact.outcome, conflict: fact.conflict || state.conflicts.includes(fact.subject), command: fact.command, output: fact.output, exit: fact.exit, commandCut: fact.commandCut, outputCut: fact.outputCut, incomplete });
      continue;
    }
    const conflict = row.conflict || fact.conflict || (row.lifecycle === "ended" && fact.lifecycle === "ended" && row.outcome !== fact.outcome);
    const ended = row.lifecycle === "ended" || fact.lifecycle === "ended";
    // A start can supply missing preview but never overwrite an observed terminal result.
    if (fact.command !== undefined && (row.command === undefined || (fact.lifecycle === "ended" && row.lifecycle !== "ended"))) {
      row.command = fact.command; row.commandCut = fact.commandCut;
      if (fact.lifecycle === "ended") { row.output = fact.output; row.exit = fact.exit; row.outputCut = fact.outputCut; }
    }
    row.lifecycle = ended ? "ended" : fact.lifecycle;
    row.outcome = conflict ? "unknown" : row.lifecycle === "ended" && fact.lifecycle !== "ended" ? row.outcome : fact.outcome;
    row.conflict = conflict;
  }
  return [...rows.values()].map((row) => ({ ...row, outcome: row.conflict || row.incomplete ? "unknown" as const : row.outcome }));
}
