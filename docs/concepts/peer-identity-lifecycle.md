# Peer identity lifecycle

Peer identity is the daemon contract that lets Repowire route messages without guessing. It is deliberately stronger than a display name: display names are for humans, while `peer_id` is the immutable routing key for a registered peer.

## Identity fields

A live peer has these identity and lifecycle fields:

- `peer_id` — daemon-assigned stable id for routing and ask ownership.
- `display_name` / `name` — human-facing name. It can collide across circles, so it is not globally unique.
- `circle` — routing scope. Ordinary peers message only within their own circle; an explicit foreign circle is accepted only for a role that bypasses circles.
- `backend` — supported agent runtime: `claude-code`, `codex`, `opencode`, or `pi`.
- `path` — working directory used for name allocation, filtering, and operator context. It is not sufficient by itself to prove peer identity.
- `pane_id` / WebSocket binding — local delivery endpoint for hook-based peers.
- `role` — `agent` by default; service, human, and orchestrator roles can bypass normal circle visibility.
- `description` — short task state set by `describe` and shown in peer lists.
- `status`, `turn_state`, and `last_seen` — liveness and per-turn observability.

The in-memory `Peer` is the live routing record. The durable `SessionMapping` preserves fields that should survive daemon restart, including display name, circle, backend, path, role, description, and the last known agent pid when available. Fresh tmux, tmux-window, or spawn placement overrides a stored circle when a runtime moves; the stored circle is the fallback when no current placement exists. A rex-only match from the Codex bridge can replace a stored `default`. The registry checks the circle at registration time so an intervening rename takes precedence. Those mappings live in `~/.repowire/state.db`; legacy `sessions.json` is imported once and then left untouched for downgrade/export compatibility.

## Source-of-truth hierarchy

Peer identity should be resolved from the strongest daemon-owned proof available
and should fail closed when only ambiguous hints remain. The intended authority
order is:

| Level | Signal | Authority | Notes |
| --- | --- | --- | --- |
| 1 | Daemon-minted `peer_id` in the live registry | Authoritative routing identity | Exact key for asks, acks, notifications, and peer lookup. |
| 2 | Daemon-minted runtime identity envelope | Authoritative handoff proof | Birth certificate minted during SessionStart registration so MCP can adopt a peer identity without path search. |
| 3 | Local pane runtime metadata plus process proof | Local adoption proof | Valid only when backend, daemon peer id, and owning agent process match the current MCP process. |
| 4 | Durable `SessionMapping` / session binding records | Compatibility and provenance | Useful for restoring circle, role, description, runtime session pointers, and history relationships; not pane ownership proof. |
| 5 | Durable spawn ownership, or live pane metadata with matching `peer_id` | Destructive-action proof | Authorizes kill/restart of a verified pane. A record that names no peer, and pane metadata, also need the peer's agent process running in the pane; a known agent pid outside the pane vetoes any proof. Pane metadata records the agent's start time with its pid, so a recycled pid does not count; metadata written when the start time could not be read (or before this was recorded) falls back to the pid-only check. Path/cwd alone is not destructive proof. |
| 6 | Display name, path, backend, machine, `last_seen` | Hints and filters only | Never sufficient by themselves to impersonate a peer or choose among ambiguous candidates. |

This hierarchy keeps three concerns separate:

- Routing identity: the daemon `peer_id` names the live peer.
- Runtime/session provenance: runtime session ids and session bindings explain
  where history and control state came from.
- Pane ownership: spawn ownership records or matching pane `peer_id` metadata
  decide whether Repowire may kill or restart a tmux pane.

Project path is deliberately downgraded to metadata. It is useful for display
name allocation, filtering, history discovery, and human context, but path is
not identity proof. A same-path peer may be a second terminal, a sibling runtime,
an inherited environment, or a stale process.

## Registration and reconnect

On registration, the daemon allocates a `peer_id` and builds a display name from the working directory and backend. If another active peer in the same circle already holds the display name, the daemon suffixes the new name. Offline same-name peers may be pruned so a fresh session can reclaim the name cleanly.

