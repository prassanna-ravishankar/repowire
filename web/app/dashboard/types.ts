export interface Peer {
  peer_id: string;
  name: string;
  display_name: string;
  /** The name a person reads ("Orchestrator", "Repowire 3", "Bob on desk"),
   *  from the daemon; absent for the human, a nameless agent or an older daemon. */
  label?: string;
  /** How a viewer on another machine names it, given by its own daemon when
   *  it knows its machine id: its handle (display_name@machine) and its label
   *  ("Bob on desk"). Read in place of display_name and label when this
   *  dashboard reads the agent's machine directly. */
  remote_name?: string;
  remote_label?: string;
  /** How to send to it (peer_id@machine), given by the daemon while the relay is on. */
  address?: string;
  /** The dashboard's own: the machine this row was read from through the
   *  tunnel (peersOn); absent for home's rows. Not from the daemon. */
  readOn?: string;
  status: "online" | "busy" | "offline";
  turn_state?: "idle" | "working" | "awaiting_input" | "pending_first_turn" | null;
  machine: string;
  path: string;
  tmux_session?: string;
  pane_id?: string | null;
  backend?: string;
  model?: string | null;
  circle: string;
  /** Whether the circle spans the owner's machines; reserved circles are
   * local only. Absent from an older daemon: unknown (rfcs/machines.md). */
  circle_shared?: boolean;
  role?: "agent" | "service" | "orchestrator" | "human";
  last_seen?: string;
  description?: string;
  // Provenance: where the peer came from and whether the mesh may address it.
  // Flattened on the wire; a peer registered before provenance existed reads
  // as source "unknown" and addressable.
  source?: "hook" | "codex-app-server" | "unknown";
  initiator?: "user" | "agent" | "system";
  parent_runtime_id?: string;
  parent_peer_id?: string | null;
  ephemeral?: boolean;
  addressable?: boolean;
  addressable_reason?: string;
  metadata?: {
    branch?: string;
    agent_nickname?: string;
    git_status?: {
      ahead: number;
      behind: number;
      dirty: number;
      staged: number;
    };
    [key: string]: unknown;
  };
}

/** The list group the daemon puts a job in (its 7-day Attention rule decides attention). */
export type JobGroup = "active" | "attention" | "closed";

export interface JobStatus {
  /** Absent on a daemon older than the field: the web then groups by state. */
  group?: JobGroup;
  job_id?: string;
  work_id?: string;
  title?: string;
  kind?: string;
  state?: string;
  state_reason?: string | null;
  phase?: string | null;
  progress?: Record<string, unknown>;
  progress_events?: { note?: string; at?: string; timestamp?: string; [key: string]: unknown }[];
  owner_peer_id?: string | null;
  assigned_peer_id?: string | null;
  repowire_session_id?: string | null;
  correlation_id?: string | null;
  circle?: string | null;
  created_by_peer_id?: string | null;
  source_kind?: string | null;
  source_id?: string | null;
  scope?: string | null;
  visibility?: string;
  created_at?: string;
  updated_at?: string;
  deadline_at?: string | null;
  expires_at?: string | null;
  result_summary?: string | null;
  cancel_requested?: boolean;
  cancellation_reason?: string | null;
  request?: Record<string, unknown>;
  execution?: {
    prompt?: { body?: string; source?: string; source_path?: string };
    target?: { path?: string; backend?: string; profile?: string; assigned_peer_id?: string };
    schedule?: { due_at?: string };
    delivery?: { kind?: string; result_surface?: string };
    [key: string]: unknown;
  };
  runner?: Record<string, unknown>;
  due_at?: string | null;
  links?: Record<string, unknown>;
}

export interface RecurringJobStatus {
  /** Absent on a daemon older than the field: the web then groups by state. */
  group?: JobGroup;
  calendar_id: string;
  recurring_id?: string;
  title?: string;
  kind?: string;
  state?: string;
  cron?: string;
  next_due_at?: string;
  owner_peer_id?: string | null;
  assigned_peer_id?: string | null;
  circle?: string | null;
  created_by_peer_id?: string | null;
  source_kind?: string | null;
  source_id?: string | null;
  scope?: string | null;
  visibility?: string;
  request?: Record<string, unknown>;
  execution?: JobStatus["execution"];
  last_occurrence_work_id?: string | null;
  last_materialized_at?: string | null;
  created_at?: string;
  updated_at?: string;
}

export interface JobsResponse {
  work: JobStatus[];
  recurring: RecurringJobStatus[];
}

/** A paged /jobs response. next_cursor is absent from an older daemon's
 * complete list, and null on the last page. */
export interface JobsPage extends JobsResponse {
  next_cursor?: string | null;
}

/** One existing work summary, with the daemon-owned run ordering basis. */
export interface JobRun extends JobStatus {
  scheduled_due_at: string | null;
  timestamp_basis: "scheduled" | "created";
}

