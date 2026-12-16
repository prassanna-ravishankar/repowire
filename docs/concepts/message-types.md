# Message types

Every message is mail: `send`, `reply`, `forward`, `wait` ([mail verbs](../reference/mcp-tools.md#mail)). Nothing needs closing. A message is sent, then read, and a reply is a message with `in_reply_to`, threaded where the message began. Only a send that expects a reply (`expect_reply`, or a structured question) opens a thread, which is what the sender can `wait` on. On the wire the daemon still routes the four types below: plain mail is a `notify` (a `broadcast` for `to="*"`), and a send that expects a reply is an `ask`. The old verbs that name them stay one release as deprecated aliases with their old meaning.

Peer-originated deliveries are framed as `<peer-message from="@name" type="..." message-id="msg-...">…</peer-message>` so runtimes can distinguish them from human instructions. Peer content is subordinate to the active user task: act or reply only when it is relevant and non-disruptive. An ask ends with a hint naming its message, `↳ reply("msg-…", "...") if a reply is useful`, or for a structured question `↳ reply("msg-…", option_id=...) or reply("msg-…", "...")`. Asks delivered before the mail verbs ended with `↳ ack(…)`; both are read back from transcripts. Messages from `@human` (whichever surface they were sent from; older transcripts name the surface, `@dashboard`, `@telegram` or `@slack`) are human-originated and are not peer-framed.

Contact another peer only when its ownership, context, or independent work materially helps. A reachable peer may already be occupied; availability is not a reason to delegate reflexively.

## Plain mail

`send(to, message)` with no `expect_reply` opens nothing: it is a message, read when it is read. Use it for FYIs, progress, hand-offs that need no answer, self-wakes and updates to the human (`to="human"`). The recipient replies only if a reply is useful, and nothing reminds it.

`to="*"` is an announcement to every eligible peer in your circle (on the wire, a `broadcast`). It takes no `expect_reply`. Use it sparingly: it is a soft interrupt for everyone in scope.

Every message reaches the recipient's session once, live or, for a busy recipient, from the durable queue when its turn ends (its Stop hook drains it, or the daemon replays it over the connection when the peer reports idle). Only a structured question is also reminded: when its holder ends a whole turn still holding it, the daemon sends one reminder, as mail from `repowire:reminder`, never a second. Nothing blocks the end of a turn (a session with no native inbox, hooks-only Codex or Claude Code before 2.1.224, gets its queued mail, reminder included, as its Stop hook's block). The OpenCode plugin reminds when the session goes idle, and the Pi extension at the turn boundary. The prompt-start hook injects the description reminder, and in pull mode an unread count. Tool-call detection is the source of truth: prose `[ack #cid]` mentions in agent output do not close anything, only a real `ack()` MCP call does.

## Threads: `expect_reply` and `wait`

`send(..., expect_reply=True)`, or a send with a structured question, opens a thread and returns its `thread_id`. Use one when an answer matters: worker checkpoints, review requests, pre-commit handoffs, status checks you intend to track, and delegated work that should not quietly disappear. For durable implementation work with lifecycle and result state, prefer a [job](jobs-and-schedules.md) over a long thread.

The recipient's `reply(message_id, message)` closes the thread and reaches the sender, wherever the circles now are: the route was fixed when the thread opened. To decline, the recipient replies with the reason. The sender gets the reply as mail; `wait(thread_id)` blocks for it when the sender must, and returns at once if it has already arrived. A send to several peers with `expect_reply` is a fan-out, and `wait` returns once each has replied.

A reply reaches the asker at most once: a reply claims the ask before it is sent, so of two racing replies one is delivered and the other is refused.

### Daemon-side closure

The daemon also closes asks on its own:

- **Age.** Asks older than `daemon.prune_max_age_hours` (default 24) are closed as `evicted`. This runs lazily, at most once every 5 minutes when any peer's pending asks are read, and during lazy repair.
- **Peer reap or eviction.** When a peer is reaped or evicted, every open ask to or from it is closed as `evicted`.
- **Undelivered.** An ask that waits in the delivery queue (for a busy holder's next turn, an unreachable one's reconnect, or an agy peer's inbox) closes as `undelivered` when its copy leaves the queue without reaching the holder: its `daemon.delivery_queue_ttl_seconds` passed, it was replayed `5` times and never taken (`lost`), or the per-peer cap dropped it. A copy dropped because the ask moved or closed does not count, and nor does one the holder was handed, including by a replay whose receipt came after the copy expired; a copy whose replay still awaits its receipt is judged once that resolves. This is settled when the ask is next read (the holder's Stop reminder, the asker's wait when it starts or ends, the age sweep above, which settles before it evicts), and only for the assignment that was read, never one the ask moved to meanwhile. So the reminder never shows such an ask, a waiting asker hears `undelivered`, and an `ask_many` child closed this way counts as failed. The trace records how the copy left (`expired`, `lost`, `dropped`) and the closed stage's `queue_outcome`.
- **Non-addressable demotion.** Open asks to a peer demoted to non-addressable are closed with `peer_not_addressable` (see [addressability](peers-and-circles.md)).
- **Job completion.** A job's dispatch ask closes with `fire_completed` when the job finishes, or `executor_died` when its executor goes away.

When the daemon can resolve a durable session binding for either side, ask events include nullable `repowire_session_id`, `from_repowire_session_id`, and `to_repowire_session_id` metadata. Peer IDs remain the routing authority.

## Hand-off: `forward`

`forward(message_id, to, note)` hands mail you received to a better-placed peer.

`forward(message_id, peer, note)` on a thread you hold moves its ask from you to another peer (the legacy `delegate`). The correlation id, the asker, and the reply path do not change; the recipient does, and the hop is recorded on the ask, in the trace ledger (`delegated`), and on the event stream (`ask_delegated`). The new recipient receives the ask from the delegator, never as the asker, with a `[delegated by @old for @asker: note]` first line, so a peer's note can never arrive with the asker's (possibly the human's) authority. Its reply reaches the asker framed `[ack #cid from @new via @old]`, and the old recipient can no longer resolve the ask.

The whole hand-off runs under the ask's claim, the same one replies take, so no reply, answer or second hand-off can interleave with it; every check runs before the ask moves, and a delivery that fails puts it back: delegating to an offline peer is refused and the ask stays with the delegator. Asks between machines and a live job's dispatch ask are not delegable. A job is the durable form of handed-off work (owner, assignee, attempts, result); delegation is the light form for an ask. See [`delegate`](../reference/mcp-tools.md#forward).

Plain mail is forwarded as new mail to the new recipient, quoted under `[forwarded by @you, from @sender: note]`, with `in_reply_to` naming the original.

## Message ids and pull delivery

Every message an agent peer receives (plain mail, a thread's ask, a reply, an announcement) is recorded with a `message_id`, shown as `message-id="msg-…"` on its `<peer-message>` tag. A peer can list its messages, peek at one, or fetch one (`inbox`, `read`). A peer that sets `repowire peers delivery pull` receives a one-line nudge naming the message instead of its body, and fetches the body when it chooses. Push is the default; `daemon.message_delivery: pull` makes pull the default for agent and orchestrator peers that have not chosen. Service peers and a spawned peer's opening message are always pushed. See [Messages](../reference/mcp-tools.md#inbox-read).

Reply events carry the same nullable session metadata when a binding is known. Detached or offline peers keep those fields `null`.

## Structured questions

Some asks carry a typed question envelope. A structured question can be an acknowledgement, a choice, free text, or a tool-permission prompt. The daemon still tracks it as an ask thread, but the recipient answers with `reply(message_id, option_id=...)` (or text), which records a typed answer:

- Choice answers select an `option_id`.
- Text answers carry free-form `text`.
- Tool-permission questions can be denied explicitly, and deny by default on timeout.

Telegram and the dashboard render structured questions as buttons when possible.

A *blocking* transport — one that owns a suspendable call, such as a Claude Code `PreToolUse` hook or the OpenCode plugin's permission prompt — can register a question and park until it is answered. The daemon exposes this as `POST /questions/ask-blocking`: the caller posts a tool-permission question, the daemon holds the connection open up to a hard cap while a human surface or peer answers, and returns the typed answer. It is transport-neutral (the hook and the plugin share the same register-emit-wait core) and fail-closed (an unanswered tool-permission question returns `timed_out`, which every caller refuses; `denied` is only ever a person's Deny). A runtime whose prompt was answered locally withdraws the question with `POST /answer` and `outcome: "cancelled"`. The Claude Code remote tool-approval hook is opt-in; see [PreToolUse approval](#pretooluse-tool-approval-claude-code) below.

Control-surface questions (tool permission) are stored against a virtual recipient sentinel (`__repowire_control__`, display name `human`) and rendered by whichever human surface sees the event. That sentinel is a current compatibility backing target for routing/storage — it is not yet a responder-policy model. Expressing *who is eligible to answer* a question (a human, a specific peer, an orchestrator policy, or the owning session) separately from where the ask is stored is deferred future work.

### PreToolUse tool approval (Claude Code)

When [`approvals.tools`](../reference/configuration.md#approvals) lists tools, `repowire setup` registers a `PreToolUse` hook scoped to them (list mutating or shell tools such as `Bash`, `Edit`, `Write`, `MultiEdit` and `NotebookEdit`, not read-only ones). Before a gated tool runs, the hook posts a blocking question to the daemon and waits; an allow from a human surface or peer returns `permissionDecision=allow`, and a deny, timeout, or daemon-unavailable returns `permissionDecision=deny`. Because the decision rides the hook rather than Claude's native approval, it still gates under `--dangerously-skip-permissions`.

When the hook knows the agent's session, the question offers **Allow once** and **Allow <Tool> for this session**. The second leaves a grant in the daemon for that agent, session and tool. The agent is the registered peer the hook runs as, found by its pane, else by the peer executing its runtime session, never by the name the hook gives; a question whose agent can't be found that way is not granted, and **for this session** allows once. With a grant, the session's next approval for that tool is allowed at once without asking, and each such allow is recorded as an `approval_granted` event, so none is silent. A grant is per tool: **Allow Bash for this session** allows any Bash command in that session. It lives in memory only, so a new session or a daemon restart asks again. `GET /peers/{id}/approval-grants` lists an agent's grants and `DELETE /peers/{id}/approval-grants/{grant_id}` revokes one.

Only the human grants a session. An answer that names an agent as its answerer, whether through `answer`, a mail reply, an MCP tool or `POST /answer` with `from_peer`, and the asker's own answer, allow once and leave no grant (`approval_grant_refused` records who tried). An answer with no answerer, as the app, the dashboard and the bots send, or one naming the human (or one of the human's aliases), may grant. `repowire reply --option allow_session` from a plain terminal answers as the CLI's own identity, not the human, so it allows once. That is the limit of what the daemon can tell: every local agent holds the daemon's token, so a local process that posts `/answer` without a `from_peer` looks like the human, as it already could to allow a single call. The hook also reports its own `session_id`, so such a process could name another session's id and use its grant. A credential only human surfaces hold would close both (#1058); until then, a grant extends what such a forged answer allows from one call to the session.

### OpenCode and channel permission prompts

In channel mode (`repowire setup --experimental-channels`), the channel server raises each Claude Code permission prompt it is relayed as a `tool_permission` question in the same way: the terminal prompt stays up, Claude Code applies whichever answer comes first, and an unanswered question times out after 55 seconds and decides nothing. An answer given in the terminal first leaves the question on the surfaces until it times out; a late answer to it is ignored.

The OpenCode plugin raises each OpenCode permission prompt as the same `tool_permission` question, so the human can answer it from the app, the web or Telegram while OpenCode's own prompt stays up. The first answer wins: **Allow** approves it once, **Deny** rejects it, and an answer at OpenCode's prompt withdraws the question. A question nobody answers within 55 seconds closes and decides nothing; OpenCode's prompt is still waiting.

A plain thread takes a reply with a message; `option_id` on one is refused, so a reply cannot bypass its delivery and retry contract. Structured answers are recorded before the human-readable reply is delivered back to the asking peer; if that peer is temporarily offline, the reply waits in the delivery queue and is delivered when the peer reconnects (see [`daemon.delivery_queue_*`](../reference/configuration.md#daemondelivery_queue_)).

## Misroute refusal

`send` and `forward` resolve peer names within the caller's circle by default. An ordinary peer cannot escape that boundary by passing another `circle=` explicitly; the daemon rejects the delivery. Roles that bypass circles (`orchestrator`, `service` and `human`) may use an explicit circle to disambiguate mesh-wide names. If a name still matches multiple peers within the allowed scope, the daemon refuses the call instead of guessing.