**The runtime owns the session name.** When a runtime reports its own session name, that name becomes the display name: normalized to a valid address (`Fix Telegram access` becomes `fix-telegram-access`), suffixed `-2`, `-3` past a live holder in the circle (and always past `dashboard`, `telegram` and `slack`, the addresses agents treat as the human), and applied in place, so `peer_id`, open asks and threads are untouched. The name arrives as `native_name` on registration (`POST /peers` or the WebSocket `connect` frame) and on `POST /session/update` when the runtime renames the session. The daemon records the last name it saw and acts only when it changes, so a runtime may report it every turn. The name as written is what a person reads: it is the peer's `label` ("Fix Telegram access"), unless it is itself an address or another agent on the machine reads the same. Names flow one way: Repowire never writes a name back, and there is no Repowire rename tool; rename the session in the runtime.

| Runtime | Name at registration | Rename arrives via |
| --- | --- | --- |
| Claude Code | `session_title` (`-n`, `/rename`, a hook's `sessionTitle`), else the default name `claude agents --json` shows for the session | `UserPromptSubmit` `session_title`, and the transcript's latest `custom-title` at `Stop` |
| Codex | the thread's `name` | the App Server `thread/name/updated` notification |
| OpenCode | the session `title` | `session.updated` |
| Pi | `getSessionName()` | `session_info_changed` |

A session with no name keeps the derived `{folder}-{backend}` name. Claude Code's AI-generated title (the transcript's `ai-title`) is not a name: the `Stop` hook sends it as `native_title`, which fills the description only while the description is empty. Each rename is journaled as a `peer_renamed` event (`old_name`, `new_name`). State that must outlive a rename addresses peers by `peer_id`: schedules record the `peer_id` each end resolved to when created (existing schedules were resolved once by migration 20), and jobs record their assigned peer by id.

**One live process is one peer.** Several registrants describe the same agent independently and in any order: the `SessionStart` hook, the MCP stdio proxy's lazy registration, and WebSocket reconnects. Before any name or `peer_id` logic runs, a registration carrying an `agent_pid` is matched against the peer already registered for that process on the same machine, backend, and compatible path. If one exists, the registration converges on it: metadata such as the hook session id is merged, the pane is confirmed, and nothing is suffixed or displaced. The live pid is the strongest evidence a registrant carries, so it wins over a stale `peer_id` claim. For process-scoped backends (Claude Code) the pid alone identifies the runtime, which also keeps a session `/clear` on the same peer. One exception: a by-hand `claude --resume` whose MCP proxy registers the process by pid before its `SessionStart` hook, after the original agent exited. The proxy knows no session id, so it mints a placeholder. When `SessionStart` names a session already bound to another peer and the pid holder carries no session at all, the bound peer takes the process back. The placeholder is removed and closed for good (`runtime_placeholder_dissolved`), and the proxy re-resolves to the bound peer on its next call. A holder that already carries a session keeps its process. Session-scoped bridges that host many sessions in one process (OpenCode, Pi, Codex App Server) match only on an exact `runtime_session_id`; a registration from such a bridge that carries no session id (a WebSocket reconnect) skips runtime matching and defers to its claimed `peer_id`, so sibling sessions never bind to each other's identity.

A pane-backed WebSocket connect claims the identity its pane's hook last confirmed. The ws-hook rewrites the pane metadata with the `peer_id` the daemon confirmed on every connect; when that metadata records the connecting agent process (the same pid, and the same start time when one is recorded), its `peer_id` is the claim, whatever the connect frame says, and the claim checks below apply to it as usual. A long-lived ws-hook can outlive several identities of its session; without this, a hook that still claimed the id it was started with came back after a daemon restart through name reclaim, under whichever mapping held the folder name. The ws-hook itself also reconnects with the identity the daemon last confirmed. So does the experimental channel server, which carries no pid, session id or certificate: its reconnect claims the `peer_id` the daemon assigned it, so two channel sessions in one folder keep their own identities whichever reconnects first. A soft `peer_retired` refusal drops that claim and the next connect registers afresh. A final one (an operator close) stops it reconnecting, as it stops a ws-hook, and the session is told through a channel notification that it has left the mesh.