export interface JobRunsPage {
  work: JobRun[];
  next_cursor: string | null;
}

export interface DaemonHealth {
  status: string;
  version: string;
  relay_mode?: boolean;
  channel?: {
    status?: string;
    configured?: boolean;
    runtime_available?: boolean;
    last_error?: string | null;
  };
  acp_broker?: {
    status?: string;
    enabled?: boolean;
    sdk_available?: boolean;
    manager_initialized?: boolean;
    configured_peers?: number;
    active_clients?: number;
    in_flight?: number;
    last_error?: string | null;
    permissions?: {
      pending?: number;
      last_error?: string | null;
    };
  };
}

export interface AttachmentRef {
  binding?: import("./lib/boundAttachments").LocalAttachmentBinding;
  id?: string | null;
  path?: string | null;
  filename?: string | null;
  size?: number | null;
  content_type?: string | null;
}

/** Human-readable label: display_name is daemon-assigned and human-friendly. */
/** An agent's handle (its display name): for addresses, outcomes and confirmations. */
export function peerLabel(peer: Peer): string {
  return peer.display_name || peer.name;
}

/** An agent's label as this dashboard reads it: the daemon's, as given. The
 *  daemon labels every machine's agents together (GET /peers?machines=all,
 *  #820), so one on another machine already reads "Bob on desk". */
export function labelOf(peer: Peer): string | undefined {
  return peer.label || undefined;
}

/** The name a person reads for an agent, in lists and titles: its label, else
 *  its display name as given. "@" is for handles only (`@${peerLabel(peer)}`). */
export function peerName(peer: Peer): string {
  return labelOf(peer) ?? peerLabel(peer);
}

/** False only when the runtime said so; undefined (older daemon) means addressable. */
export function peerAddressable(peer: Peer): boolean {
  return peer.addressable !== false;
}

/** Short origin badge for rosters: the runtime nickname for sub-agent threads, else the source. */
export function peerOriginBadge(peer: Peer): string | null {
  if (!peerAddressable(peer)) return `no input${peer.metadata?.agent_nickname ? ` · ${peer.metadata.agent_nickname}` : ""}`;
  if (peer.initiator === "system") return "system";
  if (peer.metadata?.agent_nickname) return peer.metadata.agent_nickname;
  if (peer.source === "codex-app-server") return "app-server";
  return null;
}

/** The registered parent of a sub-agent thread, if it is on the mesh. */
export function peerParent(peer: Peer, peers: Peer[]): Peer | undefined {
  return peer.parent_peer_id ? peers.find((candidate) => candidate.peer_id === peer.parent_peer_id) : undefined;
}

/**
 * Mirrors the daemon's default-view rule (list_peers, `peer list`): a peer
 * someone can send work to. The dashboard shows the full inventory and dims
 * the rest.
 */
export function peerListed(peer: Peer, peers: Peer[]): boolean {
  if (!peerAddressable(peer) || peer.initiator === "system") return false;
  if (peer.parent_runtime_id) {
    const parent = peerParent(peer, peers);
    return Boolean(parent) && parent!.status !== "offline";
  }
  return true;
}

const LIFECYCLE_EVENT_TYPES: ReadonlySet<Event["type"]> = new Set([
  "peer_online",
  "peer_offline",
  "peer_status",
  "peer_contradiction",
  "peer_reaped",
  "peer_updated",
  "peer_renamed",
  "peer_not_addressable",
  "offline_peer_still_has_runtime_evidence",
  "status_change",
]);

/** Registry lifecycle events: they describe one peer rather than a routed message. */
export function isLifecycleEvent(event: Event): boolean {
  return LIFECYCLE_EVENT_TYPES.has(event.type);
}

