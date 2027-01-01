# HTTP API

The daemon exposes HTTP routes for the dashboard, hooks, CLI helpers, and external integrations. The stable public client surfaces are the CLI and MCP tools; raw HTTP routes may move faster.

An error body is flat: `detail` is the sentence to show a person, and a structured error carries its machine-readable fields beside it, for example `{"detail": "beta holds it now.", "error": "ask_moved", "holder": "beta", "correlation_id": "..."}`. Branch on `error` (or `code`), show `detail`. Daemons before v0.22.2 nested a structured error under `detail` (`{"detail": {"error": ..., "hint": ...}}`); a client that talks to older daemons reads both.

## Primary route groups

- `/health` and status routes for daemon checks.
- `/peers` for peer registration, listing, lookup, and lifecycle operations. Peer records include `label` (the name a person reads, the same on every surface: an orchestrator reads "Orchestrator", anyone else drops its runtime suffix and separators, `repowire-3-claude-code` reads "Repowire 3"; a session with a title of its own reads by that title as written, e.g. "Fix the login flow", while its display name stays the address derived from it (`fix-the-login-flow`); a title that is itself an address, or that would read as a handle, or whose letters and digits alone read as the orchestrator, the human ("Human", "You", the human's own name) or one of its surfaces, is not used; each machine labels its own agents, and a label two of them would share falls back to each one's display name; none for the human or a nameless agent), with the relay on `remote_label` and `remote_name` (the label and the handle as a viewer on another machine reads them: "<Label> on <machine>", or `name@machine` for a label that fell back, and `name@machine`; show them as given), `circle_shared` (whether the circle spans the owner's machines; reserved circles such as `default` and all-digit names are local only), `address` with the relay on (`peer_id@machine`, how any machine's daemon addresses the peer; send to it as given, never build one), optional `model`, the last observed runtime model reported by the backend, and flattened provenance: `source` (`hook`, `codex-app-server`, `unknown`), `initiator` (`user`, `agent`, `system`, or absent), `parent_runtime_id`, `parent_peer_id` (resolved at read time, `null` when the parent is not registered), `ephemeral`, `addressable`, and `addressable_reason`. `GET /peers` is a complete inventory of this machine's peers; `?machines=all` adds each other online machine's `GET /peers` (read through the relay with the same query; the dashboard and the app list agents from it), with `self` naming this machine, every row's `machine` set to the relay's machine id (a row whose `machine` is not `self` is another machine's), and another machine's rows reading as that machine publishes them: `label` is its `remote_label` ("Bob on desk"), `display_name` its `remote_name`, and `address` is `peer_id@machine`; a machine that went offline gives no rows, one online but unreadable is listed in `partial`, and a relay that is not answering gives this machine's rows and `relay_error`. `?source=`, `?addressable=true|false`, and `?listed=true|false` (the routing view's rule: addressable, not `system`, parent live if any) narrow it. `POST /peers` accepts an optional `native_name`, the runtime's own session name, which becomes the display name before the response (see [native session names](../concepts/peer-identity-lifecycle.md#registration-and-reconnect)). `POST /session/update` (`{peer_name | pane_id, status?, turn_state?, model?, metadata?, native_name?, native_title?}`) reports a session's status; `native_name` renames the peer when the runtime's session name changed and the response then carries the resulting `display_name`, and `native_title` fills an empty description. `POST /peers` also accepts an optional `provenance` object as a fresh classification (omitting it preserves what the daemon knows, and only an unknown `source` is inferred from `metadata.transport` / `hook_version`). `POST /peers/{id}/provenance` replaces a live peer's provenance and emits a `peer_updated` event; the codex bridge uses it to demote a thread whose direct input the App Server denied. A peer with `addressable=false` is inbound-only: `POST /ask` and `POST /notify` to it return **409** `{"error"|"reason": "peer_not_addressable", "peer_id", "parent_peer_id" (null when the parent is not registered), "hint"}` before anything is registered or queued, broadcasts skip it, and scheduled asks fail the same way. It can still ack, reply, notify, and broadcast. When a live peer loses addressability the daemon closes its open inbound asks with reason `peer_not_addressable`, drops its queued deliveries, notifies each asker, and records one `peer_not_addressable` event with the counts. Durable replay obeys the same gate: the WebSocket flush-on-connect and `GET /deliveries/pending` check the live verdict, replay nothing to a non-addressable peer, drop whatever is still queued (`dropped_not_addressable` in the drain response), and record the drop, so a row queued before demotion can never land after it. Includes `GET /peers/{id}/doctor` (read-only diagnostic report with contradiction detection) and `POST /peers/{id}/rehook` (non-destructive inbound ws-hook recovery, same-host, dry-run by default). A ping-healthy ws-hook is `already_healthy` unless it runs another build than the daemon: each ws-hook names its binary's build on connect (`hook_build`, absent from hooks older than 0.23.8), and one on another build, or on none, is `stale_binary` (`hook_build`, `daemon_build`); with `apply`, after the same pane proof, the hook is replaced only when its own pane metadata names this peer (`stale_binary_replaced`), so a renderer or protocol change reaches running sessions without a restart (#703). `POST /peers/rehook` (`{apply}`) does that for every connected ws-hook on another build: `{daemon_build, applied, peers: [rehook result + error?]}`, each one proven on its own, so one that cannot be replaced is reported and the rest go on. `POST /peers/{id}/restart` (`{fresh, dry_run, message, wait, circle, from_peer}`; `wait` defaults to true) stops and relaunches the peer with resume and always answers 200 with a typed result (`outcome`, `failed.stage`, `would_run`, ...); only an unknown or ambiguous peer or missing spawn wiring is an HTTP error. `GET /peers/{id}/restart` returns the latest result; `DELETE /peers/{id}/restart` cancels an in-flight one. Every stage is journaled with its `restart_id` (`peer_restart_started`, `peer_restart_launched`, `peer_restart_restarted`, `peer_restart_failed`, `peer_restart_offline_ignored`); commands in results and the journal redact every value except the daemon-supplied resume argument, listed permission words, and model ids from the daemon's spawn config. `POST /peers/{id}/offline` accepts optional `pane_id` and `agent_pid`; a post whose pane and pid both match an execution a restart replaced is ignored (in memory, until the daemon restarts). `GET /peers/{id}` includes a `restart` block (restartability preview and last result).
- On `POST /peers`, a client sending `circle_source: "fallback"` may set `replace_default_circle: true`. The daemon checks the stored circle under the registration lock and adopts the proposed circle only if the stored one is `default` or the peer is new. Omitting the flag preserves any stored circle for a fallback. Older daemons ignore the flag.
- `POST /peers/{id}/offline` accepts an optional body `{reason, source, detail, terminal}` recording the truthful cause in the event log (e.g. `session_end`, `agent_exited`, `pane_takeover`). `terminal: true` retires the peer: its websocket is severed and reconnects claiming that peer_id are rejected (HTTP 409 / ws error `peer_retired`) unless they carry a live `agent_pid`. An operator close (`stop`, `DELETE /peers/{name}`) is final: reconnects get HTTP 409 (`peer_closed` in the detail) or the ws error `peer_retired` with `final: true`, whatever proof they carry. An empty body keeps the legacy plain-offline behavior.
- `POST /peers/identity/validate` checks a runtime birth certificate and rehydrates its peer. A shim calls it on every tool call, so it is not a restart: a busy peer stays busy; `POST /peers/identity/renew` (`{birth_certificate, backend, path}`) exchanges a matching certificate that names a runtime session, expired or not, for a fresh one only while its peer is connected on that same session (409 otherwise). The Codex bridge renews long-lived threads this way.
- `GET /panes/orphans` lists local tmux panes not bound to any registered peer (with a display-only backend hint); `POST /panes/{pane_id}/link` adopts one — registers the peer AND establishes its inbound ws-hook, rolling the registration back if no live transport connects (fail-closed against ghosts). Driven by `repowire setup link`.
- A tmux pane id (`%N`) is unique only within one tmux server, so every route that takes a pane id also takes `tmux_socket`, the socket path of that pane's server (the first field of `$TMUX`): `POST /peers`, the WebSocket `connect` frame, `POST /peers/identity/validate`, `POST /session/update`, the chat posts, `GET /peers/by-pane/{pane_id}?tmux_socket=`, `GET /asks/pending|history?pane_id=&tmux_socket=`, `GET /deliveries/pending?pane_id=&tmux_socket=`, and the tmux lifecycle hooks under `/hooks/lifecycle/` (`pane-died`, `session-renamed`, `window-renamed`). Peers carry the `tmux_socket` they registered with. A hook outside `$TMUX` (one `peers rehook` starts from the daemon) asks tmux which server holds its pane and sends that. A re-registration of the same pane without a socket keeps the one the peer has; a move to another pane takes the update's. Socket paths are compared after resolving symlinks (on macOS `/tmp` is `/private/tmp`). A peer whose socket is known matches only a pane in its own server. When the peer or the request has no socket (a client that does not send one), the pane id alone decides, as before; the daemon logs that once per peer. The daemon learns its own server's socket by asking tmux once and keeps the answer; while no server answers, it asks again at most every 5 seconds, so a server started later is seen within that. A `pane-died` from another server than the daemon's own leaves the daemon's spawn ownership and pane state alone. Destructive pane routes (kill, restart) act only on a pane of the daemon's own server: a peer recorded on another server is refused `foreign_tmux_server`, and a pane-backed peer recorded with no server `rehook_first` (`POST /peers/{id}/rehook` with `apply` records it). A pane tmux did not answer for conclusively is refused retryably: `POST /kill-peer` answers 503 `tmux_unavailable` with `retry_after_seconds` and keeps the peer, and `DELETE /peers/{name}` closes the peer without touching any pane. `POST /peers` from a pane on a known other server is refused `foreign_tmux_server`, with a detail that says to run the agent in the daemon's tmux server; a WebSocket `connect` from one gets the final error `foreign_tmux_server`, on which hooks and plugins stop. Until #1400 such a peer cannot register pane-backed.
- Hook handover (#1399): `POST /peers` returns `hook_epoch` when it assigns the peer a pane, and rehook and `POST /panes/{pane_id}/link` issue one for the hook they start. The `connect` frame carries `hook_epoch` (a string, `""` before the client has one; a client that omits the key is never issued one); the connect presenting the pending epoch for its peer and pane (server and pane id) becomes the peer's hook, the daemon closes other hooks' sockets on that pane, and the `connected` frame returns the epoch the client holds from then on. While a peer has a current epoch, a connect presenting another one is refused with the final error `unproven_takeover`. The current epoch lapses only on evidence that its hook is gone: the peer's agent pid died, or, with no agent pid known, its pane no longer exists; every epoch lapses when the peer is retired or removed. A peer merely offline, or a dropped socket, keeps its hold, so its own hook gets the socket back. `POST /peers/{id}/offline` accepts `hook_epoch`; a post carrying an epoch other than the current one is ignored (event `peer_offline_ignored`, `why: not_the_current_hook`). A pending epoch unclaimed for over 30 s is `handover_pending_since` on the peer record.
- Runtime session on connect (#1550): a pane-backed `connect` frame may carry `runtime_session`, the session its agent's `SessionStart` registered (the ws-hook sends it while the pane's metadata is its agent's). It is judged like `POST /peers` metadata `hook_session_id`: a rex record from an earlier rex server instance moves to the live one only for the registration naming the session the record holds, from the agent inside the block. A connect without it leaves such a record waiting.
- `POST /send` (`{from_peer, to, message, cc?, in_reply_to?, expect_reply?, question?, attachments?, circle?, timeout_seconds?}`; `to` is a name, a list, `"*"` or `"circle:<name>"`) returns `{thread_id?, recipients: [{to, message_id?, delivery_id?, inbox_item?, state?, error?}], broadcast?}`. `POST /reply` (`{from_peer, message_id, message?, option_id?, attachments?, withdraw?}`) returns `{outcome: "answered"|"replied"|"sent"|"added"|"withdrawn"|"resolved", thread_id?, sent?}`; from the **sender** of `message_id` it adds a follow-up on the thread (`added`), or with `withdraw: true` withdraws what it sent (#1036, as the sender's `POST /ack` below). `POST /forward` (`{from_peer, message_id, to, note?, circle?}`) returns `{outcome: "delegated"|"sent", thread_id?, delegated?, sent?}`. `POST /wait` (`{from_peer, id, timeout_seconds?}`) returns `/asks/{cid}/wait`'s snapshot, or the fan-out result for a fan-out's parent id; plain mail has no thread, so waiting on it is 422. These are the [mail verbs](mcp-tools.md#mail); the routes below stay one release as their aliases, with their old meaning. `GET /messages` takes `from` (a name, a peer id, or `human`) to keep one sender's messages.
- `/ask`, `/ack`, `/decline`, and `/asks/pending` for ask lifecycle. `GET /asks/history?pane_id=|peer_id=&since=RFC3339` lists the closed ask threads a peer took part in (as asker or recipient) after `since`, read from the durable trace ledger rather than the in-memory tracker, plus the peer's `repowire_session_id`. Backs the git-trailer hook and `repowire advanced why`. `POST /decline` closes an unhandled ask with `close_reason="declined"` and returns the reason to its asker. An ask from the human (any surface name for the human, such as `dashboard` or `telegram`, and a schedule the human set) to an agent with no live connection waits for it; an agent's ask to an unreachable agent still fails. The human's sends on `POST /conversation` and replies on an inbox item are mail, not asks, and wait for an offline agent as a notify does. `GET /asks/pending` (the Stop hook's reminder) lists, inbound, what a peer is reminded of: its structured questions. The human's messages and plain asks are mail, delivered into the session once: live, or, for a busy peer, from the durable queue when its turn ends (drained by its Stop hook, or replayed over its connection when a `status` frame or `POST /session/update` reports it idle). Inbound rows carry `message_id`, the id the reply hint names. Outbound, it lists every open ask the peer sent. A peer's health (`pending_inbound_count`, the stale-ask contradiction) counts the same inbound set. An ask to a busy hook session that cannot be queued fails with 503. An agent that acks, with a message, an ask of the human's that became mail at upgrade still reaches the human on its thread; a bare ack is a no-op. `/ask` returns `deferred: true` whenever an ask was not delivered yet and waits, for a busy target's next turn or an offline agent's reconnect.
- `POST /ack` from the **sender** rather than the holder closes what it sent (#732): its own open ask's `correlation_id` (cancelled on the asker's authority; `message` is the reason). An ask held on another machine, sent there or delegated there, is withdrawn there first; see [asks held on another machine](#asks-held-on-another-machine) or its own notice to the human by `delivery_id` or inbox item id (resolved). The reply is `{ok, closed: "withdrawn"|"resolved"}`. Acking someone else's notice is a 403; a notice already answered or closed is a 409. The human's item then carries `resolution`, `resolved_at`, `resolved_by` and `resolution_reason`, reads `read: true` (`read_surface: sender`, or `daemon` for the daemon's own closes, #733: `resolution` `expired`, `closed` or `lost` with `resolved_by: daemon`) and `answerable: false`, and `inbox_updated` names the `resolution`; each inbox surface that rendered it gets an `inbox_resolved` frame with its own message refs.
- `POST /asks/{correlation_id}/delegate` (`{to_peer, note, from_peer, circle}`) hands an open ask to another peer, keeping its correlation id and asker. A `from_peer` that resolves to a registered peer must be the current recipient (403 `not_the_recipient`). `to_peer` may be `name@machine`: the holder's daemon carries the ask there as an ordinary cross-machine ask sent as the holder, under that machine's circle rules (`transport: remote`, and a `warning` when delivery is uncertain). The ask keeps its correlation id and asker, and closes only when answered there; a refusal there leaves it with the holder ("still yours"). Only a text ask crosses (422 for attachments or a question). Refusals: unknown target 404, the asker or current recipient 422, a circle or addressability rejection 403/409, an ask held on another machine 409 `held_elsewhere`, a live job's dispatch ask 409 `job_ask`, a closed ask 410, 8 hops 422. A delivery that fails (503) returns the ask to the delegator. The response is `{correlation_id, delegated_to, transport, message_id, delegations: [{from, to, note, at}]}`; `/asks/pending` and `/asks/{cid}/wait` include the same `delegations`. After delegation, `/ack`, `/decline`, and `/answer` from a former recipient return 409 `ask_delegated`, and two racing replies on one ask deliver once (the other gets 409 or 410).
- `POST /asks/{correlation_id}/wait` blocks (bounded, ~50s per call) until the ask is answered or acked, returning a resolution snapshot `{status, reply, outcome, close_reason, ...}` or `{status: "pending"}` on timeout with nothing recorded. A pending answer may carry `undelivered` (`expired`, `lost` or `dropped`, the last for a full queue or a holder that cannot take input) and a `message`: the holder's queued copy never reached it, a wait the warning arrives during returns early, and every pending answer shows it while it holds; the ask stays open and only its timeout or a reply closes it (#1470). An ask to another machine, or one delegated there, carries the warning the same way: the target's `/remote/asks/{id}` read receipt carries the state in `undelivered`. A warning clears once a reminder reaches the holder, live or from the queue when the holder takes it later. `timeout_seconds: 0` only looks: an open ask answers `pending` at once, and an ask to another machine is read there once (bounded) first, so the look shows that machine's reply or warning. While a wait is in progress the ask is in pull reply delivery, so a reply is returned to the waiter instead of injected at the asker. When the last wait ends with the ask still open, the ask returns to the delivery it was opened with, and a later reply is pushed to the asker like any message (#719). Backs the MCP `wait` tool (and the legacy `wait_on_ack`).
- `/answer` records a typed answer to a structured question (an optional `surface`, such as `dashboard` or `ios`, is recorded as the human's reply surface; a denial reads `Denied` in the human's thread); `POST /questions/ask-blocking` registers a blocking structured question (tool permission) and holds the connection open until it is answered or the daemon's wait cap elapses, then returns the typed answer (fail-closed: unanswered, any question returns `outcome: "timed_out"`, never `denied`, and a tool-permission caller refuses anything but `allow`). A tool-permission question whose `metadata` names `session_id` and `tool_name` may offer `allow_session`: the human's `allow_session` answer returns `option_id: "allow"` with `grant: "session"` and leaves a grant, after which the same agent's question for that tool in that session returns at once the same way, without asking (see [tool approval](../concepts/message-types.md#pretooluse-tool-approval-claude-code)). An `allow_session` from a named non-human answerer allows once. `GET /peers/{id}/approval-grants` lists `{grants: [{id, peer_id, session_id, tool, granted_at, granted_via}]}`; `DELETE /peers/{id}/approval-grants/{grant_id}` revokes one (404 when unknown). Used by blocking transports such as the Claude Code `PreToolUse` approval hook and the OpenCode plugin, which withdraws a question answered at its own prompt with `/answer` and `outcome: "cancelled"`.
- `/query` is a legacy blocking compatibility route. It opens a structured text ask through the ask lifecycle, waits for the recipient's answer/ack, and returns the old `{text, error, status}` response shape for existing clients.
- `/inbox` routes read and answer the [human inbox](#human-inbox).
- `/traces/{trace_id}` returns the recorded delivery stages for an ask (`correlation_id`) or notify (`delivery_id`) from the local delivery trace ledger.
- `/messages` reads agent peers' messages by id: `GET /messages?peer=P` lists P's messages newest first (`?unread=1`, `?limit=N`; previews, no bodies; with P's `delivery` mode). With `limit` or `cursor` it is a page with `next_cursor`, as described in [Pages](#pages), `GET /messages/{id}` returns one with its body and leaves it unread, and `POST /messages/{id}/read` returns it and marks it read. Either read takes `?peer=P` to answer only when P is the recipient. `POST /peers/{id}/message-delivery` (`{"mode": "push" | "pull"}`) sets a peer's delivery mode. `POST /notify`, `POST /ask`, and `POST /asks/{cid}/delegate` responses carry the recipient's `message_id`, and so do the `notify`/`ask` WebSocket frames and `GET /deliveries/pending` rows; an ask row that is a structured question carries `question: true`. The Stop drain and the WebSocket replay (on connect, and before a status report that ends the turn) take the same per-peer lock, so a row reaches the peer once. The human's messages are `/inbox` instead.
- `GET /wire/threads` lists ask and notify threads, newest activity first, as `{threads, cursor}`. Filters: `circle`, `peer`, `kind`, `state`, `stuck_only=true`, `since` (`90m`, `24h`, `7d`), `limit` (default 50, at most 100), `cursor`. `GET /wire/threads/{thread_id}` returns one thread with its `stages`. A thread carries `protected` and `protected_by` (why), and `provenance`: each party as the stage that named it recorded it (`peer_id`, `display_name`, `circle`, `role`, `private`, `unknown`), oldest first. A party with `known: false` is gone from the daemon; its `display_name` is the last one its thread recorded, historical and not an address, since another peer may hold that name now. Both are metadata only (no message text) and sit behind the daemon token like `/traces` (so a local request passes when the token is not required); a bad `cursor` or `since` is 422. See [`advanced wire`](cli.md#advanced-wire).
- `POST /wire/threads/{thread_id}/reassign` (`{to, reason}`), `/nudge` (`{note?}`) and `/cancel` (`{reason}`) are the operator's actions on an open ask (`rfcs/wire-actions.md`). They require the daemon token as `Authorization: Bearer`, with no other way in: no tokenless pass and no local-dashboard pass, and a daemon without a token answers 403. A reassign moves the ask to another peer (never back to a former holder), drops the old holder's queued copies, and tells the old holder and the asker. A cancel closes it, delivers the reason to the asker as the ask's outcome, and tells the holder. Reassign and cancel pull back an ask held on another machine first ([below](#asks-held-on-another-machine)); a nudge can't reach one (409 `held_elsewhere`). A nudge reminds the holder, at most once per 10 minutes per ask (429 otherwise). The reason or note is at most 200 characters. Each returns `{correlation_id, action, holder, notified, dropped_queued}`. Orchestrators take the same actions over MCP (`reassign`, `nudge`, `cancel_ask`), bound by the protected-thread and circle rules; the operator is not.
- `POST /peers/{name}/wire-visibility` (`{mode: "visible" | "private"}`) sets a peer's wire visibility (see [`advanced wire`](cli.md#advanced-wire)). Operator only, with the same token rule as the actions; a peer sets its own over MCP.
- `/ws` for live delivery.
- `/schedules` for one-shot and recurring scheduled messages. `POST /schedules` resolves `to_peer` as a send would: **404** for a peer this daemon has never known (one known only by its durable record, offline, is accepted), **403** across a circle boundary, **409** for an ambiguous name or a target that takes no input. A scheduled send that fails when it fires is reported to its sender as a notify from `repowire:scheduler` and journaled as `schedule_failed`.
- `/jobs` / work routes for durable tracked work.
- `/spawn` creates peers in `daemon.container`, or in the request's `container` (`tmux` or `rex`, for that spawn only; 422 `invalid_container` for another value, `container_unsupported` for a backend the daemon runs itself, `container_mismatch` when, under the window boundary, the `source_pane` or the window circle is in the other container, `circle_unsupported` when tmux would have to create a session for the circle and cannot name it so, as with `client.work`; left out, the container the circle's live agents on this host all run in; when they run in both or there are none, rex when `source_pane` is a rex block held by a live registered peer, which is `from_peer` (a peer id) when given, and that rex reads live; else `daemon.container`. Rex is not inferred for a backend that cannot run there, nor for a backend fork) (an optional `message` is held, for up to 30 minutes, and delivered as a notify from `from_peer` when the spawned runtime connects on its pane, with a notice to `from_peer` after 90 seconds; an App Server Codex spawn waits until an earlier one into the same path has registered or its pane is gone, up to 25 seconds, then answers 409 `codex_spawn_pending` with the pending pane; the message is the worker's brief, so its `from_peer` must be an existing peer (delivered from its peer_id), or a reserved name: `human`, `dashboard`, `telegram`, `slack`, `system`, `mcp-http` or `repowire-cli`; left out, it is `mcp-http`. Any other name is refused with 422 `unknown_sender` (or `ambiguous_sender`, when several peers share it) before a pane is launched; `seed_state` in the response reports `awaiting_registration` or `undeliverable`, and `queued` for an agy peer, whose opening message waits in its inbox; `session_id`, for the antigravity backend only, adopts an existing agy conversation instead of starting one: see [Adopt a conversation](../use/features/connect-agy.md#adopt-a-conversation) for its 404 `session_not_found`, 409 `session_owned` or `session_circle_mismatch`, 422 `session_cwd_mismatch` and `session_id_unsupported` refusals); `DELETE /peers/{name}` and kill of an agy peer answer 409 `busy` while it is starting or restarting; `GET /spawn/config` reports whether spawning is enabled, configured commands/profiles, allowed paths, the active `circle_boundary` (`session` or `window`), `session_adoption`, the backends whose spawn takes `session_id` (absent from a daemon that predates adoption), `container` (the default, `daemon.container`) and `containers` (those a spawn may name; both absent from a daemon that predates the choice), and `default_circle`, the circle a spawn sheet should prefill (the live orchestrator's circle on this machine, else the circle most live agents share, else empty). In window mode the CLI supplies its current pane internally so the daemon can split the peer into that window. `POST /peers/{id}/fork-backend` non-destructively starts an agent-role sibling on another configured backend in the source peer's project and circle. The source stays live and its backend-native conversation history is not copied.
- `/attachments` for upload and download.
- `/dashboard` for the static dashboard bundle.


## Machines

A machine is where agents run: a daemon on the relay, described in a registry ([rfcs/machines.md](https://github.com/prassanna-ravishankar/repowire/blob/main/rfcs/machines.md)).

| Route | Purpose |
| --- | --- |
| `PUT /machines/home` | `{id}` moves the home machine on purpose, through the relay; 503 when the relay is off (this machine is then home). |
| `GET /machines` | The owner's online machines: `{machines: [...], home_id, home_seen_at, self}`; `home_seen_at` (RFC 3339) is when the relay last saw home connect or leave; surfaces show it while home is offline. Each row has `id` (the `@machine` part of an address), `kind`, `backends` (what it can spawn), `capabilities` (an object of flags such as `spawn`, `inbox`, `push`, `schedules`, `conversation`, `remote`), `version`, `schema`, `home`, `connected_at`, and `self` on this machine's row. With the relay off this machine is alone and home; with the relay configured but not answering it is alone, `home_id` is empty, and `relay_error` says why. |

Across machines, the owner's human is one person with one inbox, on the home machine. `POST /conversation` with `to: name@machine` sends to an agent on another machine, whatever its circle. It is mail, as a send here is (#798): the agent hears it from `@human`, holds no ask, and its reply comes back to the human's conversation under the send. Its attachments cross as an agent's do ([across machines](../use/features/attachments.md#across-machines)): uploaded to the agent's machine first, all or nothing, so a file that does not arrive, or a machine without `remote_attachments`, refuses the send whole and nothing is recorded. The send's read receipt crosses back (#1137): a note pushed into the agent's context comes back read on the `/remote/notify` receipt (`read: true`), and one the agent reads later is reported by the machine it went to as `POST /remote/settled` `{id, close_reason: "read"}`, best effort; home accepts it only from that machine. An agent on a machine that is not home that asks or notifies `human` reaches the home machine's inbox (Needs you), and the human's reply there reaches the agent. With the relay off, or before the relay has said which machine is home, `human` is this machine's inbox as before; while home is offline such an ask or note fails at once with 503 `{error: "home_offline", home_id, home_seen_at}` and the same sentence the relay uses, with what became of the message: "Home machine X is offline (last seen T). Your message was not sent; send it again when home is back."

Home names an agent on another machine `remote:<machine>:<peer_id>` in its records. Wherever such an id appears, the same object also carries it in its parts, so clients never parse the id: `remote: {machine, peer_id, address}` (`address` is `peer_id@machine`, what to send to) beside `peer` or `peer_id` (on `GET /conversation` and its items, `open_asks`, the `from` and `to` parties, `GET /conversations` rows, and events), and `from_remote` / `to_remote` beside `from_peer_id` / `to_peer_id` (inbox items and events). They are absent for local peers.

Forward to an agent on another machine (`to: name@machine` or `peer_id@machine`) sends the item on, quoted, as the human's cross-machine send (`forwarded: "sent"`). Every `to` (a send, a forward, a reply with `in_reply_to`, `POST /ask`, `POST /notify`, delegate and reassign) takes an `address` as given, including this machine's own (`peer_id@<this machine>` names a peer here), and a reply to an agent on another machine by its address answers the ask it replies to, as a local reply does. A miss names the machine: `Unknown peer: X on M`, the local `Unknown peer: X` with the machine added. An ask from an agent on another machine that is held here (by the human or an agent) is delegated to an agent here like a local one (`forwarded: "delegated"`, or `outcome: delegated` from `POST /forward`): it keeps its correlation id, and whoever answers it, the answer settles back to the asker on its machine. An open text ask is delegated to an agent on another machine the same way (#812): it keeps its correlation id, the answer reaches its asker here, and while it is held there nothing here closes, withdraws, delegates or reassigns it: 409 `{error: "held_elsewhere", machine, holder}` with "Ask X is held on machine M (@h); it closes when answered there." (pulling one back is #1145). A held ask with attachments or a question forwarded to another machine sends a quoted copy instead; it stays the human's (`kept_ask`), and surfaces say "Copy sent to @x; still yours to answer". A send to an agent that is offline on another (online) machine behaves as one to an offline agent here: the human's waits for it, an agent's notify is queued (`delivery_state: queued`), and an agent's ask fails with 503 and the same detail. In `GET /conversations`, a remote agent's row shows `display_name` as `name@machine`, never its `remote:` id; with no name recorded, `display_name` (and an item's `peer_name`) is empty, and surfaces say "an agent on `<remote.machine>`" (the Telegram and Slack bridges too). The same holds for a local agent no longer registered: never its `peer_id`, and surfaces say "an agent".

The relay serves the same registry to an owner's surfaces:

| Relay route | Purpose |
| --- | --- |
| `GET /api/v1/machines` | `{machines: [...], home_id, home_seen_at}`, the rows above (without `self`). `GET /api/v1/daemons` keeps its old shape for one release. |
| `PUT /api/v1/machines/home` | `{id}` makes an online machine with an inbox the home machine; 404 `machine_offline`, 409 when it has no inbox. |

A request through the relay goes to the machine its `X-Repowire-Machine` header names, or its `machine` query parameter (for `EventSource`, which cannot send headers; the header wins, and the relay removes the parameter). An offline machine answers 404 `{error: "machine_offline"}`. A daemon reached directly (not through the relay) refuses a request whose header or parameter names another machine with 421 `{error: "machine_mismatch", self}`, and never acts on it. A request that names none goes to the home machine; while home is offline it answers 503 `{error: "home_offline", home_id, machines}` and never goes to another machine. The home machine is the first machine with an inbox to connect, and stays home through restarts and reconnects. It follows its own install when the host is renamed, and never moves to another machine by itself: while it is offline, requests that name no machine get 503 `home_offline` (with `home_seen_at`), and the human moves it on purpose with `repowire machines home MACHINE_ID` (the daemon's `PUT /machines/home`, which forwards to the relay's `PUT /api/v1/machines/home`). Share links go to the machine that made them. A daemon connects with its install id; a second install with a connected machine's id is refused with 409 `machine_id_taken` (rename the host). So is another install with home's id while home is offline: that 409 also carries `home_id`, and its `detail` names the fix. A daemon that names itself in `PUT /machines/home` sends its install with the request, and the relay then keeps home on that id under the new install (a reinstalled machine taking its home back). The install is not a credential: the relay key is the boundary, as for any move of home, and the install only keeps two machines with one name apart.

## Relay key

`repowire advanced relay rotate-key` replaces a machine's relay key (see [Relay key rotation](../troubleshooting/relay-keys.md)).

| Route | Purpose |
| --- | --- |
| `POST /relay/reload-key` | The daemon reads `relay.api_key` from `config.yaml` again and, when it changed, uses it for the shares proxy and reconnects the relay with it, without a restart: `{changed}`. The key is never in the request or the response. 409 when the relay is not enabled on this daemon or the key is empty. |

| Relay route | Purpose |
| --- | --- |
| `POST /api/v1/keys/rotate` | Authenticated with the key to rotate, in `Authorization: Bearer` or `X-API-Key` (never the dashboard cookie). Body `{keep_shares?, overlap_seconds?, revoke_devices?}`. Paired devices keep working unless `revoke_devices`; the response lists those that still do in `devices`, and counts the revoked in `devices_revoked`. A device key gets 403. Mints a successor under the same tenant, so namespaces, homes and push bindings stay; the old key keeps working for `overlap_seconds` (1 to 86400; 24 hours when absent, for clients from before the field; 400 otherwise, with nothing rotated), and the relay closes its daemon connections and event streams (close code 4001) when it ends. Unless `keep_shares`, the tenant's share links and OAuth grants are revoked once the new key is stored; a refused rotation leaves them as they were. Answers `{api_key, previous_expires_at, shares_revoked, grants_revoked}`, the only time the new key is sent; when revoking fails after the rotation, `revoke_error` says so beside the key (rotate the new key to revoke them). 401 for a key that expired or was revoked, 409 for a key already rotated (rotate its successor), 429 over the new-key limit, 503 on a relay without a state file or when storage fails (nothing rotated). |
| `POST /api/v1/keys/revoke-previous` | Authenticated with a successor: revokes now every key of its tenant still in its overlap, and closes what uses them (never a paired device's key, which has no overlap). `{revoked}`. `rotate-key` calls it after saving the new key, and `rotate-key --end-overlap` calls it on its own. 409 for a key that was itself rotated. |
| `POST /api/v1/pair` | Pairing a device (#1143), with the owner's key in a header (a device key gets 403). Issues a one-time code, `{pair_id, code, state: "open", expires_at}`: 10 symbols of Crockford base32 shown as `XXXXX-XXXXX`. It is the tenant's only live code: an unfinished earlier pairing is cancelled. A pairing ends 5 minutes after its code was issued, whatever it reached. 503 on a relay without a state file. |
| `POST /api/v1/pair/claim` | No key. `{code, device_name}` → `{state: "claimed", claim_secret, expires_at}`. The code is case-, dash- and space-insensitive, and reads O as 0 and I or L as 1. It is single use: a used, cancelled, expired or unknown code is 404 alike. A claim grants nothing until the owner approves it. Limited to 10 per client (then one every 6 s; 429). |
| `GET /api/v1/pair/{pair_id}` | Owner's key. The pairing: `{pair_id, state, expires_at, device_name?, claim_ip?, same_network?, key_id?}`, where `same_network` says whether the claim came from the public IPv4 address (or IPv6 /64) the owner opened the pairing from. The device name is the claimer's to choose, so judge a claim by where it came from; state is `open`, `claimed`, `approved`, `collected`, `denied`, `cancelled` or `expired`. With `?state=S&wait=N` it answers once the state is not `S`, or after `N` seconds (at most 60). Another tenant's pairing is 404. |
| `POST /api/v1/pair/{pair_id}/approve` | Owner's key. `{approve}` answers a claimed pairing: `approved` or `denied`. 409 for one not claimed yet, or when the owner has 20 live devices; 410 for one that ended. |
| `POST /api/v1/pair/collect` | No key. `{claim_secret, wait?}`: `{state: "claimed", expires_at}` while waiting (with `wait`, up to 60 s, it answers on the owner's decision), then once `{state: "collected", api_key, key_id}`, a key minted for the device under the owner's tenant; only its hash is kept. Afterwards, and for a denied, cancelled or expired pairing, 410 `{state}`. |
| `GET /api/v1/devices` | Owner's key. The live paired devices: `{devices: [{key_id, label, created_at, connected}]}`, where `connected` is whether the device has a stream open now. |
| `DELETE /api/v1/devices/{key_id}` | The owner's key, or the device's own (signing out; another device's is 403). Revokes the device key at once: it gets 401 everywhere, its streams are closed, and the APNs tokens it verified are unbound. `{revoked, push_tokens_dropped}`; 404 for no such live device. |

## Jobs Execution Policy

`POST /jobs` accepts `process_scope` and `continuity` for path/backend durable
jobs. Unassigned path/backend jobs default to `process_scope=per_fire`, so each
run uses a daemon-spawned or backend-resumed executor process that is released
after terminal completion. Reused persistent executors and explicitly assigned
peers are not killed by per-fire cleanup. One-shot jobs default to
`continuity=fresh`; recurring jobs default to `continuity=resume`, so the next
fire resumes backend-native runtime context when a runtime session id is
available. Use `continuity=fresh` to avoid backend resume.

## Jobs State Semantics

Fire completion is structural: dispatch asks come from the built-in `@jobs`
service peer, a fire whose prompt waits in a busy executor's queue or an ACP
agent's inbox is `deferred` (not `delivered`), the daemon arms the fire when
the executor's prompt turn is observed (`running` / phase `turn_started`), and
the executor's next assistant
turn completes it with the final message as `result_summary`. Executor death
(terminal peer offline or daemon-restart reconcile) fails in-flight fires with
`executor_died`. Only the runner's `dispatching` phase is lease-bounded —
`delivered` fires are never reaped by a wall clock. Every state transition
emits a `job_state_changed` event, and terminal states best-effort notify the
owner (owner → creator → circle orchestrator). `PATCH /jobs/{id}` remains
available for progress enrichment and the explicit hold-open escape hatch.

## Jobs List Views

`GET /jobs` returns the full durable-work list by default. Dashboard-style clients that only need row data can use:

```http
GET /jobs?view=summary
```

The summary view keeps the same `{ "work": [...], "recurring": [...] }` envelope and preserves ids, state, timestamps, ownership/routing fields, result summaries, and trimmed execution target/delivery metadata. It omits heavier detail fields such as full requests, provenance, runner state, prompt bodies, and progress history. Fetch `GET /jobs/{id}/status` for the selected job or recurring `cal-*` template when full detail is needed.

### Pages

The list is complete unless the request asks for a page. A request with `limit` or `cursor` gets one page, newest first by `updated_at` (ties broken by id), and a `next_cursor`:

```http
GET /jobs?view=summary&limit=100
GET /jobs?view=summary&limit=100&group=attention
GET /jobs?view=summary&limit=100&cursor=<next_cursor>
```

- `limit`: 1 to 500, clamped; a value that is not a number means 100. With only `cursor`, the page holds 100.
- `cursor`: the `next_cursor` of the previous page; opaque. A malformed one is a 400.
- `next_cursor`: on every paged response, `null` on the last page. A daemon that does not page ignores `limit` and returns the complete list without this key, so clients check for the key, not its value.
- `group` (paged requests only, not together with `state`) selects a list view. The dashboard tabs use these groups:

| `group` | Work states | Recurring entries |
|---|---|---|
| `all` (default) | all | all |
| `attention` | `failed`, `unavailable` updated in the last 7 days | none |
| `active` | not terminal | not `cancelled` |
| `recurring` | none | all |
| `closed` | `completed`, `cancelled`, `expired`, and `failed`, `unavailable` older than 7 days | `cancelled` |

- Attention means "needs you now": failed or unavailable work moves to `closed` a week after its last update. Nothing is deleted.
- Every row, in any list and either view, carries `group` (`active`, `attention` or `closed`), the view the group queries put it in. A client that groups a page itself (the default `all` view) reads it rather than the state. Recurring entries come in `recurring`, with `group` `active`, or `closed` once cancelled.
- An unpaged list (no `limit` or `cursor`) larger than 8 MiB is refused with **413** `{"error": "list_too_large", "detail": "...", "size", "limit"}`; ask for a page or `view=summary`.
- `state` on a paged request filters as it does on the complete list.
- `recurring` entries are not paged. They come only on a page without `cursor`.
- A page is a live view: a job updated while a client pages moves to the top and shows up on the next refresh.

`GET /inbox` and `GET /messages` page the same way: `limit` (default 50), `cursor` and `next_cursor`, newest first by `(created_at, id)`. Without `limit` or `cursor` they return the newest 50 as before, with no `next_cursor`.

The design is in `rfcs/bounded-lists.md`.

## Recurring job run history

```http
GET /jobs/{calendar_id}/runs?limit=12&cursor=<next_cursor>
```

A read-only page of recorded occurrences for one existing recurring template.
The daemon selects only `source_kind = "calendar"` and `source_id = calendar_id`;
matching titles do not relate jobs. The response reuses the existing job summary:

```json
{
  "work": [
    {
      "job_id": "work-example",
      "work_id": "work-example",
      "state": "completed",
      "scheduled_due_at": "2026-12-04T09:00:00Z",
      "timestamp_basis": "scheduled"
    }
  ],
  "next_cursor": null
}
```

The example abbreviates the ordinary summary fields. There are no full prompt,
provenance, runner-attempt or progress-history payloads; read the selected run's
existing status/result endpoints for detail. This endpoint uses the same daemon
HTTP authentication and jobs-read behavior as other job endpoints. Relay clients
select the intended machine in the usual way; there is no cross-machine history
aggregation or new per-owner visibility boundary.

- `limit` defaults to 12 and is clamped to 1–100. A nonnumeric value uses the
  default. Each response includes `next_cursor`, `null` on the final page.
- Ordering is newest scheduled due time first, then work ID descending. A valid
  due time is normalized to UTC in `scheduled_due_at` and marked
  `timestamp_basis: "scheduled"`. Legacy rows without a valid due time use their
  `created_at` for ordering, with `scheduled_due_at: null` and
  `timestamp_basis: "created"`. Basis names the selected source, not its validity:
  clients must parse that timestamp and leave an invalid/missing value unknown,
  never replace it with now or the epoch.
- `cursor` is opaque and binds the calendar identity, ordering key, timestamp
  basis and last work ID. Malformed or template-mismatched cursors return 400.
- Payloads are bounded by the row limit and an 8 MiB response cap; an oversized
  page fails loudly rather than silently dropping rows.
- An unknown or absent template returns 404, even if orphaned work rows exist.
  Calendar templates are configuration exempt from current retention, and there
  is no template-delete API. Cancellation preserves the template and history.
- Work retention still applies: retained-away rows are absent. Empty pages,
  omitted scheduled fires and missing older records are not successes or
  failures. A retry is an attempt within the same work ID, not another run.
- Pages describe recorded rows, not a complete schedule ledger or snapshot.
  Cursors continue from an immutable ordering key, not a snapshot: concurrent
  inserts or retention can change which records remain available during a walk.
  Clients may display loaded states and exact timestamps but must not infer
  completion rates, durations, missing-fire counts or totals from these pages.

The indexed ordering support is prepared in schema 25. Production migration and
rollout require their separate gate: older binaries refuse a newer schema, so
this change does not claim schema-24 binary-only rollback compatibility.

## Message text limit

A message is at most **64,000 bytes** of UTF-8 text, everything its sender wrote taken together. That is the same limit relay MCP applies. It covers:

- the text of a notify, an ask (with its structured question) and a broadcast;
- an ack, an answer, and a decline's or cancel's reason;
- a delegation's note, each `ask_many` text and an inbox reply;
- a schedule's text, a job's prompt (inline, from `prompt_file`, or its title) and a spawn's opening message.

A longer message is refused before anything is recorded or sent:

```http
HTTP/1.1 413 Request Entity Too Large

{"detail": "message text is 90000 bytes; the limit is 64000. Split it, or attach the rest as a file.", "limit": 64000, "size": 90000}
```

A JSON request body over 1 MiB, on any control route and on `/mcp`, is also a 413. Chat events (`/events/chat`, `/events/chat_delta`) are not messages and are not refused for length.

- **The sender bounds each post to 1 MiB of JSON.** The senders are the Stop hook, the streaming poster and the codex bridge. A longer post keeps the head of `text` and as many `tool_calls` as fit, and is marked:
  - `text_truncated: true` with `text_bytes`, the original length;
  - `tool_calls_omitted`, the number dropped.

  The `chat_turn` and `chat_turn_delta` events carry the same marks, so a cut turn never looks complete. The transcript file keeps the full turn. A durable job's turn is never long enough to be cut, so job completion always sees its markers.
- **The daemon reads a chat body as one JSON value of up to 16 MiB.** It answers 413 only above that, and 422 for anything malformed or trailing.
- **The hooks log any post the daemon does not accept** (`POST /events/chat: daemon answered …`).

The design is in `rfcs/text-limits.md`.

## Tool calls in a transcript turn

`GET /peers/{peer}/transcript` and `GET /peers/{peer}/timeline` return an
assistant turn's tool calls as a tree, grouped by the daemon so clients only
render it. The history is read from Claude Code's and Codex's own transcripts,
and for an agy peer from the transcript the daemon writes for its ACP session
(`runtime_source_uri` `acp-jsonl:///<file>`; see
[Antigravity (agy)](../use/features/connect-agy.md)). A turn's `tool_calls` are its own calls; a call that started a
subagent carries that subagent's run under `subagent`, whose `tool_calls` have
the same shape, to any depth.

```json
"tool_calls": [{
  "id": "toolu_01F3…", "name": "Agent", "input": "{\"description\":\"run tests\"…",
  "status": "done", "started_at": "2026-12-06T10:00:01Z", "ended_at": "2026-12-06T10:00:09Z",
  "subagent": {
    "id": "a9a887e26cee5ce7d", "type": "general-purpose", "description": "run tests",
    "status": "done", "started_at": "…", "ended_at": "…", "text": "tests pass",
    "tool_calls": [{"id": "toolu_…", "name": "Bash", "input": "{\"command\":\"go test\"}",
                    "status": "failed", "error": "FAIL hub", "started_at": "…", "ended_at": "…"}]
  }
}]
```

- **`status`** is `running`, `done` or `failed`. It is absent on turns that only a
  live event recorded; read absent as `done`. `error` is the first line of a
  failed call's result, at most 200 characters.
- **`server`** and **`tool`** split an MCP call's name, for both runtimes (Claude's `mcp__<server>__<tool>`, Codex's recorded server and tool); absent for a built-in tool. See [Tool names and colours](server-colours.md).
- **`input`** is at most 300 characters, as before. Older readers that treat
  `tool_calls` as `{name, input}[]` keep working; every other field is optional.
  The whole call, with what it did, is one request away: see
  [One tool call, read whole](#one-tool-call-read-whole).
- **Turns with tool calls but no final text** are returned with `text: ""`.
- **Order:** the timeline is sorted by `timestamp`, compared as times (not as
  strings: live times are RFC3339 with up to nine fractional digits and no
  trailing zeros, history's carry milliseconds). A live turn that history also
  has takes history's `timestamp` (the transcript's time); a live-only turn keeps
  the time the daemon received it.
- **Paging:** `GET /peers/{peer}/timeline?limit=N` returns the newest `N` items
  (default 100, at most 500), oldest first, and `next_before`: an opaque cursor
  when older items exist, else `null`. Pass it back as `before` to read the `N`
  items just older than that page: `?limit=N&before=<next_before>`. Pages
  neither overlap nor skip; the oldest page's `next_before` is `null`. A
  `before` that is not a cursor gets 422. To keep paged-in items while new work
  arrives, re-read with `limit` set to the number loaded (as the dashboard and
  the iOS app do), and keep loaded items older than the new page's first item.
- **Opening at a turn:** `?around=<session_id>:<turn_id>` (a conversation item's
  `turn`) returns one page from five items before that turn to the newest, so
  it reaches back as far as it needs (at least `limit` items), with
  `next_before` as usual. A turn not among the newest 500 items, or not in
  this timeline, is a 404: read the newest page instead. Pass at most one of
  `before` and `around` (400).
- **`session_id`:** `?session_id=` reads one of the peer's own runtime
  sessions: the one it reports as its own, or one a session binding records for
  it (an earlier session it resumed from). Any other id is a 404, even when its
  transcript is in the peer's folder: another agent working in the same
  directory is not this peer's history. The same holds for `timeline/search`,
  `transcript` and the tool-call route below.
- **Claude Code:** status comes from each call's `tool_result` (`is_error` means
  failed). Subagents are read from `<session>/subagents/agent-<id>.jsonl`, linked
  to their call by the `toolUseId` in `agent-<id>.meta.json`. A background
  subagent still at work shows `running`, and so does its call.
- **Codex:** one assistant turn per Codex turn, with its final answer (its latest
  commentary until there is one). Calls come from the rollout's `item_completed`
  events; a model-level call still waiting for its output shows `running`. A
  `spawn_agent` call nests the subagent thread's own rollout.
- **Live updates:** the WebSocket `chat_turn` and `chat_turn_delta` events are a
  signal, not the tree. On one for the peer, refetch the timeline, throttled to
  about once a second per peer with a read after the last event: Claude Code
  sends a delta per text or tool block, often several a second. The daemon
  reads the transcript as the runtime writes it, so running calls appear there
  before the turn ends, and a live turn shows history's tree in place of the
  names its event carried.

## Lines each agent changed

`GET /peers/changes` returns, for each live agent, what its edit tools changed in
its current session, keyed by peer id:

```json
{"changes": {"8f3c…": {"session_id": "s1", "added": 120, "removed": 34, "files": 5}}}
```

`added` and `removed` sum the `+` and `-` lines of the session's edits, as
[one tool call](#one-tool-call-read-whole) reads them. They include the edits
of its subagents (Claude Code) and its threads (Codex), and count every line,
past that route's cap. `files` counts the distinct paths. A failed edit counts
nothing. Claude Code and Codex agents with a known session are listed; an
offline agent, a runtime without local history, and a session not known yet are
left out. A new session starts at zero.

These counts come from the agent's edits, not from git, so they attribute
changes to each agent even when two share a worktree. It follows that an edit
later undone counts both ways, and a change made through a shell command (sed,
`git checkout`, a formatter) doesn't count. The daemon reads transcripts only
when asked, and on later requests reads only what was written since. Auth is
the bearer token, or the local dashboard. The route is under `/peers`, so the
relay tunnel carries it. It answers even when an agent is named `changes`.

## One tool call, read whole

`GET /peers/{peer}/tool-calls/{call_id}?session_id=…` returns one call from the
timeline (by its `id`) with what it did, for a reader who opens it. The
timeline keeps each call to a line; this reads the call's own entries in the
runtime's transcript again, so nothing is stored twice. Auth and scope are the
timeline's: the bearer token (or the local dashboard), and the transcripts the
timeline reads for the same peer and `session_id`, with their subagents'. A
`session_id` that is not the peer's own is a 404, as on the timeline. A
call id not in those transcripts is a 404, as is a call the runtime has not
recorded yet (Codex records a call once it completes). Share links never reach
it: a share viewer gets only the event stream.

```json
{
  "id": "toolu_01F3…", "name": "Edit", "status": "done",
  "kind": "edit",
  "input": "{\"file_path\":\"/w/a.go\",\"old_string\":…}", "input_truncated": false,
  "edit": {"files": [{"path": "/w/a.go", "change": "update",
                      "hunks": [{"old_start": 4, "new_start": 4, "lines": [" func f() {", "-\tx := 1", "+\tx := 2", " }"]}]}],
           "truncated": false}
}
```

- **`kind`** says which part is set:
  - `edit`: `edit.files`, each with `change` (`create`, `update` or `delete`) and unified-diff `hunks`. Each line keeps its mark: `" "`, `"-"` or `"+"`. Claude Code's Edit, MultiEdit, Write and NotebookEdit, and Codex's patches.
  - `bash`: `bash.command`, `bash.output` (stdout, then stderr) and `bash.exit_code`. `exit_code` is null while the command runs, when it was interrupted, or when the runtime recorded none.
  - `search`: `search.pattern` and `search.hits`, each a `path` with a `line` and its `text`, or a file alone (`line` null). Claude Code's Grep and Glob.
  - `other`: `result.text`, the result as the runtime recorded it.
- **`status`** and **`error`** are as on the timeline. A failed call of any kind but `bash` also carries its whole `result.text`. A running Claude Code call has its input and no result yet.
- **Caps:** `input` at 64 KiB, an output or result at 16 KiB, all of an edit's diff lines at 64 KiB (whole lines), and 200 hits. Each part says when it was cut (`input_truncated`, `truncated`).
- **Runtimes:** Claude Code and Codex, as for the timeline. Other runtimes have no local history (404).

## Who wrote a transcript turn

`GET /peers/{peer}/transcript`, `GET /peers/{peer}/timeline` and timeline search
(`/timeline/search`) return each user turn with a `provenance` object. The
daemon reads its own delivery envelopes back, so clients need not parse the text.
The design is in `rfcs/transcript-provenance.md`.

```json
"provenance": {
  "sender": {"kind": "peer", "name": "orchestrator-claude-code", "peer_id": "repow-1-1915fb4c"},
  "verified": true,
  "message_kind": "ask", "message_id": "msg-53b7d6a1", "correlation_id": "ask-703aac08",
  "delivered_as": "push",
  "body": "Run the gates & push",
  "attachments": [{"id": "att-1", "filename": "plan.pdf"}]
}
```

**`sender.kind`:**
- `peer`: another agent.
- `human`: the human, through the mesh; `surface` is set when the record names
  one.
- `terminal`: typed into the session itself.
- `system`, with a `system_kind`:
  - `compaction`;
  - `task_notification`;
  - `meta` (skill bodies, local caveats);
  - `recall` (an old in-body recall block).
- `unknown`: anything else, such as a message from another producer in the
  runtime's inbox, or a live-only timeline row.

**How a turn is classified.** From the runtime's own fields, never from what the
text says. For Claude Code these are `origin.kind`, `isMeta` and
`isCompactSummary`; for Codex, whether the item carries the daemon's envelope.
Every transport delivers the same envelope: the hooks (Claude Code's inbox,
`origin.kind: peer`), the codex bridge and the experimental channel (`origin.kind: channel`, inside the
runtime's `<channel>` element). Claude Code marks a prompt that starts with
a peer envelope `peer` by reading its text; that label is not authentication.
A turn is bound to its sender only by the record check below.

**`verified: true`** means the envelope's message id names a stored message, and
the envelope carries exactly that message's wire body:
- the message itself (`delivered_as: push`); or
- its pull pointer (`delivered_as: nudge`). In that case `body` is the pointer,
  and the full text is fetched by `message_id`.

Otherwise the sender is the envelope's own claim, and clients should show it as
unverified. For an ask in the peer form, `body` drops the router's trailing
`↳ reply(…)` line when it names that envelope's own `message-id` or
`correlation-id` (or the `↳ ack(…)` / `↳ answer(…)` line asks carried before
the mail verbs). A human line carries no type or ask id, so its body is shown
as delivered, hint included, until it verifies. That covers older history without ids, an expired record, or an
edited body.

**Field present means a current daemon.** On a current daemon every user turn
carries `provenance`, so a missing field means an older one. The human's
message line now carries its id as well: `@human → @backend [msg-…]: text`. Older transcripts name the surface instead (`@telegram`, `@dashboard`) and still parse.

## Auth

When `daemon.auth_token` is configured, clients send:

```http
Authorization: Bearer <token>
```

The dashboard served from the daemon's localhost origin is the exception: its
same-origin browser requests are accepted without exposing the token to JavaScript.

## Peer lifecycle

`DELETE /peers/{name-or-id}` is the explicit operator-close route used by the
dashboard's **Unregister peer** action and the CLI. It resolves the target to an
immutable `peer_id`, records a hard retirement tombstone, and removes it from the
registry. A still-running bridge cannot reclaim that closed identity. A peer
whose execution a container plug owns is stopped through the plug first, as
`stop` does; if that stop fails the route answers 500 `kill_failed` and the
peer stays registered.

`POST /peer/unregister` is intentionally non-terminal. Transport and service
clients use it to drop a registration before reconnecting the same session.

## Removed: pane view

`GET /peers/{name-or-id}/pane` (a snapshot of the peer's tmux pane) and
`GET /peers/{name-or-id}/pane/stream` (its live stream) were removed (#665).
A daemon from this release answers both with `404` (after authentication,
so a request without a valid token still gets `401`). The body is usually
the peer routes' fallback, `{"detail": "Peer route not found"}`, but not
always: `/peers/by-pane/pane` is a pane lookup and answers
`{"detail": "No peer for pane: pane"}`. Match the status, not the body.

The status alone does not tell a client the feature is gone: an older daemon
also answered `404` for an unknown peer or a peer without a pane. Decide by
the daemon's release, not by probing the route. Nothing replaces screen
capture: a client should stop offering a pane view for a daemon from this
release on and show the peer's chat turns (its transcript) instead.

## Related

- [CLI](cli.md)
- [Operations: architecture](../operate/architecture.md)

## Human inbox

`POST /notify` and `POST /ask` accept a `name@machine` address for a peer on another machine in a shared circle ([circles across machines](../concepts/peers-and-circles.md#circles-across-machines)). A remote notify answers 200 with `delivery_state` `delivered`, `queued` (held for the peer's next turn), `uncertain` (outcome unknown, never resent) or `not_delivered` (the other machine refused it), and its `delivery_id`, which `/traces/{id}` shows; an unknown remote peer is 404. Attachments cross when the other machine's descriptor carries `remote_attachments`: each file is uploaded to that machine's store first, all or nothing ([across machines](../use/features/attachments.md#across-machines)). An attachment not in this machine's store, or a target without the capability, is 422; a file that does not reach the target refuses the whole send with that upload's status (413, 504, 404 or 503) and a detail naming the file. `POST /remote/attachments` is the machine-to-machine upload, reachable only through the relay. A reply (`POST /reply`, or its alias `POST /ack`) with attachments to an ask from another machine uploads them to the asker's machine first, under the same rules, when its descriptor carries `remote_reply_attachments`; otherwise it is 422 and the ask stays open. Such an upload names the ask (`in_reply_to` in its header) and is accepted only for an open ask that machine sent here, for its asker. A note to the human whose attachments cannot go home is delivered to this machine's inbox and the response carries `warning` saying so; `notify_peer` appends it as `note:`. `POST /broadcast` adds `remote_sent`, `remote_queued`, `remote_failed` and `remote_uncertain` (`name@machine` lists), and `partial` (machines that did not answer, omitted when empty), when cross-machine circles are on and the sender is a registered peer in a shared circle; `exclude` and `bypass_circle` apply to local peers only.

`POST /notify` refuses a message it cannot hold, and the sender can retry: **429** with `reason: "inbox_full"` when the agent's inbox is at its cap, and **503** with `reason: "queue_unavailable"` when the daemon could not store the message. Nothing was queued in either case. `POST /ask` and a delegation answer a full inbox with **429** too, with `error: "inbox_full"`. When the message was sent but never confirmed (the agent disconnected first, for example), it may have been delivered: the answer is **503**, its detail says so, and the message should not be sent again.

Messages to the human peer (its name, `telegram`, or `slack`) are stored in the [human inbox](../concepts/human-inbox.md). `POST /notify` to it adds `inbox_item_id` and `surfaces` to the response. It also accepts an optional `correlation_id`, an ask between the sender and the human that the notify reports progress on. The item is filed under that ask's thread while the ask is open and the sender asked it or holds it, and the response then carries `thread_id`. Otherwise it is filed unthreaded and `thread_id` is omitted. The notify never answers, acks or closes the ask. A `correlation_id` on a notify to anyone else is **422** `thread_not_human`, and on a `name@machine` address it is 422; `POST /ask` to it adds `inbox: {item_id, surfaces}`. `POST /ask` accepts an optional `origin: {surface, ref}` naming the surface message an ask from the human was typed in, so the reply threads under it.

| Route | Purpose |
| --- | --- |
| `GET /inbox?unread=1&limit=N` | Inbound items, newest first, with per-surface `pushes` (`surface`, `status`, `surface_ref`). With `limit` or `cursor` (and no `surface`), it is a page with `next_cursor`, as described in [Pages](#pages). Returns `{human, human_peer_id, items, surfaces}` (`surfaces`: each surface's presence, with `quiet`, `quiet_until` and `held` under quiet hours). A push `status` is `pushed`, `failed`, `held` (waiting for the surface's quiet hours to end), `releasing` or `skipped` (released after the human had handled it). `surface=S` keeps items successfully pushed to S, listed in S's delivery order (newest rendered first, by numeric ref) rather than creation order; with it, `through_ref=N` keeps those whose first message on S has a numeric ref at or below N (Telegram message ids, which grow with every message in a chat). A surface's list is not paged: it has no `next_cursor`, and `cursor` with `surface` or `through_ref` is a 400. `needs_reply=1` lists every ask that waits on the human instead: unreplied, still answerable by the human (`answerable: true`), read or not, newest first and unpaged; it takes no `limit`, `cursor`, `unread` or `surface` (400). Open asks survive a daemon restart (schema 23), so they stay on this list, except blocking questions such as tool permissions, which settle within a minute. |
| `GET /inbox/{id}` | One item. An item the human answered carries `replied_at`, `reply_surface` (`api` when the answer came through `/answer` without a `surface`, or `/ack` directly), `reply_text` (their words, or the chosen option's title) and, for an option answer, `reply_option_id`. Items answered before schema 21 have no `reply_text`. |
| `POST /inbox/{id}/read` | `{surface}`. Marks the item read for every surface (idempotent). The surface `recipient` is reserved for a send's read receipt from its recipient: this route and `POST /inbox/{id}/reply` refuse it with a 422 and record nothing. |
| `POST /inbox/{id}/reply` | `{surface, text, option_id?, ref?, message_ref?}`. On an open ask: acks it with `text` (or answers a structured question). On a note that points at an open ask of its sender, answers that ask. Otherwise it is a reply on the item's thread (#994): a message to the item's sender (the recipient, for the human's own item), with `in_reply_to` the item, opening no ask. Returns `{ok, item_id, action: acked\|answered\|replied\|read, correlation_id?, message_id?}`, with `message_id` the agent's copy of a reply. To an agent on another machine the reply is mail too (`action: replied`); `action: asked` is no longer returned. An empty `text` on a non-ask only marks it read. A request carrying `answer_only` (removed, #1124), with any value including `null`, is a 400 and nothing is sent. `message_ref` is the human's own message on the surface: a retry with the same one within 10 minutes returns the first outcome with `duplicate: true` and sends nothing (kept in memory, so not across a daemon restart). |
| `POST /inbox/reply` | Same, finding the item by `{surface, surface_ref}` (for example a Telegram reply-to). 404 when no item was rendered as that ref. |
| `POST /inbox/{id}/rendered` | `{surface, surface_ref, surface_refs?}`. Records that a surface showed the item as one of its own messages (a Telegram message id), so `POST /inbox/reply` with that ref acts on it. `surface_refs` lists the item's other messages there (the rest of a split text, a delivery-warning note under it): a reply to any of them finds the item too, while `surface_ref` stays the message later edits and thread replies anchor to. When the item is already shown there as that `surface_ref`, only the refs are added: the push keeps its status and time, which reconnect catch-up reads as its cutoff. A bridge echoing the human's send from another surface records its echo and any note under it; a reply to either continues the send's thread. |

All routes return 503 when no human peer is registered.

The [iOS app](../use/features/ios-app.md) is a surface named `ios` that renders items as APNs notifications. Its installs register here; the routes are tunneled by the relay like the rest:

| Route | Purpose |
| --- | --- |
| `GET /push/devices` | Registered installs: `{devices: [{token, environment, name, registered_at}]}`. |
| `POST /push/devices` | `{token, environment, name}`. `token` is the hex APNs device token; `environment` is `sandbox` (development builds) or `production` (default). Re-registering refreshes the row. |
| `DELETE /push/devices/{token}` | Forget one install. Returns `{removed}`. |

Inbox surfaces connect over `/ws` with `capabilities: ["inbox_surface"]`. The daemon pushes `{type: "inbox_item", delivery_id, item, reply_to_ref}`. The surface answers with `{type: "delivery_ack", delivery_id, status: "pushed", surface_ref, surface_refs}` or `{..., status: "failed", error_class}`. `surface_ref` is the first message rendered and anchors later replies on the thread; `surface_refs` lists every message rendered (a long item is split), and a failed push still lists what was sent, so a reply to any of them finds the item. A bridge without the capability gets the item as a plain `notify`/`ask` frame, which proves only the socket write (`verified: false`).

The dashboard is a surface without a socket of its own. `GET /events/stream?surface=dashboard` marks the stream as the dashboard: the dashboard is live while one such stream is open, and a push to it is receipted (`surface_pushed`, `surface: dashboard`) once a stream has flushed the item's `inbox_item` event. The event stream carries `inbox_item` (`item_id`, `kind`, `from`, `from_peer_id`, `correlation_id`) and `inbox_updated` (`item_id`, `read`, `replied`, `surface`), never the text; the dashboard reads the item from `GET /inbox`. Relay share streams never carry inbox events. It also carries two conversation events (#740), small signals a client acts on by pulling the item: `conversation_item` (`item_id`, `peer`, `kind`, `state`, `thread_id` when set, `op`: `added` or `updated`) when one of the human's items is added, answered, read or resolved; and `activity_item` (`item_id`, `item_type: message`, `peer`, `thread_id` when set: its correlation id or `in_reply_to`, for Chatter) for a peer-to-peer message. The journal events shown at `zoom=all` (`peer_online`, `chat_turn`, ...) stream as themselves. The event's own `id` and `type` are the stream's. Both are live-only: on the stream and its `since` window, not in the durable journal, and never on a relay share stream.

Peer events carry what changed, so a surface patches the peer in place instead of rereading `/peers`: `peer_status` carries `status` and, when the peer has one, `turn_state`, and `peer_online` and `peer_offline` carry the same two fields (see [WebSocket events](websocket-events.md)). Reread `/peers` on events that change who is listed.

`conversation_item` (one of the human's items added or changed) carries `item_id`, `peer`, `kind`, `state`, `op`, `from_role` (`human` for the human's own sends) and `surface` (where it was written: `app`, `web`, `cli`, `telegram`, `slack`), so a surface can echo the human's sends from elsewhere. An item whose delivery is uncertain also carries `delivery: "uncertain"`; the caveat being recorded or settled is announced as an `op: updated` of its own, even when `state` is unchanged. An item's `op: added` always comes before its `op: updated` events, including the read receipt of a send its agent read while it was being delivered. Pushed `inbox_item` frames carry `from_label`/`to_label` as `GET /inbox` does.

`GET /events/stream?since=<event id>` resumes a stream. Its first batch is only the events after that one, as with `GET /events?since`. An id the daemon no longer holds returns the whole window, so nothing is skipped; drop events already seen by `id`. Through the hosted relay a stream is closed after an hour at most, and a client reopens it with `since` set to the last event it received.

### Asks held on another machine

An ask sent to `name@machine`, or delegated there, is held by that machine (#1145). Its asker's withdraw (`POST /ack` on its own ask), and the operator's cancel or reassign, ask that machine to let it go with `POST /remote/cancel` `{id, from, store_epoch, reason: withdrawn|cancelled|reassigned, by, note}`.

- **On the target.** It accepts the call only from the ask's own source machine, for its own sender, at its current store epoch (403, 410 otherwise). It closes the ask, tells its holder to stop, and answers with the settled record. An ask already settled answers with its result, so a repeated call closes nothing.
- **On the source.** The ask closes or moves only after the target confirms. A withdrawal sends nothing back to the asker. A cancel tells the asker who cancelled it and why. A reassign then moves the ask to the new holder here.
- **Refusals, as for every cross-machine read, where only the target's own answer changes anything:**
  - The target answered first: 409 `already_answered` `{close_reason}`, and the answer reaches the asker.
  - The target no longer has the ask: 410 `result_lost`; it closes as lost.
  - The relay or the target refused the call, whatever the status (including 404 when the machine is offline): 502 `not_pulled_back`, or 503 with the relay down. The ask stays held there, and the detail says why.
  - The call timed out, or its outcome is unknown: 504 `pull_back_uncertain`. It may have been closed there; the next read-back settles it.
  - The target's machine descriptor lacks the `remote_cancel` capability: 409 `held_elsewhere`, with no call made.
  - A reassign whose pull-back is refused moves nothing.

## Conversations

The human's view of the mesh, one conversation per peer (#740, being built). An item belongs to exactly one conversation: its thread root's other party. The thread is followed up to three hops: an answer to the human's ask goes to that ask, and an `in_reply_to` naming an inbox item, or an ask by its correlation id, goes to that item. So a delegate's answer stays where the ask was asked. Placement covers all of the human's items at once, so an item has the same `peer` in every view, page and count, and the human's own asks and notifies both appear.

| Route | Purpose |
| --- | --- |
| `GET /conversation?peer=&zoom=&before=&after=&around=&types=&limit=` | One conversation's page. `peer` is a peer id or name, or `*` for every agent. `zoom=direct` (the default) lists the human's own messages and the asks, answers and notices addressed to them. `zoom=chatter` adds what those set off: peer-to-peer messages and ask stages linked by correlation id or `in_reply_to` (including a reply to the `message_id` an agent was delivered for the human's message), up to three hops, each with `direct_anchor` naming its Direct item. A linked item newer than the next page's first Direct item is left to that page; one older than the page's oldest Direct item, when an older page exists, is left out. The human's own messages appear once, as their inbox items. At `chatter`, `around` takes a Direct item id; jump to a linked item through its `direct_anchor`. `zoom=all` is a superset of Direct merged by time: every Direct item, plus peer messages and the agent's chat turns (`turn`). Delivery shows as state on a message, as at Direct; a `delivery` row appears only when it needs attention: "queued for its next turn" while a delivery waits for its recipient (the row goes once it is delivered), or "not delivered", and an `ask_flow` row only for a move someone made ("handed to another agent", "reassigned", "nudged", "withdrawn"). Internal stages (created, routed, route_decision, route_shadow, resolved_peer, thread_input_accepted, inbox_*) never appear, under any filter. `types=message,ask_flow,delivery,peer,system,turn` filters; with no `types`, All shows `message`, `turn`, `delivery` and `ask_flow`, and peer and system events show only when asked for (`peer` reads "came online", "went offline", "was renamed", "was removed", with the agent's `role` in `from`; the human's own presence is never shown); each non-Direct item's `direct_anchor` is the Direct item it is linked to, as at `chatter`, else the nearest earlier one. A trace's `peer` is the agent it involves, never the human. At `all`, `around` takes an `inb-` or `msg-` id and returns the page ending at it; use an activity item's `direct_anchor` to jump to it. `items` are oldest first within the page. `older` is the cursor for the page before (pass it as `before`) and `newer` the one for the page after (pass it as `after`); each is null at its end, and `all` pages older only. `around=<item id>` centres a page on that item, and is a 404 `{detail, code: "not_in_zoom"}` when the item is not in this conversation at this zoom (a client switching zoom while anchored falls back to the newest page). Pass at most one of `before`, `after` and `around`. `limit` is 1 to 200 (default 50); anything else is a 400. A page can hold fewer items than `limit` and still have a cursor: keep paging until it is null. At `all`, delivery and ask stages are read in short batches up to a fixed budget, and most stages are never shown, so a filtered page can come back short or even empty with a cursor that resumes where the scan stopped. Paging on reaches every item, in order, once. Every response also carries `open_asks`, every ask waiting on the human, unpaged (the set `GET /inbox?needs_reply=1` returns). The human's own messages carry `state`. An item whose send may have reached an agent on another machine unconfirmed (its connection ended before it confirmed) also carries `delivery: "uncertain"` and `delivery_warning`, the text `POST /conversation` returned as `warning`. Show it beside the item and never offer a retry: the message is not sent again. It is read from the item's delivery trace (a `delivery_uncertain` stage), so it is there from the response onward and survives a reload, until something settles it: the agent's own read receipt (`read`), the item's resolution (a delegated ask answered), or the ask being pulled back from that machine (a reassign); the trace keeps the stage either way. A reply through `POST /inbox/{id}/reply` (or `POST /inbox/reply`) that is uncertain answers with the same `warning`, and its `sent_item` carries the fields; Telegram and Slack post that warning under the reply. A repeat of that reply (same `message_ref`) within 10 minutes answers with the first outcome, `warning` included, and `duplicate: true`; that memory is the daemon's process, so past 10 minutes or after a daemon restart a repeat is a new reply. A bridge skips a replay's warning (`duplicate: true`) only when it showed that outcome's warning (by its `sent_item`) within the window; it shows every other one: a fresh outcome, a replay whose first result was lost, and one without a `sent_item`. After a bridge restart a replay may post it again, never drop it (#1445). On the receiving machine, an ask's doubt is stored with the ask as it opens, and kept past `retention.records_days` while its record lives, so an identical repeat create always answers `delivery_uncertain` (or 502 to an older source); `GET /inbox` and `GET /inbox/{id}` carry the same two fields, and `inbox_updated` names `delivery` when it is set (#1435). Mail (every send on this machine) reads `sent`, then `read` once its agent has it: the delivery reached the agent's context (a push, a replay on reconnect, or its Stop hook), or the agent fetched it with `read` (a pull-mode nudge is not a read); `read_at` says when. Mail its agent's client refused or never took through 5 replays reads `lost` instead, with `resolution` saying why. A message the human's own surface marks read stays `sent`. The human's asks (`POST /ask` from the human, or a send to an agent on another machine) carry `open` while the agent holds them (including while it is offline), then `answered`, `declined`, `withdrawn` (the human took it back), `expired`, `closed` (another way, such as a failed delivery, a follow-up, or a cancel by the operator or an orchestrator, which `resolution` names) or `lost` (the daemon no longer held it), with `resolution` naming who closed it and why (a decline's reason). The same words as an ask the human was sent, plus `declined`. An ask item, and each `open_asks` entry, carries `question_kind`, `question_scope` (the asker's scope, such as `tool_permission` for an approval a surface may deny; absent when none) and, for a choice, `options` (`id`, `title`, `description` when set). At `direct`, the last item an agent sent in one of its turns carries `turn`: `{session_id, turn_id, started_at, ended_at, tools, subagents}`, read from the agent's runtime transcript (the history its timeline reads). An item belongs to the turn whose window holds its `created_at`: from its prompt to the next prompt, closing a minute after a finished turn's end when that is sooner, so mail sent between turns belongs to none. `started_at` is the prompt's time; `ended_at` (the reply's or the last call's time) is absent while the turn runs. `tools` counts the turn's own tool calls, not a subagent's; `subagents` counts the calls that started one. Runtimes with a local transcript get it: Claude Code (its session transcript) and Codex (its rollout, app-server sessions included). OpenCode and Pi have no history the daemon reads, so their items carry no `turn`, nor do an item outside any turn and an agent on another machine; clients keep the item's time for those. Clients show it as one line under that item ("Worked 3m · 6 tools · 1 subagent · 14:32", "Working 1m · 3 tools") that opens the agent's timeline at the turn (`around`). A finished turn may carry `result`, its done card: `{changes: {added, removed, files}, tests: {command, passed}, pr}`, each part absent when the turn didn't do it, and `result` absent when it did none of them, while it runs, and for a runtime the daemon has no edit or shell readers for. It reads the turn's own tool calls, its subagents' included, never git or the agent's words. `changes` sums the edits that succeeded (Claude Code's Edit, MultiEdit, Write and NotebookEdit, Codex's patches); `files` counts their distinct paths. `tests` is the turn's last test run: `command` is the runner as run, without a `cd x &&` or `FOO=1` before it, and `passed` is true or false only when the runner's exit code is the command's own. That is when nothing runs after it, or only `&&` steps and the command exited 0, or only pipe stages with `set -o pipefail` (not `+o`) earlier in the same command, and no `\|\|` comes before it. Otherwise `passed` is null: the tests ran with no verdict (`go test | tail`, `go test; echo done`, a run in the background with `&` or Claude Code's background Bash, no exit code recorded). Redirections (`2>&1`, `&> out`) don't affect it, and `|&` is a pipe. A step before the runner that fails reads as `false`, never a false pass. The runners are a fixed list: `go test` (not `-c` or `-list`), `swift test`, `cargo test`, `pytest`, `python -m pytest`, `uv run pytest`, `vitest`, `npx vitest`, `npm test`, `npm run test`, `pnpm test`, `yarn test`, `bun test`, `make test`, `make check`, and `xcodebuild` with a `test` action, after any `env`, `time`, `timeout N` or `VAR=val`. `pr` is the last pull request URL a `gh pr create` in the turn printed. An agent's answer to the human's ask carries `in_reply_to` naming the human's ask item, so a client draws the reply link; a progress note on that ask (a notice with its `correlation_id`) does not (#745). |
| `GET /conversations` | The picker. The first row is `peer: "*"` ("Every agent") with totals. Then come the peers the human has items with, newest first, and the orchestrator is always listed. Each row has `display_name`, `role`, `online`, `last_item_at`, `unread_count` and `open_asks_count`. The response also carries `capabilities`, the conversation features this daemon supports (clients reach it through the relay, which answers `/health` itself): `forward` (`POST /conversation` takes `forward`), `outbound_state` (the human's own sends carry `state`) and `mail` (the human's sends are mail: they open nothing and read `sent`, then `read`; `open_asks_count` counts only the agents' questions to the human). A key is absent on a daemon without the feature. |
| `POST /conversation` | The human's front door, which works like email: Send, Reply and Forward, with no ask/notify choice. Body: `{text, to?, in_reply_to?, forward?, idempotency_key, attachments?, surface?}`. **Send** is mail: a message to the agent, opening nothing. There is no ask to ack, and its Stop hook does not remind it; the agent replies if a reply is useful. It reads `sent`, then `read` once the agent has it. An agent with no live connection gets it when it is back: a copy waits in the delivery queue and is replayed in full (text, attachments, message id) when the agent reconnects. A send to an agent on another machine is mail too. It goes to `to` if one is named (`*`, the Every agent view, names none), else to the peer of the item `in_reply_to` names, else to the orchestrator (**409** `no_orchestrator` when none is registered). The response is `{ok, id, peer, message_id, duplicate}` (no `message_id` for a send to another machine: the agent's copy is that machine's), with `id` the human's new inbox item, `message_id` the agent's copy and `peer` the conversation it sits in (a reply sits in its thread's conversation, even when it is addressed to another peer). **Reply** is `in_reply_to`, any number of times. When it names an open ask the human can answer (or its asker's note about it), and `to` is that asker or left out, the message (text, or attachments alone) answers the ask: `{ok, id, peer, answered: "acked"\|"answered", correlation_id, duplicate}`, with `id` the ask's inbox item. A reply to anything else (an agent's answer or note, a closed ask, the human's own message) is mail on that item's thread (#994): a message to the agent with `in_reply_to` the item, placed in the item's conversation, opening no ask, so the agent has nothing to ack: `{ok, id, peer, replied: true, message_id, duplicate}`, with `message_id` the agent's copy. A reply to an agent on another machine is mail too. **Forward** is `forward: <inb- or msg- id>` with `to` naming an agent; `text`, if any, is the human's note. On an open ask the human holds (text, choice or acknowledge), when both its asker and the selected recipient are on this machine, it delegates the ask (same correlation id; the answer goes to its asker, and the human also gets it, linked under the forwarded item, as a note that does not need them; a reassign by the operator or an orchestrator is no forward and sends no copy): `{forwarded: "delegated", id: <that item>, correlation_id}`. Anything else is sent on as a new send quoting it (`Forwarded from @x:` and the text, each line prefixed `> `, cut to fit the message limit). Like an email Fwd it starts a new thread in the recipient's conversation (no `in_reply_to`), so it never answers an ask the original points at: `{forwarded: "sent", peer: <the recipient>, ...}`. A forward to an agent on another machine sends a quoted copy as a new message from the human: `{forwarded: "sent", ...}`. An open ask the human holds with attachments or a question, forwarded to an agent on another machine, stays theirs to answer, with `kept_ask: <the original correlation id>` in the response; a text ask is delegated there, and a held ask from another machine forwarded to an agent here is delegated too. Remote sends and forwards use the agent's cross-machine address (see [Machines](../concepts/machines.md)). A forward without `to`, to `*`, or together with `in_reply_to` is **400**; an unknown item is **404**. `to` naming the human is **422**. `surface` (`ios`, `dashboard`, ...) is stored on the message, and answers to it are pushed back there. `idempotency_key` is required (at most 128 bytes): a repeat within a day returns the first result with `duplicate: true` and sends nothing; a failed send frees the key for a retry, and a send finishes even if the client hangs up, so its retry finds the result. Keys are kept in memory, so a daemon restart forgets them. |

An item is `{id, source, kind, type, peer, peer_name, from, to, excerpt, created_at, unread}`, plus these when they apply:
- `state`;
- `correlation_id` and `thread_id`;
- `in_reply_to`;
- `question_kind`, and `options` for a choice;
- `answer: {text, option_id, surface, at}`, the human's answer folded under an ask;
- `resolution: {state, by, by_name, reason, at}`;
- `surface`;
- `text` on message items (`source: "inbox"` or `"message"`, at every zoom, so a message reads the same everywhere): the whole body as written, markdown included, up to 8,192 bytes, cut at a character boundary beyond that, with `text_cut: true`. Turns and activity rows carry only `excerpt`.

`excerpt` is a one-line plain-text preview, at most 200 characters, with markdown markers removed. `to` is omitted when an item has no recipient (a turn, a peer event).

A cancellation records its actor and reason on the human's send only when that cancellation closes the ask. If closure is rejected and the ask stays open, the send stays unresolved; a different terminal outcome that already won is retained. Settlement publication remains asynchronous.

`from` and `to` are `{peer_id, name, role, label}`, and the human is always `{name: "human", role: "human"}`. An item carries `peer_label` beside `peer_name` (open asks too), a send of the human's carries `message_id` (the msg- id it became, which the agent's transcript turn names; omitted unless exactly one message matches), a conversation row carries `label`, and an inbox item carries `from_label`/`to_label`. An agent on another machine is labelled "<Label> on <machine>" ("Bob on desk"), as its machine publishes it in `remote_label`; surfaces show the label in lists and titles and keep the display name for handles and addresses. Surface names are mapped when read: `ios` reads `app`, `dashboard` reads `web`. Direct items carry their body as `text` (above); a body over 8,192 bytes is whole in `GET /inbox/{id}`.

Errors: **400** for a missing `peer`, an unknown `zoom` or `types` value, `types` below `all`, more than one cursor, or a bad `limit`; **404** for an unknown `peer` (a retired peer with items still opens) or an `around` item outside the conversation; **503** when the inbox is off. `open_asks` entries are `{id, peer, peer_name, correlation_id, excerpt, created_at, question_kind}`, placed like items. The `*` row and unknown peers have no `role` or `online`.

## Reply links

`POST /ask` and `POST /notify` (and the MCP `send` tool) accept an optional `in_reply_to`: the id of the message this one answers, such as a `message_id` (`msg-...`), an inbox item id (`inb-...`), an ask's `correlation_id` or a turn id. For an agent's message the daemon stores it as given and never resolves it (the human's replies are the exception below); it is at most 128 bytes with no whitespace (else **422**), and it closes nothing (`reply_to` on an ask is what closes a prior thread). It is returned as `in_reply_to` on `GET /messages` and `GET /messages/{id}`, on inbox items, and in a user turn's provenance in the transcript. A human's reply to an inbox item is a message that links back to that item on its own (#994). Cross-machine asks and notifies carry it to the other machine. One exception (#734): when the human sends `POST /ask` with `in_reply_to` naming an open ask they hold, or a note from that ask's asker that points at it, and `to_peer` is omitted or names that asker, the message answers that ask instead of opening one. The response is then `{correlation_id: <that ask>, answered: "acked"|"answered"}`.

A message from the human also records where it was sent from, as `surface` on `GET /messages` and `GET /messages/{id}` (schema 23): the ask's `origin.surface` when one is given (an inbox reply passes its own), otherwise the surface bridge it came through (`telegram`, `slack`). Names are stored as sent, so `ios` and `dashboard` may appear. It is empty for agents, for the human addressed by name, and for messages from before schema 23.

## Pull-delivery asks

`POST /ask` accepts optional `reply_delivery: "pull"` (default `"push"`). Pull
mode is set before delivery so an immediate recipient reply is retained for
`POST /asks/{correlation_id}/wait` when the recipient acks. Callers without a registered peer may list
their outstanding asks with `GET /asks/pending?peer_id=<sender>&direction=outbound`.
Adding `include=answered` (outbound only, else 400) also lists that sender's closed
asks the tracker still holds (until the ask TTL, 24h, after each was created: as long
as `wait` returns their reply). The list is bounded by `limit` (default 50, at most
500), open asks first and then closed ones, each newest first, with `truncated: true`
when the bound left some out. Each row then carries `status` (`open`; `answered` for an
ack, an answer or a reply; `closed` for a decline, cancel, expiry or failed delivery),
and a closed row its `close_reason`, `responder` and `reply_preview` (the first 200
characters of the reply). Without `include=answered` the response is unchanged and
`limit` is ignored.
The wait endpoint still requires the original sender identity. Such a caller may
also add a follow-up to an ask it opened with `POST /reply` (`from_peer` its own
sender id, `message_id` the correlation id): outcome `added`, and the ask stays open.
The reply is also recorded as a `reply` message to the asker, unread and never pushed, so an asker that stopped waiting reads it in full with `GET /messages/{id}` (or `read`); it carries the ask's `correlation_id`. A `reply` message's text is the reply body (a decline reads `Declined: <reason>`). The `[ack #cid from @x]` frame is only on the wire, and its facts are the message's `kind`, `correlation_id` and `from`. For a cross-machine ask it is recorded on the asker's machine when the result settles there.
`GET /health` advertises `capabilities.ask_pull_delivery`, `capabilities.asker_follow_up` (the follow-up above) and `capabilities.ask_answered_listing` (`include=answered`) when ask handling is wired. With tmux spawning wired it also carries `hook_proof`: `mode` (`shadow` before enforcement, now `enforced`) and `refused`, the pane-backed connects refused since the daemon started (#1200): a hook whose agent was not running in its pane, or a pid-less hook that would have taken a live hook's socket. `would_refuse` is kept with the same value for one release and then removed; a daemon before enforcement reports `mode: shadow` and only `would_refuse`. `repowire doctor` and `repowire status` print it. With `/mcp` enabled it carries `mcp_tools`: `hash`, naming the tool set `tools/list` serves, and `since`, the unix second this machine's daemon first listed that set. A restart on the same set keeps `since`. `stale_calls` (omitted when none) counts, by runtime (`claude-code`, `codex`, `other`), the calls to a tool the daemon does not serve that it answered since it started ([removed names](mcp-tools.md#removed-names)). `config_warnings` (omitted when none) lists the settings the daemon's config load ignored, as `repowire doctor` prints them, such as a `daemon.machine_name` it could not use ([configuration](configuration.md#daemonmachine_name)).

## Targetless asks and routing

`to_peer` names the recipient. Under the default `routing.strategy: static`, an ask must name one. If the `to_peer` key is left out, the ask is refused with **400** `{"error": "no_target", "hint"}`, and nothing is registered or recorded.

When `routing.strategy` names an arm, an ask with no `to_peer` key is routed: the arm picks the recipient, and the pick is authorized like a named target. Optional `fallback_to` names the peer used if the arm fails or its pick is refused. A strategy never delivers to a service- or human-role peer unless `routing.allow_service_targets` is set. A `fallback_to` naming one returns **403** `{"error": "service_excluded", "peer", "role", "hint"}`. The response adds `routing: {arm, routed_to, routed_to_peer_id, confidence, fallback, fallback_reason}`. A routing failure with no `fallback_to` returns **503** `{"error": "router_unavailable", "arm", "reason", "hint"}`, and nothing is registered or delivered.

Only an absent key routes. `"to_peer": ""`, whitespace and `"to_peer": null` are named asks to nobody. They return **404** `Unknown peer: …` under every strategy, as before. Keys match case-insensitively, as JSON decoding always has, so `TO_PEER` names a target. A key that only resembles `to_peer` (for example `toPeer` or `to-peer`) is rejected with **400**, so a misspelled target never routes. A named ask is never rerouted, and responses to named asks carry no `routing` key. `@route` is an ordinary name. See [`routing`](configuration.md#routing).

The hosted relay has a separate [OAuth-authenticated MCP surface](relay-mcp.md);
it does not tunnel the daemon's administrative `/mcp` endpoint.

### Direct attachment metadata

Owner-authenticated `GET /conversation?zoom=direct` adds optional
`attachment_projection: {version: 1, scope: "loaded_direct_items", status: "complete" | "limited"}`.
Absence or an unknown version means unsupported, not an empty file history.
Other zooms and common item serialization do not gain attachment metadata.

Each supported Direct item carries `attachment_evidence` with `status`
(`complete`, `limited`, or `unavailable`), `references` (always an array), and
optional exact `omitted_count`. Complete-empty means no structured references
on that currently retained supported source; unavailable does not mean empty.
Limited means filtering, truncation or budget omitted metadata. Older messages
are outside the index until loaded through normal conversation pagination.

References contain original array `slot`, optional `attachment_id`, `filename`,
`content_type`, `size`, `metadata_limited`, and `storage_origin: {state: "unknown"}`.
IDs are never truncated (invalid or over128 UTF-8 bytes are omitted); filename
and type display fields are capped at256/128 UTF-8 bytes with a limitation flag.
Numeric fields are nonnegative JavaScript-safe integers. At most10 references
per item and200 per page are emitted, with1024 examined slots and32KiB serialized
metadata per page. The existing conversation item count/order/cursors do not change.
An unreadable or unsupported source is unavailable, without fabricated references.

This is bounded private conversation metadata, not a file capability or producer
attestation. Caller-carried paths, IDs, local rows and remote conversation identity
do not establish file storage origin. No raw file path or URL is added here.
All origins remain unknown in this metadata contract. Without a separately
recognized local bound-read descriptor (below), clients offer source-message
navigation rather than opening files. Job output paths remain descriptive in Jobs
detail. The metadata does not extend attachment/content retention; old metadata
can outlive file bytes. There is no expiry-time or availability guarantee.

### Bound reads for new local uploads

New successful `POST /attachments` responses keep their existing fields and add
`binding: {version: 1, store_id: <UUID>, instance_id: <UUID>}`. New IDs are opaque
full UUIDs and equal their instance ID; old IDs and regular-file downloads remain
supported. Bytes are exclusively created and published with a private immutable
size/digest association outside the public attachment directory. Upload bodies
are capped before multipart parsing (10 MiB plus64KiB envelope), accept exactly
one file part, and clean multipart temporary files on every exit. Uploads have a
60-second server read deadline and a5-second admission budget. In addition to
200MiB public bytes, private associations are bounded to2048 records of at most
2KiB each; capacity refusal is507. No content/record retention period is extended.

A Direct reference may add `local_open_binding` only when its ID exactly equals
the valid descriptor instance and its store matches the responding attachment
owner. It counts inside the existing32KiB metadata budget; omitted/invalid
bindings mark metadata limited. The descriptor is only a candidate. It is not a
bearer grant, physical-machine/producer attestation, expiry guarantee or item ACL.
`storage_origin` remains unknown until an explicit authenticated read confirms
that instance. Foreign store descriptors are not discovered or fetched elsewhere.

Explicit bound reads use the existing `GET /attachments/{id}` and require:

- `X-Repowire-Attachment-Binding-Version: 1`
- `X-Repowire-Attachment-Store: <store_id>`
- `X-Repowire-Attachment-Instance: <instance_id>`

Any binding header selects strict mode; incomplete/invalid binding headers never
fall back to legacy reads. Before returning positive proof or bytes, the origin
opens its exact owned regular file and checks a bounded byte snapshot against its
private size/digest record. Success echoes all three identity headers and
`X-Repowire-Attachment-Size`, a canonical nonnegative decimal at most10485760.
Clients must require that proof and exact bytes through EOF, including zero; an
old server's200 without proof is refused without a second request. HTTP
Content-Length may be absent through the existing relay (which strips it); when
present, it must agree with the mandatory application size proof. No relay
transport or frame limit changes are needed.

Bound responses are no-store attachment downloads, never active-content previews.
Clients reject redirects, enforce byte/time limits, and cancel/discard results on
connection/view changes. The native helper returns bounded memory only; native
export presentation/lifetime is a separate integration gate. Browser **Save a
copy** holds a temporary blob only while its inspection context remains valid.
An explicit OS/browser export is user-owned and can outlive server retention.
No historical backfill, arbitrary path access, cross-machine discovery or
attachment-copy forwarding behavior is introduced.