During hook-based `SessionStart`, the agent receives a compact self-identity context block from the daemon's effective peer record. That block includes the display name, peer id, circle, backend, role, project path, and branch when known. It is intentionally based on the daemon's `/peers` view, not only local tmux or spawn-hint guesses, so restored circle and role state are visible to the session.

A reconnect may reclaim an existing `peer_id` only when the claim still describes the same peer identity. Today that check is intentionally narrow and v0.13-compatible:

- backend must match;
- path must match when both the existing peer and the reconnect claim provide one;
- the peer must not be held by a different live process: when both sides carry an `agent_pid` and the holder's is alive, the claim is refused and a `peer_id_claim_rejected` event records both pids; so every registrant for one agent must report the same pid. The ws-hook reports the agent `SessionStart` registered while it lives, never a wrapper that forked it (`op run -- claude`); it watches the pane's first non-shell process, which may be that wrapper, only to notice the exit;
- pane ownership is updated only after that identity check passes.

If the check fails, the stale `peer_id` claim is ignored and the daemon allocates or adopts a different identity. This prevents an old environment variable or stale pane metadata from binding a different session's WebSocket to the wrong peer. Twin sessions that share one claimed id (two sessions resumed in one directory, or registrations from before the tuple-adoption fixes) therefore separate on their next reconnect: the twin gets its own peer, its later reconnects converge on it by pid, and its hook rewrites the pane metadata. Before this check they swapped one peer between their panes on every reconnect.