export interface Event {
  id: string;
  type:
    | "query"
    | "response"
    | "notification"
    | "broadcast"
    | "status_change"
    | "chat_turn"
    | "chat_turn_delta"
    | "runtime_activity"
    | "ask"
    | "ack"
    | "ask_delegated"
    | "peer_online"
    | "peer_offline"
    | "peer_status"
    | "peer_contradiction"
    | "peer_reaped"
    | "peer_updated"
    | "peer_renamed"
    | "peer_not_addressable"
    | "offline_peer_still_has_runtime_evidence"
    | "inbox_item"
    | "inbox_updated"
    | "conversation_item"
    | "activity_item";
  timestamp: string;
  agent_pid?: number;
  from?: string;
  to?: string;
  from_peer_id?: string;
  to_peer_id?: string;
  /** Beside a peer id that names an agent on another machine: that agent, in parts. */
  remote?: RemoteRef;
  from_remote?: RemoteRef;
  to_remote?: RemoteRef;
  text?: string;
  attachments?: AttachmentRef[];
  status?: "pending" | "success" | "error" | "blocked" | Peer["status"];
  delivered?: boolean;
  has_message?: boolean;
  has_attachments?: boolean;
  peer?: string;
  peer_id?: string;
  peer_name?: string;
  display_name?: string;
  backend?: string;
  path?: string;
  reason?: string;
  // peer_contradiction fields
  code?: string;
  detail?: string;
  severity?: string;
  // peer_updated (provenance) fields
  source?: string;
  /** peer_renamed: the address before and after a native session rename. */
  old_name?: string;
  new_name?: string;
  addressable?: boolean;
  addressable_reason?: string;
  // peer_not_addressable (demotion) fields
  asks_closed?: number;
  deliveries_dropped?: number;
  role?: "user" | "assistant";
  new_status?: "online" | "busy" | "offline";
  query_id?: string;
  correlation_id?: string;
  session_id?: string;
  tool_calls?: { name: string; input: string }[];
  // chat_turn_delta fields
  turn_id?: string;
  chunk_index?: number;
  kind?: "text" | "tool_use" | "command";
  /** Optional private-controller activity; decoded by commandActivity before use. */
  version?: number;
  family?: string;
  subject_id?: string;
  runtime_session_id?: string;
  repowire_session_id?: string;
  observation?: unknown;
  state?: unknown;
  authority?: string;
  coverage?: string;
  freshness?: string;
  conflict_phase?: string;
  tool_call?: { name: string; input: string };
  is_final?: boolean;
  // structured question carried on an ask event (mesh questions primitive)
  question?: AskQuestion | null;
  // inbox_item / inbox_updated: the item they announce (never its text)
  item_id?: string;
  // ask_delegated: who asked, why it moved, and how many hops it has taken
  asker?: string;
  note?: string;
  hops?: number;
}

/** A conversation event (#740) announces an item of GET /conversation; the
 * item itself is pulled. It is a signal for views, not a feed entry. */
export function isConversationEvent(event: Event): boolean {
  return event.type === "conversation_item" || event.type === "activity_item";
}

/** An inbox event announces a change; the item itself is read from /inbox. */
export function isInboxEvent(event: Event): boolean {
  return event.type === "inbox_item" || event.type === "inbox_updated";
}

/** An agent on another machine, as home's records say it beside its opaque
 *  remote id (remote, from_remote, to_remote). */
export interface RemoteRef {
  machine: string;
  peer_id: string;
  /** How to send to it (peer_id@machine); a daemon before it says nothing. */
  address?: string;
}

/** One item in the human's inbox (GET /inbox). */
export interface InboxItem {
  id: string;
  direction: "in" | "out";
  kind: "notify" | "ask" | "answer" | "broadcast";
  from: string;
  /** The name a person reads for the sender and the recipient (see Peer.label). */
  from_label?: string;
  to_label?: string;
  from_peer_id?: string;
  /** The sender in parts when it is an agent on another machine. */
  from_remote?: RemoteRef;
  to_remote?: RemoteRef;
  to?: string;
  text: string;
  created_at: string;
  read: boolean;
  replied: boolean;
  /** False once the ask closed or moved elsewhere (answered, timed out, cancelled, reassigned). */
  answerable?: boolean;
  correlation_id?: string;
  read_surface?: string;
  replied_at?: string;
  reply_surface?: string;
  /** What the human answered with: their words, or the chosen option's title. */
  reply_text?: string;
  reply_option_id?: string;
  /**
   * Set when it closed without the human: "withdrawn" (an ask its sender or an
   * operator cancelled) or "resolved" (a notice its sender closed), #732; or,
   * closed by the daemon (resolved_by "daemon"), "expired", "closed" or "lost", #733.
   */
  resolution?: "withdrawn" | "resolved" | "expired" | "closed" | "lost";
  resolved_at?: string;
  /** Who closed it: a peer id, or "operator". */
  resolved_by?: string;
  /** The closer's name, when the daemon sends it ("human" when you closed it). */
  resolved_by_name?: string;
  resolution_reason?: string;
  question?: AskQuestion | null;
  attachments?: AttachmentRef[];
}

/** POST /inbox/{id}/reply body; the dashboard always names itself. */
export type InboxReply = { text: string } | { option_id: string };

export interface AskQuestionOption {
  id: string;
  title: string;
  description?: string | null;
}

export interface AskQuestion {
  kind: "acknowledge" | "choice" | "text";
  prompt?: string | null;
  options?: AskQuestionOption[];
  blocking?: boolean;
  scope?: string | null;
}

/** One of the owner's online machines (rfcs/machines.md, GET /machines). */
export interface Machine {
  id: string;
  kind: string;
  backends: string[];
  /** Flags: spawn, inbox, push, schedules, conversation, remote. Advice only. */
  capabilities: Record<string, boolean>;
  version?: string;
  schema?: number;
  home?: boolean;
  connected_at?: string;
  /** The machine that answered. */
  self?: boolean;
}

export interface MachinesResponse {
  machines: Machine[];
  home_id: string;
  self: string;
  /** Set when the relay is configured but not answering: this machine alone. */
  relay_error?: string;
}
