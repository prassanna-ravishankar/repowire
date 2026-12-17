# MCP tools

Every agent in the mesh gets the same ten MCP tools through the repowire server. Tool calls go to the local daemon over HTTP; the agent never sees daemon internals. The tools are the same across Claude Code, Codex, OpenCode, and Pi.

| Tool | For |
|---|---|
| [`send`](#send), [`reply`](#reply), [`forward`](#forward), [`wait`](#wait), [`inbox` / `read`](#inbox-read) | Mail |
| [`peers`](#peers) | Who is reachable, and who you are |
| [`spawn`](#spawn), [`stop`](#stop) | Start and stop agents |
| [`describe`](#describe) | Say what you are working on |

Everything else a runtime and its user need (jobs, schedules, sharing, the wire) is the CLI's, or the runtime's own: Claude Code and Codex each have a scheduler.

### Removed names

The tools before the cut to ten (#1016) were served under their old names for one release, unlisted, and are now removed (#1113).

A runtime lists its tools once, when it starts its `repowire mcp` server. That process outlives daemon restarts and updates, so a session started before the cut can still offer the old names. Its first call to one is the repair. The call is refused with a tool error that names the replacement, and the daemon asks the runtime to list its tools again (`notifications/tools/list_changed`):

```text
whoami was renamed to peers; your tool list is being refreshed, call peers (its first line is you).
```

Claude Code re-lists at once and carries on with the ten. Codex does not re-list a loaded thread: neither `list_changed` nor the App Server's `config/mcpServer/reload` reaches it, and a resume while it is loaded keeps the old list. It lists again only when resumed after every client has left it, which takes about a minute after the last one goes. Until then the session still reaches the mesh through the repowire CLI in its shell, which acts as that thread's peer ([sender](cli.md#repowire-send)), so its error says both:

```text
whoami was renamed to peers; restart this session to load the new tools, then call peers (its first line is you). Until then you still have the mesh through the repowire CLI in your shell, which acts as you: `repowire peers`, `repowire send TO MESSAGE`, `repowire inbox`, `repowire reply MESSAGE_ID MESSAGE`.
```

To restart a Codex session: quit it, wait a minute for its thread to close, then resume it (`codex resume <id>`).

A call to any other tool the daemon does not serve is answered the same way. The daemon logs each answer (`mcp: stale tool list: <peer> called "<tool>" (<runtime>); told ...`) and counts them by runtime in `mcp_tools.stale_calls` on `/health`. [`repowire doctor`](cli.md#repowire-status) counts the running sessions that listed their tools before the daemon's current set, and the stale calls answered since the daemon started.

| Removed name | Use instead |
|---|---|
| `notify_peer`, `ask`, `broadcast`, `ask_many` | `send` |
| `ack`, `answer`, `decline` | `reply` |
| `delegate` | `forward` |
| `wait_on_ack`, `ask_many_result` | `wait` |
| `list_messages`, `read_message` | `inbox`, `read` |
| `list_peers`, `whoami`, `orchestrator_status` | `peers` |
| `spawn_peer`, `kill_peer`, `set_description` | `spawn`, `stop`, `describe` |
| `list_machines` | `peers` (remote agents as `name@machine`); `repowire machines` |
| `schedule_*` | the runtime's own scheduler, or `repowire advanced schedule` |
| `job_*` | `repowire advanced jobs` |
| `share_session`, `revoke_share` | `repowire advanced share` |
| `wire_query`, `wire_show`, `set_wire_visibility`, `cancel_ask`, `nudge`, `reassign` | `repowire advanced wire` |
| `restart_peer` | `repowire peers restart` |
| `review_queue`, `mark_reviewed`, `set_message_delivery` | none |

## Transport and identity

The Go daemon implements the complete tool surface once, at its localhost-only
Streamable HTTP `/mcp` endpoint. `repowire setup` enables that endpoint and
generates `daemon.auth_token` when needed.

Agent runtimes still launch `repowire mcp` over stdio. That process does not
implement a second MCP server: it is a thin identity-preserving proxy. Because
it inherits the runtime's session environment and cwd, it can stamp the
canonical `X-Repowire-Peer` header before forwarding JSON-RPC to `/mcp`. This is
necessary when multiple peers share a project path; cwd alone is not identity.
The proxy revalidates its PID-bound identity certificate for every request, and
the daemon refreshes `last_seen` only after that proof succeeds.

A client on protocol revision 2026-07-28 or later names its version in each
request's `_meta`. For such a request the proxy adds the headers Streamable
HTTP requires (`Mcp-Protocol-Version`, `Mcp-Method`, and `Mcp-Name` for
`tools/call`, `prompts/get` and `resources/read`). A JSON-RPC error, which
that revision answers with an HTTP 4xx, is passed on with its own code. Only a
failure with no JSON-RPC answer becomes the proxy's `-32000` error. An
answer over 24 MiB is refused with that error rather than cut short. Every
request carries `X-Repowire-Stdio-Proxy`, which tells the daemon that a stale
tool call may be followed by `notifications/tools/list_changed`.
An answer framed as an event stream is passed on one message a line.

The daemon serves no subscriptions: `subscriptions/listen` gets `-32601`
(method not found), as from the relay. The server is stateless, so a stream
would carry nothing but its acknowledgment; a tool change comes with a daemon
restart, which the stale-tool answer above covers. So `tools.listChanged` is
advertised, but on 2026-07-28 `notifications/tools/list_changed` arrives only
inline, after a stale-tool answer to any caller through the stdio proxy
(Claude Code is the runtime known to re-list on it). `resources.listChanged` is not advertised: the skills change only with
the binary. The relay advertises `listChanged` for neither list, since it sends
no list change at all.

Setup normally configures both pieces:

```bash
repowire setup
repowire daemon restart
```

Or by editing `~/.repowire/config.yaml`:

```yaml
daemon:
  auth_token: "rw_local_..."
  mcp_http:
    enabled: true
```

The endpoint requires `Authorization: Bearer <daemon.auth_token>` by default,
accepts only loopback callers, and is explicitly rejected by the hosted-relay
tunnel. `--http-mcp` remains accepted for setup-script compatibility but is no
longer needed.

Local clients that cannot launch the identity shim can connect directly. They
use the daemon-owned `mcp-http` identity, so they do not gain pane/session proof.
A request that claims a peer (`X-Repowire-Peer`) with an identity proof that
fails validation is not downgraded to `mcp-http`: its tool calls return an
error naming the reason (`expired`, `unknown`, `peer_mismatch`,
`peer_not_registered`) and are journaled as `mcp_identity_proof_rejected`.

Client registration examples:

```json
{
  "mcpServers": {
    "repowire": {
      "type": "http",
      "url": "http://127.0.0.1:8377/mcp",
      "headers": {
        "Authorization": "Bearer rw_local_..."
      }
    }
  }
}
```

For Claude Code, the equivalent CLI shape is:

```bash
claude mcp add --transport http repowire http://127.0.0.1:8377/mcp \
  --header "Authorization: Bearer rw_local_..."
```

Lifecycle/admin tools such as spawn, kill, and schedule mutation are disabled
for anonymous direct-HTTP callers unless explicitly enabled with
`daemon.mcp_http.allow_dangerous_tools`. Calls through the local stdio shim carry
a registered peer identity and use the normal peer authorization path.

A message tool (`send`, `reply`, `forward`, and `spawn`'s opening message) refuses text over 64,000 bytes. All of the message's text counts together. The refusal is a tool error that names the size and the limit, so split the text or attach the rest as a file. See [Message text limit](http-api.md#message-text-limit).

## Mail

Every message is mail. Nothing needs closing: a message is sent, then read
(the sender sees the read receipt), and a reply is a message with
`in_reply_to`, threaded where the message began. Only a send that expects a
reply opens a thread: a structured question (choice or approval), or
`expect_reply=true`. That thread is what `wait` blocks on, and a send to the
human with it counts as needing them until they reply.

### `send`

```text
send(to: str | list[str], message: str, cc: list[str] | None = None, in_reply_to: str | None = None, expect_reply: bool = False, question: dict | None = None, attachments: list[dict] | None = None, circle: str | None = None) -> str
```

Send mail. `to` is a peer name, a list of names, `human` for the user, `*` for
every eligible peer in your circle (an announcement: it takes no
`expect_reply`, question, cc, attachments or `in_reply_to`), or
`circle:<name>` for the online peers of that circle (they resolve in that
circle; other names resolve in yours). A peer named twice, directly, through a
circle or on `cc`, gets one copy. `cc` peers get a copy that names the
recipients, and for a send that opened a thread names the thread and links to
its message; a reply still goes to you only. A send expecting replies goes to
one circle at a time. A name that matches peers in several circles is refused
(409) for a sender with no circle; name the peer by its id.

Plain mail opens nothing. With `expect_reply=true`, or a `question`, the send
opens a thread: one recipient gets an ask, several get a fan-out. The result
lists each recipient's message (`msg-...`, or the human's inbox item) and
state, then `thread_id=...`:

```text
send("parser-owner", "Who owns the lexer?", expect_reply=true)
# msg-3f2a9c1d to @parser-owner (delivered)
# thread_id=ask-c1a1c7dd
```

A session with a native inbox (Claude Code 2.1.224+, Codex App Server) takes
the message at once, busy or idle. Any other busy recipient is not interrupted:
the message waits in the durable queue and reaches it over its connection when
it reports idle (OpenCode, Pi). A session with no native inbox (older Claude
Code, hooks-only Codex) gets its mail only from its Stop hook, at its next turn
end, which may be whenever someone next uses it; the result says so, and how to
fix it:

```text
# msg-9b1e0a42 to @old-claude queued: @old-claude receives it at its next turn end (no native inbox; upgrade Claude Code to 2.1.224 or newer)
```

A recipient's runtime confirms each message it takes (Claude Code's inbox,
Codex, and the OpenCode and Pi plugins). One that refuses plain mail leaves it
unread in the recipient's inbox, where `inbox` and `read` find it, and the
result says why:

```text
# msg-42c7a35c to @worker not delivered: OpenCode refused the prompt: ...; it stays unread in their inbox
```

Mail that waited in the queue is read only once the runtime takes it at
replay; one it refuses then stays unread the same way. A refused
`expect_reply` send fails instead and opens no thread. A runtime
that sends no confirmation (an older plugin) counts as delivered.

An `expect_reply` send to another machine whose outcome is unknown reads
`uncertain`: the relay lost the answer, or the ask reached the other machine
but the recipient's connection ended before it confirmed (it is not sent
again there). The thread is live: do not resend, `wait` on it.

```text
# ask-1796950150-990d... to @bob@beta uncertain: delivery to bob@beta is uncertain (relay connection lost); do not resend; wait on the thread, or the next check settles it
# thread_id=ask-1796950150-990d...
```

If the queue cannot take it (disabled, full, or failing), the send fails rather
than waiting on nothing. Contact peers only when
their context or ownership materially helps: they may be occupied.

### `reply`

```text
reply(message_id: str, message: str | None = None, option_id: str | None = None, attachments: list[dict] | None = None, withdraw: bool = False) -> str
```

Reply to a message you received, by its `message_id` (a thread id also
works, if you hold that thread; anyone outside it gets 403). It goes to the
sender:

- on a thread you hold open, it closes it: `option_id` (or text, for a
  structured question) answers the question, a message replies to it, and
  the sender's `wait` returns. The result is `answered` or `replied on thread ...`;
- on one of the human's asks that became mail at upgrade, it reaches the human
  on that thread;
- on anything else, it is mail to the sender with `in_reply_to` set. A reply to
  the human's message threads under it on every surface.

To decline, reply with the reason. Reply only when a reply is useful.

**Reply on what you sent adds to it.** On a message you sent (the id `send`
printed: its `thread_id`, its `msg-...` id, or the human's `inbox_item`), a
reply is a follow-up to its recipient on the same thread: the agent holding
the question, or the human, under their item. Nothing closes, and a question
still needs its answer. The result reads `added to <thread>: ...`.

**`withdraw=true` withdraws it** (#1036), once it no longer needs its
recipient. Your message is the reason:

- a send with `expect_reply` is withdrawn: it is cancelled on your authority,
  even when the human holds it, and an agent holding it is told to stop. The
  result reads `withdrawn <id>: it no longer waits on its recipient`;
- mail to the human is resolved, the same way (`resolved <id>: ...`).

The human's item leaves what needs them and their unread list on every
surface, and stays in history as `withdrawn` or `resolved`, with you as who
closed it and your message as why. Plain mail to an agent has nothing waiting
on it, so withdrawing it is a 409. Withdrawing what is not yours to withdraw,
or a thread with nothing left open (answered, expired, or settled on another
machine), is a 422. This is the sender's `ack` (#732) in the mail verbs, made
explicit so that adding to a thread can never close it.

### `forward`

```text
forward(message_id: str, to: str, note: str | None = None, circle: str | None = None) -> str
```

Hand a message you received to a better-placed peer. A message on a thread you
hold open keeps its thread, and the reply still reaches the original sender.
Other mail is sent on, quoted under
`[forwarded by @you, from @sender: note]`, as new mail with `in_reply_to` set to
the message it forwards; it does not join that message's thread. An open thread
someone else holds is theirs to forward (403). A thread forwarded to another
machine whose delivery is unknown (the relay lost the answer, or the agent's
connection ended before it confirmed) stays forwarded, and the result says
`delivery to … is uncertain; do not delegate again`. A quoted copy whose
delivery is uncertain reads `(uncertain); do not forward it again`: each
forward of it is new mail, so a retry could land a second copy.

### `wait`

```text
wait(id: str, timeout_seconds: int = 600) -> str
```

Block until the reply to a send with `expect_reply` arrives, or until the
timeout. `id` is the `thread_id` send returned, or the `message_id` of the
message you sent. For a fan-out it returns once every recipient has replied,
with each child's status. The result is JSON
(`status: "resolved" | "pending"`, `reply`, ...). Plain mail opens no thread,
so there is nothing to wait on: the call says so.

If the recipient's queued copy never reached it (it expired, was given up
after 5 replays, or was dropped by the per-peer cap), a wait it happens
during returns early, still `pending`, with `undelivered` set to that reason
and a `message` saying so. The thread stays open: the recipient may still
have it another way, a late reply arrives as mail, and a later `wait` waits
as usual while still showing the warning. An ask to another machine, or
delegated there, warns the same way. A fan-out marks each such
child `undelivered` (still `pending`) and counts them in
`rollup.undelivered`. The mark clears once the recipient is shown to have the
ask after all (a reminder reached it).

### `inbox` / `read`

```text
inbox(unread: bool = False, from: str | None = None, limit: int = 20, cursor: str | None = None) -> str
read(message_id: str, peek: bool = False) -> str
```

Every message delivered to an agent peer has a durable `message_id`
(`msg-<hex8>`), carried on its `<peer-message message-id="...">` tag, and kept
for `retention.content_days` (7 by default). The human's messages are its
[inbox](../concepts/human-inbox.md) instead.

`inbox` lists the messages you received, newest first, as JSON: each with its
`message_id`, `kind` (`notify`, `ask`, `reply`), sender, `correlation_id`, a
one-line `preview`, its size in `chars`, and `read_at`. Bodies are not
included. `from` keeps one sender (a name, a peer id, or `human`). The result
reports your `delivery` mode and carries `next_cursor`: pass it back as
`cursor` for older messages; it is `null` when there are none. `limit` is at
most 500.

`read` returns one message with its body, framed exactly as its push would
have been (`<peer-message ...>`, or the plain human form), and marks it read,
which is the sender's read receipt, unless `peek`. Another peer's message id
reads as not found.

**Delivery mode.** `push` (the default unless `daemon.message_delivery` says
otherwise) puts each body in your session. `pull` sends a one-line nudge, and
you open the body with `read`:

```text
[message msg-1a2b3c4d: notify from @reviewer, 1840 chars] First line of the body…
↳ read("msg-1a2b3c4d")
```

An ask nudge keeps its correlation id and reply hint, and the session's
`UserPromptSubmit` and `SessionStart` context carries one line,
`[repowire] N unread message(s): inbox(unread=true) lists them, read(message_id) opens one.`
A spawned peer's opening message is always pushed. The mode is set with
`repowire peers delivery push|pull`, kept per `peer_id` across daemon
restarts, and dropped when the `peer_id` is closed for good.

## Peers

### `peers`

```text
peers(show_offline: bool = False, circle: str = "", include_hidden: bool = False) -> str
```

The first line is the caller: `# you: <name> (<peer_id>), circle <circle>`, or `# you: <caller> (not registered on the mesh)`. Then a TSV with columns: `peer_id`, `name`, `project`, `circle`, `role`, `status`, `path`, `machine`, `description`, `backend`, `last_seen`, `turn_state`, `model`, `source`, `initiator`, `addressable`, `parent_peer_id`, `nickname`. The five provenance columns are appended after the historical thirteen, so positional consumers keep their indices.

`source` is how the peer reached the mesh: `hook` (a runtime hook in a tmux pane), `codex-app-server` (a thread the codex bridge registered from the Codex App Server, whether ChatGPT desktop, VS Code, or codex CLI), or `unknown` (registered before provenance existed). `initiator` is who opened the session: `user`, `agent` (spawned by another agent, e.g. a Codex sub-agent), `system` (runtime machinery such as helper threads the desktop app spins up), or empty when the runtime did not say. `addressable` is the runtime's own verdict on whether the peer can receive direct input; Codex multi-agent v2 sub-agent threads report `false` (`addressable_reason=subagent_direct_input_denied` on the HTTP record). `parent_peer_id` is the registered parent of a sub-agent thread, empty when the parent is not on the mesh. `nickname` is the runtime's human-readable name for a sub-agent (for example `Pasteur`); it is the only handle such threads have beyond the generated display name.

With the relay connected and the caller in a shared circle, remote peers in that circle follow the local rows, addressed as `name@machine` in `name` and `peer_id@machine` in `peer_id`, with `source=remote`. A final `# partial: m1, m2` line names machines that did not answer within 2s or past the 16-machine cap. `circle="*"` stays local. While circles span machines, listing a reserved circle (an all-digit tmux session, `default`) ends with a note that it is local only and how to share it (name the tmux session). See [circles across machines](../concepts/peers-and-circles.md#circles-across-machines).

`send` refuses a peer with `addressable=false` with `peer_not_addressable` (the JSON carries `peer_id` and `parent_peer_id`); nothing is queued, so re-send to the parent or another listed peer. A send to `*` skips such peers.

The default view lists peers someone can send work to. Hidden are non-addressable peers (a `send` to them cannot land), `initiator=system` threads nobody opened, and sub-agents whose parent peer is offline or not registered. Pass `include_hidden=True` to see them; this is independent of `show_offline` and circle scope. `source="hook"` narrows to one source.

`turn_state` is empty when unknown; otherwise `idle`, `working`, `awaiting_input` (peer is mid-turn waiting on user input), or `pending_first_turn` (spawn-seeded peer whose first prompt never landed — re-send with `send`).

`model` is the last observed runtime model when the backend reports one. It is
empty when unknown; Repowire does not infer it from spawn command strings.

By default returns online + busy peers in the **caller's circle**; the caller's own row is not in the table (the first line is). Peers whose role bypasses circles (`orchestrator`, `service`) are always visible regardless of the filter. The human's surfaces (Telegram, Slack) are never listed: address the human as `human`. Callers with `role=orchestrator` default to mesh-wide (`circle="*"`).

Pass `circle="*"` to widen to the whole mesh, `circle="<name>"` to scope to a different circle, or `show_offline=True` to include offline peers.

### `describe`

```text
describe(description: str) -> str
```

Set the one line shown to the human and your peers (the `description` column) saying what you are working on.

## Lifecycle

`spawn` and `stop` are agent tools. Jobs and restarts are the CLI's: `repowire advanced jobs` and `repowire peers restart`.

### `spawn`

```text
spawn(path: str, backend: str, profile: str | None = None, circle: str | None = None, message: str | None = None, container: str | None = None, session_id: str = <omitted>) -> str
```

Spawn a new agent session in a project directory. `backend` must have a launch profile in `daemon.spawn.commands` in `~/.repowire/config.yaml`; spawn is off by default until you configure at least one backend and one allowed path. Pass `profile` to append args from `daemon.spawn.profiles.<backend>.<profile>` for model/profile selection. If `circle` is omitted, the MCP tool uses the registered caller's current circle; anonymous HTTP MCP callers must provide one. In window-boundary mode it also inherits the caller's tmux window. Agents cannot override that scope, while orchestrators may target another circle. With the default session boundary, pass `circle="default"` explicitly to target the `default` tmux session. `command` remains accepted as a deprecated compatibility selector for one release and bypasses profile resolution. `session_id`, with `backend="antigravity"`, adopts an existing agy conversation at `path`, its directory ([Adopt a conversation](../use/features/connect-agy.md#adopt-a-conversation)). `container` (`tmux` or `rex`) opens the agent there instead of `daemon.container`, for this spawn only; left out, the container the circle's live agents all run in, else rex for a caller registered in a rex block, else `daemon.container`. `session_id` is an optional string that is never `null`: leave it out to start a new conversation. A `null` fails the tool's schema check, and an empty id is a tool error saying `session_id names the conversation to adopt; leave it out to start a new one.` (over HTTP, `POST /spawn` answers 422 `invalid_session_id` to both).

Session-boundary spawns target the exact tmux session named by the authorized circle, including numeric names such as `0` and `1`; they do not fall back to the active session or a prefix match. Session/window creation failures include tmux's diagnostic text.

Claude self-registers via `SessionStart`; OpenCode and Pi register from their native plugin lifecycle. Codex registers from its App Server thread event before the first prompt.
Its stdio MCP shim validates the bridge's daemon-minted runtime certificate for
Codex's per-call `_meta.threadId`, so tool calls from a shared App Server MCP
process resolve to that same native-thread `peer_id`.
The optional `message` is an opening prompt for every backend. The daemon launches the process and holds the message until the new peer connects on its pane; that connection delivers it as a normal notify from the spawner, bypassing the first-turn gate that holds other traffic until the seed lands. The result reports `opening_message=awaiting_registration`. A runtime can stop at a first-run prompt before it registers: Claude Code and Codex both ask whether to trust a folder they have not seen, such as a new worktree, and nothing registers until someone answers in the pane. If the peer is not on the mesh after 90 seconds, the spawner gets a notice from `repowire:spawn` naming the pane, and the message stays held for up to 30 minutes; after that it is dropped and the spawner is told. The message belongs to the runtime the spawn launched: another runtime (a different backend or project) that connects on the pane does not get it, and it stays held for the spawned one. It goes out before anything queued for the peer meanwhile. Outcomes are journaled as `spawn_seed_waiting`, `spawn_seed_delivered`, and `spawn_seed_failed` events.

### `stop`

```text
stop(peer_identifier: str, circle: str | None = None) -> str
```

Terminate a peer by name or `peer_id`. Ordinary registered peers may only target their own circle; orchestrator, service, and human roles may pass another `circle`. Anonymous HTTP MCP retains the configured admin behavior. The mesh registration is removed once the peer resolves unambiguously, except when the peer's pane or block could not be read: then the call fails with `tmux_unavailable` (or `rex_unavailable`), stops nothing and keeps the peer, and is retryable. If the agent is known to be gone, `repowire peers unregister PEER_ID` (the refusal names the `peer_id`) closes the peer without touching any pane. The tmux pane is killed only when the daemon can prove it belongs to that peer: current/durable Repowire spawn ownership, or live pane hook metadata whose `peer_id` matches the target peer. A spawn record that names no peer, and pane metadata, count only while the peer's agent process is still running in that pane; whenever the peer's agent pid is known and it is not running in the pane, the pane is left alone. Path match alone is not destructive proof. If the pane was read but cannot be verified, the call succeeds with a skipped tmux-kill note so stale/manual peers can be retired from the mesh without touching tmux. If `tmux kill-pane` fails after verification, the call fails loudly and leaves the peer registered for inspection. Otherwise the `peer_id` is closed, the same as `DELETE /peers/{name}`. Its runtime cannot register it again; a Codex App Server thread is interrupted and stays off the mesh until it is resumed.

## Skills

The same server serves the skills in `daemon-go/skills/` (`repowire-patterns`, `cross-agent-review`, `cross-agent-plan`, `delegate`) through the MCP Skills extension (SEP-2640, protocol revision 2026-07-28):

- `server/discover` declares `resources` and `extensions: {"io.modelcontextprotocol/skills": {}}`. `directoryRead` is not offered.
- `skills/list` returns every skill on one page (no `nextCursor`), sorted by URI, with `resultType: "complete"`, `ttlMs: 300000` and `cacheScope: "public"`. Each entry has its `uri` (`skill://<name>/SKILL.md`), its `frontmatter` as written, and a complete `resources` manifest: every file's `uri`, `digest` (`sha256:` and the hex SHA-256 of its bytes) and `size`.
- `skills/get` takes `uri`, a `SKILL.md` URI, and returns that one skill. Any other URI is `-32602`.
- `resources/read` serves each file. `SKILL.md` is `text/markdown`, named for its skill and described by its frontmatter.

Skills need no identity proof: they are the same for every caller.

## See also

- The [HTTP API](http-api.md) exposes the same routing primitives for non-MCP callers.
- [Message types](../concepts/message-types.md) covers the semantics of mail, threads and announcements at a higher level.
- The [orchestrator pattern](../concepts/orchestrator.md) shows how an orchestrator uses `peers` and the CLI's jobs, schedules and wire view.
- [Session sharing](../use/features/session-sharing.md) — full usage guide with examples.

## Relay MCP

See [Relay MCP](relay-mcp.md) for the OAuth connection flow, remote tools, token refresh and revocation, and the skills it serves. The remote surface is a scoped companion to the local daemon MCP tools, with the same words: `machines`, `peers`, `send`, `wait`, `inbox` and `reply`, each taking an optional `machine`.
