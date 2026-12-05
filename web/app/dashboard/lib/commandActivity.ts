/** Reviewed sealed Codex activity profiles. Observations, never controls. */
export interface ActivityScope { key: string; peerId: string; runtimeSessionId: string; durableSessionId: string }
export type ActivityKind = "command" | "mcp" | "dynamic";
export interface ToolMetadata { server: string | null; namespace: string | null; tool: string; labelsLimited: boolean; sourceInconsistent: boolean }
type Lifecycle = "running" | "ended" | "unknown";
type Outcome = "unknown" | "succeeded" | "failed" | "declined";
interface Fact {
  kind: ActivityKind; nativeItem?: string; metadata?: ToolMetadata;
  id: string; subject: string; at: string; turn: string;
  lifecycle: Lifecycle; outcome: Outcome; conflict: boolean;
  command?: string; output?: string | null; exit?: number | null;
  commandCut?: boolean; outputCut?: boolean;
}
export interface CommandRow {
  kind?: ActivityKind; metadata?: ToolMetadata; sourceInconsistent?: boolean;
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
  if (!e || e.type !== "runtime_activity" || e.version !== 1 || e.family !== "tool" || !["command", "mcp", "dynamic"].includes(e.kind as string) ||
    e.peer_id !== scope.peerId || e.runtime_session_id !== scope.runtimeSessionId || e.repowire_session_id !== scope.durableSessionId || e.session_id !== scope.durableSessionId ||
    e.coverage !== "partial" || e.freshness !== "last_observed" || !id(e.id) || !id(e.subject_id) || !id(e.turn_id) ||
    typeof e.timestamp !== "string" || !Number.isFinite(Date.parse(e.timestamp))) return null;
  const s = record(e.state);
  if (!s || !["running", "ended", "unknown"].includes(s.lifecycle as string) || !["unknown", "succeeded", "failed", "declined"].includes(s.outcome as string) || typeof s.conflict !== "boolean") return null;
  const fact: Fact = { kind: e.kind as ActivityKind, id: e.id, subject: e.subject_id, at: new Date(e.timestamp).toISOString(), turn: e.turn_id, lifecycle: s.lifecycle as Lifecycle, outcome: s.outcome as Outcome, conflict: s.conflict };
  if (fact.kind !== "command" && (!nativeID(scope.runtimeSessionId) || !nativeID(fact.turn))) return null;
  const o = record(e.observation);
  if (fact.kind !== "command" && !o && Object.hasOwn(e, "observation")) return null;
  if (!o) return e.authority === "daemon_recorded" && s.conflict && s.lifecycle === "unknown" && s.outcome === "unknown" && ["started", "completed"].includes(e.conflict_phase as string) ? fact : null;
  if (fact.kind !== "command") return decodeTool(o, fact, scope, e.authority);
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

const toolKeys = ["type", "profile", "runtime_session_id", "turn_id", "item_id", "phase", "status", "server", "namespace", "tool", "labels_limited", "success", "error_present", "source_inconsistent", "input_omitted", "result_text_omitted", "error_text_omitted"];
const scalar = (v: string) => !/[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/u.test(v);
const label = (v: unknown): v is string => typeof v === "string" && scalar(v) && new TextEncoder().encode(v).length <= 128 && !/[\x00-\x1f\x7f]/.test(v);
const nativeID = (v: unknown): v is string => typeof v === "string" && v.length > 0 && scalar(v) && new TextEncoder().encode(v).length <= 128 && !/[\r\n\0]/.test(v);
const nullableBool = (v: unknown) => v === null || typeof v === "boolean";
function decodeTool(o: Record<string, unknown>, fact: Fact, scope: ActivityScope, authority: unknown): Fact | null {
  if (authority !== "bridge_observed" || Object.keys(o).length !== toolKeys.length || !toolKeys.every((k) => Object.hasOwn(o, k)) ||
    o.type !== "activity_observation" || o.profile !== (fact.kind === "mcp" ? "codex-mcp-v1" : "codex-dynamic-v1") ||
    o.runtime_session_id !== scope.runtimeSessionId || o.turn_id !== fact.turn || !nativeID(o.item_id) ||
    !label(o.tool) || !o.tool || !(o.server === null || label(o.server)) || !(o.namespace === null || label(o.namespace)) ||
    !nullableBool(o.success) || !nullableBool(o.error_present) || typeof o.labels_limited !== "boolean" || typeof o.source_inconsistent !== "boolean" ||
    o.input_omitted !== true || o.result_text_omitted !== true || o.error_text_omitted !== true) return null;
  if (fact.kind === "mcp" ? !(typeof o.server === "string" && o.server.length > 0 && o.namespace === null && o.success === null) : o.server !== null || o.error_present !== null) return null;
  const started = o.phase === "started" && o.status === "inProgress";
  const completed = o.phase === "completed" && (o.status === "completed" || o.status === "failed");
  if (!started && !completed) return null;
  const inconsistent = started ? o.success !== null || o.error_present === true : fact.kind === "mcp" ? o.status === "completed" && o.error_present === true : o.success !== null && ((o.status === "completed" && o.success === false) || (o.status === "failed" && o.success === true));
  const outcome = started || inconsistent ? "unknown" : o.status === "failed" ? "failed" : fact.kind === "dynamic" && o.success === true ? "succeeded" : "unknown";
  if (o.source_inconsistent !== inconsistent || fact.lifecycle !== (started ? "running" : "ended") || fact.outcome !== outcome || fact.conflict) return null;
  return { ...fact, nativeItem: o.item_id, metadata: { server: o.server as string | null, namespace: o.namespace as string | null, tool: o.tool, labelsLimited: o.labels_limited, sourceInconsistent: inconsistent } };
}

export function mergeActivity(prior: ActivityWindow, incoming: readonly unknown[], scope: ActivityScope): ActivityWindow {
  const state: ActivityWindow = prior.key === scope.key ? { ...prior, facts: [...prior.facts], conflicts: [...prior.conflicts], evicted: [...prior.evicted] } : emptyActivity(scope.key);
  for (const raw of incoming) {
    const fact = decode(raw, scope);
    if (!fact) continue;
    const same = state.facts.find((f) => f.id === fact.id);
    if (same) {
      if (JSON.stringify(same) !== JSON.stringify(fact) && !state.conflicts.includes(same.subject)) state.conflicts.push(same.subject);
    } else if (state.facts.some((f) => f.subject === fact.subject && (f.turn !== fact.turn || f.kind !== fact.kind || (f.nativeItem !== undefined && fact.nativeItem !== undefined && f.nativeItem !== fact.nativeItem)))) {
      if (!state.conflicts.includes(fact.subject)) state.conflicts.push(fact.subject);
    } else state.facts.push(fact);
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
      rows.set(fact.subject, { kind: fact.kind, metadata: fact.metadata, sourceInconsistent: fact.metadata?.sourceInconsistent ?? false, id: fact.subject, firstAt: fact.at, turn: fact.turn, lifecycle: fact.lifecycle, outcome: fact.outcome, conflict: fact.conflict || state.conflicts.includes(fact.subject), command: fact.command, output: fact.output, exit: fact.exit, commandCut: fact.commandCut, outputCut: fact.outputCut, incomplete });
      continue;
    }
    const conflict = row.conflict || fact.conflict || (row.lifecycle === "ended" && fact.lifecycle === "ended" && row.outcome !== fact.outcome);
    const ended = row.lifecycle === "ended" || fact.lifecycle === "ended";
    // A start can supply missing preview but never overwrite an observed terminal result.
    if (fact.command !== undefined && (row.command === undefined || (fact.lifecycle === "ended" && row.lifecycle !== "ended"))) {
      row.command = fact.command; row.commandCut = fact.commandCut;
      if (fact.lifecycle === "ended") { row.output = fact.output; row.exit = fact.exit; row.outputCut = fact.outputCut; }
    }
    if (fact.metadata && (!row.metadata || (fact.lifecycle === "ended" && row.lifecycle !== "ended"))) row.metadata = fact.metadata;
    row.sourceInconsistent = row.sourceInconsistent || fact.metadata?.sourceInconsistent || false;
    row.lifecycle = ended ? "ended" : fact.lifecycle;
    row.outcome = conflict ? "unknown" : row.lifecycle === "ended" && fact.lifecycle !== "ended" ? row.outcome : fact.outcome;
    row.conflict = conflict;
    if (row.sourceInconsistent) row.outcome = "unknown";
  }
  return [...rows.values()].map((row) => ({ ...row, outcome: row.conflict || row.incomplete || row.sourceInconsistent ? "unknown" as const : row.outcome }));
}