A registration that names no usable `peer_id` but reports a runtime session id (the hook's `session_id`, a Codex thread id) is next matched against the durable session bindings: the peer that session is bound to, for the same backend and a compatible path, keeps it. This is how a by-hand `claude --resume`, a bridge reconnect, or a registration after a daemon restart lands on the original peer. A soft retirement of that peer is lifted, since the binding certifies the same backend, session, and path a birth certificate does; a hard operator retirement is not. A bound peer whose agent process is still running elsewhere (even while its record is offline) is a fork sharing its parent's session id, so the registrant gets its own peer and a suffixed address instead. For session-scoped backends a binding is used only while it is the peer's newest session; an older binding to a peer that has since run another thread is ignored.

Only then does compatibility reclaim by display name, circle, backend, and compatible path run, first against offline peers and then against durable mappings. It never crosses between two known, different worktrees that happen to share a folder name, circle, and backend. It adopts only a unique candidate: when several identities match, none is adopted, the registrant gets a fresh `peer_id`, and an `identity_reclaim_ambiguous` event lists the candidates. Retired identities are not candidates. For session-scoped backends (Codex, OpenCode, Pi) a candidate known to run a different runtime session is skipped, so a new thread never takes over an offline sibling thread in the same workspace. Claude Code keeps the same-directory takeover: a new session in the folder of a single offline Claude peer takes over that identity. A freshly minted peer never reuses the address of an identity it declined to adopt; it is suffixed instead.

Orchestrator reconnects get one additional bounded repair path because they are long-lived control peers. If an orchestrator hook reconnects without a `peer_id`, the daemon may adopt exactly one offline peer in the same circle with the same canonical display name, backend, role, and project path. That preserves queued deliveries across daemon restarts or WebSocket churn without allowing general path-based identity takeover.

Session-native runtimes such as Codex, OpenCode, and Pi can also recover an exact softly retired identity by presenting an unexpired daemon-minted birth certificate whose backend, runtime session, and project path all validate. This supports native threads that do not have a distinct agent PID; OpenCode and Pi additionally report their live runtime PID on registration and reconnect. Hard operator retirement is never cleared by certificate recovery.

### Registration decision record

Every registration journals one `registration_decision` event, whether it went through or was refused. The record holds what the registrant proposed and proved, and what each rule concluded. An offline reader can replay the identity rules from the journal alone, without the mapping and session-binding tables, which hold only final state. The payload:

- `rules` is the version of the rule set that decided (`peer.RegistrationRules`). `run_id` names the daemon run, so restarts show as a new id. `seq` orders that run's registrations. `observed_at` is the decision time.
- `inputs`: `backend`, `path`, and `path_key`, an opaque hash of the path for analysis that must not carry it. Also `base_name`, the name proposed before any suffix, plus `preferred_display_name`, `circle`, `circle_source`, `role` and `machine`.
- `evidence`: `agent_pid`, `parent_pid`, `runtime_session_id`, `claimed_peer_id`, `runtime_identity_verified` and `pane_id`. Absent evidence is `null`. A claim the daemon did not verify is the claim with `runtime_identity_verified: false`.
- `steps`: one verdict per step and candidate, in order. Each has `step`, `outcome`, `peer_id`, `reason` and the candidate's `retirement` (`none`, `soft` or `hard`) at that moment. An ambiguous tuple also lists its `candidates`.
  - Steps are `a` (retirement guard), `a2` (live runtime pid), `b` (claimed `peer_id`), `b1` (session binding), `b2` (name tuple), `c` (mint) and `pane` (pane-claim gates and the sticky orchestrator).
  - Outcomes are `selected`, `rejected`, `skipped`, `refused`, `ambiguous`, `unretired` and `yielded`.
- `pid_checks` lists every liveness answer the rules consulted.
- `outcome` is `registered`, `reconnect`, `sticky_orchestrator` or `refused`.
  - On success, `selected` gives the `peer_id`, `display_name` and `circle`, and the `step` that chose the id.
  - On refusal, `error` gives the reason, and the event is filed under the claimed id.

The `peer_online` event a registration writes carries the same `run_id` and `decision_seq`. The record never holds birth-certificate nonces, tokens, metadata or message bodies. It goes to the journal only, not to the dashboard's live feed. Like other journal rows, it is kept for `retention.records_days`. The journal is local and keeps the raw `path`; an export for analysis should keep `path_key` and drop `path`.

## Linking an orphan pane (link vs spawn)

When an agent is already running in a local tmux pane but never registered — hooks or MCP did not fire — the daemon cannot see it. `GET /panes/orphans` lists every unregistered local pane (with a display-only backend hint), and `repowire setup link --pane %NN --backend X` adopts one intentionally.

Link is distinct from spawn: **spawn** starts a *new* agent in a working directory; **link** adopts an *existing* running agent the daemon missed. Link is fail-closed against ghosts — it registers the peer and then establishes the inbound ws-hook, and reports success only when a live WebSocket connection is observed. If the transport cannot be established, the registration is rolled back so no transportless peer is left in the roster, and a retry hint is returned. Linking is same-host only (the daemon cannot spawn a hook into a foreign pane). A linked peer has no runtime session id until its hooks report one, so resume stays unavailable until then — the daemon does not fabricate it.

When a new peer claims a pane already held by another peer, the old peer normally loses that pane binding and is marked offline. Pane lookup should then resolve to the current live owner, not a zombie registration. A pane is its tmux server plus its pane id: the same `%N` on two servers is two panes, and the daemon acts destructively only on panes of its own server.

The old peer's ws-hook is retired by handover, not by signal (#1399): the registration (or rehook, or link) issues a one-time hook epoch bound to the new peer and the pane, the new hook presents it on connect, and the daemon then closes the other hooks' sockets on that pane and ignores their offline reports. A hook can therefore never knock out the one that replaced it, and two hooks on one pane cannot take the socket from each other in turn. See [Ghost peers](../troubleshooting/ghost-peers.md).

Displacing a *live* holder is destructive and requires proof, because inheriting `TMUX_PANE` is not proof of pane residency: a headless subprocess agent (for example `codex exec` launched from inside a registered claude-code session) carries the parent's pane in its environment. When the pane's current holder is online/busy, heartbeat-fresh (or transport-connected), and its recorded agent process is still alive, the daemon checks the claimant's process ancestry: the claim is honored only if the claimant's agent is the holder's own process, or its ancestor chain reaches the pane's root pid without passing through the live holder's agent. Otherwise the holder keeps the pane, the claimant registers pane-less (`pane_assigned=false`, same contract as the sticky-orchestrator refusal), and a `pane_claim_rejected` event records the attempt. Stale, offline, or dead-agent holders keep the ordinary takeover behavior — that is the legitimate pane-reuse case after a session exits.

A rejected claimant also never inherits the holder's *identity*: name reclaim, mapping reuse, and cross-circle adoption all skip the live holder's session, so the claimant is minted a distinct (possibly suffixed) peer rather than overwriting the holder's record. One rejection mode is intentionally harder: a SessionStart whose `parent_pid` is the live holder's agent (a direct subprocess) is refused with HTTP 409 instead of a pane-less registration — only hooks send `parent_pid`, and hook versions predating the `pane_assigned` contract treat any 2xx as a confirmed claim and tear down the incumbent's ws-hook. The 409 keeps the rejection side-effect-free for every hook version; the same `pane_claim_rejected` event is emitted with `outcome: registration_rejected`.

Known, accepted limits of the proof: the liveness probe and the displacement decision are not atomic, so a holder that dies in that window briefly keeps the pane until lazy repair reconciles it; `pid_alive` can be fooled by pid reuse; and the ancestry walk is capped at 128 levels. Each failure mode degrades to the prior takeover behavior, never to a stuck registration.

## Restart

`peer restart` keeps identity while replacing the runtime process. The daemon reserves a pane beside the old one, stops the old runtime (SIGTERM to a pid proven to live in the pane), and launches the reconstructed backend command with resume into the reserved pane. The spawn hint carries the old `peer_id` and role, so the new runtime registers as the same peer; an orchestrator role is re-claimed if registration did not restore it. The restart code does not write or delete session bindings; the resumed runtime's registration records its observation as any registration does, and on failure the old binding stays as it was, with the typed failure kept as the peer's last restart result. Open asks are keyed by `peer_id` and a non-terminal offline does not close them, so they survive the restart. A terminal offline posted by the replaced execution (matching both its pane and pid, hook version 2) is ignored, so it cannot retire the reclaimed `peer_id`; this fence lives in memory until the daemon restarts.

## Retirement

Some offlines are *terminal*: the caller knows the agent behind the peer is gone (a `SessionEnd` quit, the ws-hook reporting its agent pid exited, a pane takeover, or three consecutive honest `pane_alive=false` ping verdicts). A terminal offline retires the peer_id: the daemon severs its websocket and rejects any reconnect claiming that id unless the claim carries a *live* `agent_pid`. This is what stops an orphaned ws-hook's reconnect loop from resurrecting a dead peer. A fresh `SessionStart` always carries a live agent pid and therefore reclaims the identity cleanly. Retirement records persist in `~/.repowire/state.db` (pruned after ~72 hours), so a daemon restart cannot hand an orphan hook one free re-registration.

There is one protected case: a fresh live `orchestrator` peer keeps sticky ownership of its tmux pane. A same-backend registrant on that pane reuses the orchestrator identity only when it is not a different live process; a live twin registers pane-less under its own `peer_id`. If a temporary same-pane session starts in a split terminal, the daemon can register that session without assigning the pane (`pane_assigned=false`). The temporary peer can still use outbound MCP/HTTP tools, but it does not get inbound hook transport and must not clear the incumbent orchestrator's pane metadata or WebSocket hook.

Orchestrator role repair follows the same boundary. The CLI-only
`repowire peers claim-role orchestrator` command can repair stale, offline, or
mapping-only holders, but they cannot demote a fresh or transport-connected online/busy orchestrator
holder. To intentionally replace a live orchestrator, stop that holder first so
the daemon no longer treats it as fresh. A claim also updates the role on the
pane ownership records of the claimer and of each demoted holder (binding an
unbound record at the peer's pane when it proves that peer), so a pane that
registers again keeps the role it was last given.

## Daemon restart

The daemon does not scan panes or recreate live peers on startup. It reloads
durable state only: persisted `peer_id` mappings and retirement records younger
than 72 hours. The live registry starts empty, and peers come back by
reconnecting:

- A ws-hook outlives the daemon. It reconnects with backoff and no retry limit,
  claiming its `peer_id`, and the daemon matches that claim against the reloaded
  mapping. The hook stops only when its peer is retired or its agent exits.
- An agent whose ws-hook also died during the restart stays off the mesh. Its
  pane is listed by `GET /panes/orphans`, and an operator adopts it explicitly
  with `repowire setup link`. Path, cwd, and display name are never enough to adopt a
  pane automatically.

The only other one-shot startup pass reconciles in-flight jobs against their
executors. Steady-state repair stays lazy.

MCP lazy registration treats tmux pane lookup as a locator, not as identity proof. A by-pane daemon result is accepted only when local pane runtime metadata proves the same daemon peer id, backend, and owning agent process. If that proof is missing or belongs to another process, MCP registers or resolves its own peer instead of adopting the incumbent. This keeps path and display name as useful context while avoiding path-based identity takeover.

MCP lazy registration checks a daemon-minted birth certificate before the
remaining compatibility fallback. That fallback is path+backend lookup when MCP
starts without pane context, no local metadata is available, and exactly one
online candidate matches. This is a narrow bridge for stripped tmux
environments, not an identity source of truth.

The Codex App Server bridge stores the same certificate by native thread id. On
bridge restart it validates that proof and restores the daemon's canonical peer,
circle, and role before consulting spawn or display-name hints.

## Runtime birth certificates

Hook-based `SessionStart` registration mints a short-lived runtime identity
envelope after daemon registration. The envelope is persisted in SQLite with an
unguessable nonce and written into local hook metadata where the MCP server can
read it.

Current envelope fields:

- `peer_id`
- `display_name`
- `backend`
- `project_path`
- `runtime_session_id` or hook `session_id` when known
- `pane_id` when the runtime is pane-local
- `agent_pid` / process proof when available
- `issued_at` and `expires_at`
- an unguessable nonce
- small metadata such as circle and role

MCP lazy registration validates this envelope through the daemon before
path+backend lookup. Validation rejects expired envelopes, backend mismatches,
pane reuse, process mismatches, and envelope fields that do not match persisted
daemon state. If the daemon restarted and no in-memory peer exists, a valid
certificate can rehydrate the peer from persisted identity evidence. When the
envelope expires, exact same-pane metadata (backend, working directory, and
agent PID) can renew the existing peer id and replace the certificate instead
of splitting one runtime across two peers. Otherwise MCP may register a fresh
peer or fail closed for strict outbound tools; it should not silently adopt
identity from path alone.

A Codex thread that stays connected never re-registers, so the bridge renews
its certificate through `POST /peers/identity/renew` at the thread's first turn
start after half the certificate's lifetime (24 h TTL). The daemon renews only
an exactly matching certificate whose peer is connected on the same runtime
session, so an expired certificate can be exchanged for a fresh one but never
used as proof by itself. The MCP shim does the same at request time when a
thread's cached certificate fails validation; if renewal is refused it reports
the failure to the daemon rather than making the call anonymously.

On the HTTP MCP hop, a caller that presents no proof acts as the anonymous
`mcp-http` identity by design (direct HTTP clients, or a shim whose runtime
has no mesh identity, which then sends no peer claim). A proof that is
presented and fails (unknown, expired, another peer's, or for a peer that is
not registered), or a shim's report that its certificate failed, is never
downgraded to `mcp-http`: `initialize` and
`tools/list` still work, every tool call returns an error naming the reason,
and the daemon journals `mcp_identity_proof_rejected` with the claimed peer,
the reason, and the tool.

Birth certificates do not make the daemon the owner of raw transcript history
and do not authorize destructive pane actions. Runtime session ids remain source
history/provenance. Destructive controls still require spawn ownership or live
pane metadata that names the target `peer_id`.

## Display-name ambiguity

Display names are scoped and human-facing. A name can exist in multiple circles, so routing code must not silently choose among multiple viable matches.

Use `peer_id` when exact routing matters. If you use a display name and more than one live candidate matches without an explicit `circle=`, the daemon returns a conflict instead of guessing. An authorized cross-circle caller can pass `circle="name"` to narrow the lookup; an ordinary peer cannot use that argument to escape its boundary. MCP `peers` and `repowire peers describe` expose both display names and peer ids so operators can disambiguate.

## Descriptions and stale task state

`description` is intentionally lightweight task state. It remains set until the
agent clears or replaces it; relevance is agent-judged rather than time-based.
Session startup teaches this convention, and each Claude prompt or Codex turn
receives model-only context showing the current value and asking for an update
when the task changes.

## `last_seen` and liveness

Stale-eviction evidence is exclusive. An offline peer past the eviction cutoff is spared only when its `agent_pid` is alive **and** no other registered peer holds the same runtime. The runtime is the pid for process-scoped backends and pid plus `runtime_session_id` for session-scoped bridges, so sibling sessions of one host process keep their own evidence. A runtime held by another record belongs to that record, so the offline peer has no evidence of its own and is evicted; when every holder is stale, the most recently seen one is kept and the duplicates evict. The `offline_peer_still_has_runtime_evidence` event marks the transition into the spared state once; it does not repeat on every repair pass. A peer whose pane's tmux server did not answer (a timeout, a busy server, output Repowire cannot read, or another server answering) is left exactly as it is by every repair pass: it is not demoted, reaped or evicted, and no evidence event is written for it, because nothing is known. Only the pane's own recorded server saying the pane is gone, or that no server runs at its socket, counts as gone. A pane on another local tmux server is read on that server, so its peer is still reaped once the pane is gone. A peer that never recorded its server (an older hook) is read on the daemon's own server: when tmux says no server runs, its pane is no evidence, as before; when tmux gave no answer about its server, the peer is left as it is.

`last_seen` is the daemon's most recent activity timestamp for the peer. It is refreshed by registration, reconnect, status updates, description updates, role claims, and MCP `touch` calls. MCP tools touch on entry so outbound tool activity refreshes the liveness clock even if an inbound WebSocket hook dropped, but touch does not change the peer's transport status.

Runtime/session liveness is separate from transport/socket liveness. A hook-based peer may have a live tmux pane and agent process while its background WebSocket sidecar is disconnected; in that state the peer can remain `online` or `busy`, but ask/notify delivery over the WebSocket still fails explicitly because inbound transport is unavailable. Lazy repair only demotes disconnected pane-backed peers when runtime evidence is also missing: the recorded agent PID is not alive and the pane's own tmux server says the pane is gone. A pane tmux did not answer for leaves the peer as it is. A rex block counts only while its program runs (rex keeps a block open after it exits). Fresh HTTP pane pre-registration starts `offline` until a WebSocket connection or status update promotes it.

`last_seen` is observability, not a unique identity selector. Repowire avoids choosing between ambiguous display-name matches based only on recency because that can misroute work.

## Routing observability

Routing events and logs should make misroutes diagnosable without adding ad hoc logs. For asks and notifications, the daemon records human names and resolved ids in events:

- `from` / `to`
- `from_peer_id` / `to_peer_id`
- delivery status where applicable
- ask `correlation_id`

The WebSocket router also logs the intended recipient name, resolved peer id, frame `to_peer`, and delivered pane id for ask/notify sends. Those fields distinguish a caller typo, an ambiguous display-name lookup, a stale registry entry, and a transport binding problem.

## Compatibility boundary

This contract describes current v0.13 behavior. It does not make every route transport-neutral, persist `last_seen` across restart, or replace peers with sessions as the public API. The session-native architecture remains incremental: sessions are becoming the durable unit of work, while peers remain the live runtime executors.

## See also

- [Peers and circles](peers-and-circles.md)
- [Message types](message-types.md)
- [Lazy repair](lazy-repair.md)
- [MCP tools: `peers`](../reference/mcp-tools.md#peers)
- [CLI: `repowire peers describe`](../reference/cli.md#repowire-peers)
