# Configuration

Config lives at `~/.repowire/config.yaml`. `repowire setup` creates the file with `0600` permissions.

**A mistyped setting does not stop the daemon.** The daemon runs as a KeepAlive service, so a refused config is a crash loop. A key whose value has the wrong type (`relay.enabled: definitely`, `daemon.spawn.commands: [codex]`) keeps its default, and the daemon logs a startup warning naming it and its line (never its value, which may be a credential). `repowire status --check` prints the same warnings without starting anything. Inside a nested block (`daemon.spawn`, `daemon.mcp_http`, `daemon.orchestrator_recall`, `approvals`) only the mistyped keys are dropped. Blocks that carry credentials (`relay`, `telegram`, `slack`) are read whole or not at all: if any key in one cannot be read, the whole block reverts to its defaults (off), so a key is never sent to a default endpoint. A security control fails closed instead: when `approvals.tools` (or the whole block) cannot be read, the default tools are held for approval. The load still fails for a file that is not valid YAML, a `daemon:` that is not a mapping, and a mistyped `daemon.host`, `daemon.port`, `daemon.auth_token` or `daemon.circle_boundary`, since starting on another address, without the auth token, or with another circle boundary would be worse than not starting. A mistyped `daemon.machine_name` is not fatal: the machine keeps the name it ran as ([below](#daemonmachine_name)). `routing:` has its own recovery rules, [below](#routing).

```yaml
daemon:
  host: "127.0.0.1"
  port: 8377
  auth_token: "rw_local_..."
  circle_boundary: session
  container: tmux       # or rex: where new spawns open
  message_delivery: push
  machine_name: desk   # optional; defaults to the hostname
  delivery_queue_ttl_seconds: 86400
  delivery_queue_max_per_peer: 100
  orchestrator_recall:
    enabled: true
    max_hits: 3
    max_chars: 900
    max_file_chars: 12000
    min_score: 10
    repeat_window_seconds: 21600
  mcp_http:
    enabled: true
    bind: "localhost-only"
    require_auth: true
    allow_unauthenticated_localhost: false
    allow_dangerous_tools: false
  spawn:
    commands:
      claude-code: "claude --dangerously-skip-permissions"
      codex: "codex --dangerously-bypass-approvals-and-sandbox"
      antigravity: "agy --dangerously-skip-permissions" # setup's default; runs `agy acp ...`; plain "agy" asks the human per tool
      opencode: "opencode"
      pi: "pi"
    profiles:
      codex:
        fast:
          args: ["--model", "gpt-5-mini"]
          description: "Lower-latency Codex peer"
        capable:
          args: ["--model", "gpt-5"]
          description: "More capable Codex peer"
    allowed_paths: []
updates:
  check_enabled: false
telegram:
  bot_token: ""
  chat_id: ""
slack:
  bot_token: ""
  app_token: ""
  channel_id: ""
human:
  name: human
  broadcast: false
  surfaces:
    telegram:
      broadcast: false
```

## `wire`

```yaml
wire:
  stuck:
    ignored_turns: 3          # holder turns since assignment with the ask still open
    slow_minutes: 30          # assignment age with no holder turn
    undelivered_minutes: 10   # notify still queued
```

Thresholds for the stuck signals of the orchestrator's wire view ([`repowire advanced wire ls`](cli.md#advanced-wire)). They are checked when a thread is read, never on a timer. A missing or non-positive value keeps its default.

## `retention`

```yaml
retention:
  content_days: 7     # text a peer or the human wrote, and attachment files
  records_days: 180   # who did what, when, and how it ended
```

One policy covers everything the daemon keeps ([state and storage](../operate/state-and-storage.md#retention)). **Content** is authored text: message bodies, replies, delegation notes, transcripts (`chat_turn`, and agy session transcripts once their session has ended), the human inbox's text, and uploaded attachments. After `content_days` it is removed in place (JSON rows gain `"content_expired": true`), or the row or file is deleted when it is nothing but content. **Records** are the metadata rows (traces, events, inbox items, terminal jobs, completed operations, expired runtime certificates other than each peer's newest); they are deleted after `records_days`. When `records_days` is shorter, content goes with its record. `0` keeps a class forever. A negative value, one that is not a number, or more than 36500 days keeps the default and warns. Whatever the policy, nothing younger than the ask lifetime (`daemon.prune_max_age_hours`, 24 hours by default) expires, because an open ask still reads its message, inbox item, attachments and trace; a shorter value warns and acts as the ask lifetime. Env: `REPOWIRE_RETENTION__CONTENT_DAYS`, `REPOWIRE_RETENTION__RECORDS_DAYS`.

The state store sweeps when the daemon starts and then at most once an hour, after a journal write finds a sweep due, never on a timer. Attachment files expire in the same sweep. `repowire status --check` prints the policy. Before a database's first sweep, and before any schema migration, the daemon copies it once, next to it (`state.db.pre-retention-<timestamp>` or `state.db.pre-migration-v<from>-to-v<to>-<timestamp>`, journaled); a sweep is otherwise irreversible. `retention.copies` (default 3, `0` keeps all) is how many of the copies it took it keeps; the pre-retention backup and files it did not create are never removed. Set both day values to `0` to keep everything. Env: `REPOWIRE_RETENTION__COPIES`.

## `human`

The daemon-owned human peer and its [inbox](../concepts/human-inbox.md).

| Key | Default | Meaning |
| --- | --- | --- |
| `name` | `human` | The human peer's `display_name`. Must match `[A-Za-z0-9._-]{1,64}`; an invalid name falls back to `human` with a startup warning. |
| `broadcast` | `false` | Store mesh broadcasts in the inbox. Off means a broadcast never reaches the user. |
| `surfaces.<name>.broadcast` | `false` | Push stored broadcasts to that surface (`telegram`, `slack`, `dashboard`, `ios`). |
| `surfaces.ios.preview` | `false` | Put up to 240 characters of the message text, and the lock-screen Allow, Deny and Reply actions, in the [iOS app](../use/features/ios-app.md#notifications)'s notifications. Off, a notification names only the sender and the kind of item. |
| `surfaces.<name>.quiet_hours` | none | Hold that surface's pushes in a daily window: `{start: "22:30", end: "07:30", timezone: Europe/London, bypass: [blocking]}`. `start`/`end` are wall-clock `HH:MM` in `timezone` (default: the daemon's local zone); an `end` before `start` crosses midnight. `bypass` lists what is pushed anyway: `blocking` (a question with a deadline, such as a tool approval, which holding would decide; the default) and `ask`; `[]` holds everything. Only a bridge that declares `inbox_hold` (the Telegram and Slack bridges) is held. A malformed block is ignored with a startup warning, and the surface is pushed at once as without it. See [quiet hours](../concepts/human-inbox.md#quiet-hours). |
| `surfaces.<name>.digest` | `false` | When a quiet window ends, deliver its held items other than asks as one summary message instead of one push each. |

Environment overrides: `REPOWIRE_HUMAN__NAME`, `REPOWIRE_HUMAN__BROADCAST`.

## Environment variables

Documented scalar daemon, relay, and experiment fields can be overridden
by environment variables. Nested fields use a `REPOWIRE_` prefix and `__` as the
section delimiter:

```bash
REPOWIRE_DAEMON__PORT=9000
REPOWIRE_DAEMON__AUTH_TOKEN=rw_...
REPOWIRE_DAEMON__CIRCLE_BOUNDARY=window
REPOWIRE_DAEMON__MACHINE_NAME=desk
REPOWIRE_RELAY__URL=wss://relay.repowire.io
TELEGRAM_BOT_TOKEN=...
TELEGRAM_CHAT_ID=...
SLACK_BOT_TOKEN=xoxb-...
SLACK_APP_TOKEN=xapp-...
SLACK_CHANNEL_ID=C...
```

Two legacy flat aliases are kept for the relay: `REPOWIRE_RELAY_URL` and `REPOWIRE_API_KEY` (setting `REPOWIRE_API_KEY` also flips `relay.enabled` to true).

Telegram and Slack accept both their conventional flat environment variables
shown above and nested `REPOWIRE_TELEGRAM__*` / `REPOWIRE_SLACK__*` aliases.
When all required credentials for a transport are present during `repowire setup`,
Repowire installs that bot as an OS-managed user service alongside the daemon.
Removing or clearing those credentials and running setup again removes the
corresponding managed service. The transport remains a client of the daemon; it
does not run inside the daemon or in tmux.

Resolution precedence, highest first: explicit constructor arguments, the flat relay aliases, `REPOWIRE_*` environment variables, `~/.repowire/config.yaml`, then built-in defaults. Environment variables take precedence over the config file, so an exported `REPOWIRE_DAEMON__PORT` overrides `daemon.port` in the YAML.

## `daemon.auth_token`

Optional local bearer token for daemon HTTP routes, WebSocket connections,
hooks, and HTTP MCP. `repowire setup` generates one automatically because the
stdio MCP identity shim forwards to `/mcp`. Treat it as a local password;
rotate it by replacing the value and restarting the daemon service.
The daemon-served localhost dashboard may call same-origin HTTP routes without
the token; other local HTTP clients still require the bearer header.

## `daemon.circle_boundary`

Controls which tmux container supplies the implicit circle. `session` is the
default and preserves existing behavior: every peer in a tmux session shares
that session's circle. `window` gives each tmux window its own stable circle,
named from tmux's window id (for example `window-7`); panes in that window share
the circle even if the window is renamed. The only accepted values are
`session` and `window`; invalid configuration stops loading instead of silently
falling back.

A pane-backed agent's circle comes from the daemon's own evidence of its pane
or rex block, not from the circle its hook remembers: after a session rename a
hook that reconnects with the old name joins the session's new circle rather
than being refused. An agent whose window is in several sessions (`link-window`,
or a session group) keeps the circle it was in while the window stays in that
session.

Changing this setting does not rewrite durable peer identities already recorded
in the daemon. Stop and recreate peers that should adopt the new boundary.
Restart and backend-switch refuse to replace the last pane in a window, because
killing it would destroy the window before tmux could place its replacement.

## `daemon.container`

Where `spawn` opens new agents: `tmux` (the default) or `rex`. A spawn can choose for itself (`--container`), and without a choice follows its circle's live agents when they all run in one container. A circle can span containers; same name = same circle. Under `rex`, each circle is a [rex](https://www.superlogical.com/rex) session labelled with the circle's name, created on first use, and each spawned agent gets its own tab there, labelled with its display name, so you can watch and steer it from the rex app on a Mac or phone. Kill, restart and liveness go to the plug that placed an agent, read from its place id (a tmux pane `%N`, a rex block `block:<uuid>`), so agents already running keep working when you change this setting. Under `daemon.circle_boundary: window`, a circle is one rex tab (`window-<uuid>`) and spawns split beside it. Any other value keeps `tmux` and logs a startup warning. Read at startup; `REPOWIRE_DAEMON__CONTAINER` overrides it. One spawn can choose the other container without changing this setting: `repowire spawn --container`, the MCP `spawn` tool's `container`, or `POST /spawn` `container`.

## `daemon.machine_name`

This machine's name on the mesh and the relay: in addresses (`peer_id@machine`), `repowire machines`, and the machine id the daemon connects to the relay as. Unset, it is the hostname. Set it when the hostname changes on its own (on macOS a `.local` name can change with the network), when two machines share a hostname (the relay refuses the second with `machine_id_taken`), or to run two daemons on one host. A name is letters, digits, `.`, `_` and `-`, at most 63 characters, starting with a letter or digit. One that is not, or that is not a string, does not stop the daemon and does not rename the machine: it keeps the name it last ran as (its hostname on a first start), and the warning naming `daemon.machine_name` is in the startup log, `repowire doctor` and `/health` (`config_warnings`). It is read at startup: restart the daemon after changing it.

With `machine_name` unset, the machine's name follows its hostname, so a hostname that changes (on macOS a `.local` name and a DHCP-assigned one alternate with the network) is a rename: the daemon logs `machine name: this machine was ... and is now ...` and moves its records with it. Set `machine_name` to pin the name.

Setting or changing it on a machine in use is a rename, and the machine keeps what it has:

- On the first start under a new name, the daemon moves its own records from the old name (the hostname, or the previous `machine_name`): pane-ownership records, so `kill` and `restart` keep their proof, and ACP session bindings, so their sessions stay adoptable. A start that stops partway is finished by the next one.
- The relay keeps the machine as home: home follows the daemon's install (its state database), not its name. Paired devices are paired with the account, not the machine.
- Agents reconnect under the new name. An address another machine holds under the old name (`peer_id@old`) no longer resolves; lists show the new one on their next read.

The state directory (`~/.repowire`) belongs to one machine. A copy on a second machine (Migration Assistant, a restored backup, a synced dotfiles folder) makes two machines one install, and the relay would move home between them on every connect. The daemon guards against it: it records a salted hash of this machine's own id (macOS's hardware UUID, Linux's `/etc/machine-id`), never the id itself, and a copy started on another machine keeps the local mesh running but does not dial the relay. `/health` and `repowire status --check` say why. Settle it on the copy with `repowire setup --new-machine` (a second machine: a new install id; give it a name of its own too) or `repowire setup --replace-machine` (it replaces the machine it was copied from: the install and home carry over; stop the old one). An install from before the guard records its machine on its first start and is never refused for it. A machine whose id cannot be read is not guarded, so a copy there still needs a fresh state directory. A machine renamed together with a fresh state database is a new machine to the relay, and home stays with the old name until it is moved: `repowire machines home MACHINE_ID`.

## `daemon.message_delivery`

The delivery mode of every agent and orchestrator peer that has not chosen one
with `repowire peers delivery`: `push` (the default) puts each message body in the
peer's session, `pull` sends a one-line nudge naming the message instead. A
peer's own choice, `push` included, always wins over this default, and changing
the default applies to every peer that never chose. Service peers (bots and
bridges, which cannot call `read`) are pushed unless they chose pull.
A spawned peer's opening message is always pushed. An unknown value keeps
`push` and logs a warning. Environment: `REPOWIRE_DAEMON__MESSAGE_DELIVERY`.

## `daemon.mcp_http`

Streamable HTTP MCP endpoint mounted at `http://127.0.0.1:8377/mcp`. The daemon
owns all tool implementations here; `repowire mcp` is a per-agent stdio proxy.

- `enabled`: mount `/mcp`. Default: `true`, as `repowire setup` installs it. With `require_auth` on and no `daemon.auth_token`, `/mcp` refuses every caller; setup generates the token.
- `bind`: only `localhost-only` is supported. The handler rejects non-loopback callers even when the daemon itself listens on a wider interface.
- `require_auth`: require `Authorization: Bearer <daemon.auth_token>`. Default: `true`.
- `allow_unauthenticated_localhost`: development-only escape hatch that disables bearer auth when `require_auth` is also disabled. Do not use on shared machines.
- `allow_dangerous_tools`: allow lifecycle/admin MCP tools over HTTP MCP. Default: `false`; spawn, kill, and schedule mutation stay disabled.

HTTP MCP is never exposed through the hosted relay. The stdio identity shim is
the stable path for agents because it preserves peer identity; direct HTTP is
for local steering clients that accept the `mcp-http` identity and restricted
admin surface.

## `daemon.delivery_queue_*`

Repowire keeps a small SQLite-backed delivery queue for peers that miss a live WebSocket delivery and later poll from a Stop hook or CLI fallback. Live delivery is always attempted first. If the live transport is unavailable, notifications are queued; asks to CLI-fallback peers are queued for one-shot delivery while the open ask thread remains visible through `/asks/pending` until it is replied to.

- `delivery_queue_ttl_seconds`: how long a queued delivery remains drainable. Default: `86400` (24 h). Set `0` to disable queued delivery.
- `delivery_queue_max_per_peer`: maximum queued rows retained per peer. Default: `100`. Oldest rows are evicted when the cap is exceeded. Set `0` to disable queued delivery.
- An agy (ACP) peer's inbox is this queue, and it has no other, so it always uses it: a delivery to a running agy peer is stored with this TTL and refused, never evicted, at this cap ("the agent's inbox is full"). This holds whether or not the agent is running. A `0` in either setting means the default there (`86400`, `100`) rather than no inbox. See [Connect agy](../use/features/connect-agy.md).

Queued notifications may also replay on a successful WebSocket reconnect for the same peer, or when it reports its turn ended. Both replays run on the peer's own replay worker, so a stuck socket never stalls the peer's connection, and replays asked for meanwhile coalesce into one. A turn-end report waits up to 2 seconds for its replay before the peer reads idle; a reconnecting peer's connection reads its frames at once while its replay runs. At shutdown the daemon cancels and waits for replays and receipt waits still in flight before it closes the database; a replay cut short leaves its rows queued for the next start. A client that reports delivery receipts (`delivery_receipts`: the Claude Code ws-hook and the Codex bridge) keeps a replayed row until it says it took the frame. A refusal, or no receipt within 30 seconds, leaves the row for the next replay or the Stop hook, and while a receipt is awaited the row is neither sent again on that connection nor drained. A replayed row is also held in the queue itself through its write and, for a client with receipts, until its receipt, so its TTL, the per-peer cap and a give-up all wait for the outcome: each row leaves the queue exactly once, as `dequeued`, `expired`, `lost` or `dropped`. A held row counts toward the cap, which makes room from the oldest rows not held; when every slot is held, a new delivery is refused rather than queued and dropped. A hold whose daemon stopped is released after 10 minutes. When its fifth replay ends untaken, the row is given up: it leaves the queue as `lost` (journaled as `delivery_lost`), and the human's own mail reads `lost`. A row's TTL still removes it first when that comes sooner, and a row whose TTL passed during that replay leaves as `expired`. A copy whose ask moved or closed meanwhile is dropped instead, and a wait cut short by daemon shutdown decides nothing. An ask whose current holder's copy left the queue undelivered (`expired`, `lost`, or `dropped` by the cap), with nothing showing its holder took it, warns its asker and stays open. A lost copy makes the asker stop waiting; it does not make the ask stop accepting. The warning is noted when the ask is next read, after expired copies are swept on that same read (an asker's wait, when it starts and when it times out, or a fan-out's status), and at once when the replay worker gives a copy up. The warning is state: every pending wait shows it, with `undelivered` set to the reason (`expired`, `lost` or `dropped`) and a message saying so, while it holds. A wait it arrives during (every waiter, the wait's own opening check included) returns early with the ask still pending; a wait that starts with it standing waits as usual. It clears once a reminder reaches the holder; a read that cannot tell changes nothing. The ask's timeout stays its only closer: its holder is still reminded of it, and a late reply lands as mail and closes the ask as usual. A hand-off clears the warning, since the new holder's copy is new. A copy dropped because the ask moved or was cancelled warns nothing. The warning is live-only: after a daemon restart the next read notes it again from the queue's record. Delivery is at least once: a frame taken whose receipt was lost with its socket is replayed, with the same `delivery_id`. The Claude Code ws-hook and the Codex bridge take it once while they remember its id: a repeat of a `delivery_id` they injected is acknowledged, not injected again. The memory is bounded and does not survive the ws-hook or bridge process (see [WebSocket events](websocket-events.md)). OpenCode and Pi inject a repeat again. A client without receipts (OpenCode, Pi, the channel server) has its row deleted once the frame is written. Other draining is delete-on-read through the Stop hook or `repowire peers deliveries`, so the same queued paste is not replayed indefinitely. Ask reminders are separate: open asks continue to appear through `/asks/pending` until closed. A queued row whose frame no peer could read (over 16 MiB once encoded, possible only for rows stored before the 64,000-byte message limit) is parked instead of sent. It stays until its TTL, is never replayed or drained, and is journaled once as `delivery_parked`. The rows after it still go. A live send, schedule fire or job dispatch of such a frame fails visibly instead: a job's attempt fails with `frame_too_large`.

## `daemon.orchestrator_recall`

Daemon-side recall hints for peers registered with `role=orchestrator`. Before
an ask or notification is handed to the transport, the daemon matches the
message text against the orchestrator workspace (`comms.md`, `projects.md`, and
`memory/*.md`):

- It matches each memory file's key, meaning its filename plus the `name` and
  `description` in its frontmatter, and each section heading of `comms.md` and
  `projects.md`.
- An entry is a hit only when at least two of its informative key words appear
  in the message, and their IDF score reaches `min_score`.
- Hits go to the recipient after the message, in a
  `<repowire-recall>…</repowire-recall>` block.

The block is delivery context, not message text:

- It is not recorded with the message, and it is not in `read` or a pull
  nudge.
- It is stripped from user turns in the transcript, the timeline and the
  dashboard chat.

There is no recall in these cases:

- for a message the orchestrator sent itself;
- for a delivery fired by a schedule or a job, or a job's completion report;
- for the daemon's own `repowire:*` senders;
- for a queued notify replayed later;
- for an ask surfaced by the Stop hook.

The hook is keyed only off the peer's registered role, not persona text or
runtime self-attestation. Design and measurements:
[`rfcs/orchestrator-recall.md`](https://github.com/prassanna-ravishankar/repowire/blob/main/rfcs/orchestrator-recall.md).

- `enabled`: turn recall on or off. Default: `true`.
- `max_hits`: the most hits per message. Default: `3`.
- `max_chars`: the largest rendered block. Default: `900`.
- `max_file_chars`: the most characters read from any one source file. Default: `12000`.
- `min_score`: the IDF score a hit's matched key words must reach. Default: `10`.
- `repeat_window_seconds`: an entry shown to a peer is not shown to it again within this window. It counts as shown only when the delivery is accepted, not when it is queued or fails. Default: `21600` (6 hours). `0` allows repeats. The record is kept in memory, so a daemon restart clears it.

## `daemon.spawn`

Spawn is disabled until `allowed_paths` and at least one runtime command are configured. A spawn path is allowed when it is an allowed root or inside one, compared after resolving symlinks and by directory identity: on a case-insensitive volume, a root written `/work/App` holds `/work/app`, and the agent starts in the directory as the disk spells it. On a case-sensitive volume those are two directories. `commands` is keyed by backend (`claude-code`, `codex`, `opencode`, `pi`, `antigravity`) and is the single launch profile used by MCP `spawn`, dashboard spawn and backend forking, `repowire peer restart`, and `repowire orchestrator start`. Dashboard backend forking is non-destructive: it starts an agent-role sibling in the source peer's project and circle while the source keeps running. It works for both Repowire-managed tmux peers and pane-less native sessions. Backend-native conversation history is not copied. Legacy `gemini` and `agy` keys are ignored. `antigravity` runs over ACP with no pane. Setup writes `agy --dangerously-skip-permissions` when agy is on PATH and no entry exists, matching the claude-code and codex defaults. Repowire inserts `acp` after the program, so that runs `agy acp --dangerously-skip-permissions`, which approves every tool call itself and sends no permission requests. A configured command is used as written: plain `agy` keeps each tool call a question for the human. Restart loads its session in a new agent, and a daemon restart takes it back the same way; see [Antigravity (agy)](../use/features/connect-agy.md).

Backend commands are reloaded from config when a spawn request needs them, so
`repowire setup` and manual command edits take effect without restarting the
daemon or bouncing existing agent sessions.

`profiles` is optional and keyed first by backend, then by a user-defined profile name. Each profile appends structured `args` to the configured backend command; Repowire does not hardcode provider model names. For example, spawning `codex` with profile `fast` runs the configured `daemon.spawn.commands.codex` command plus the profile args. Profile descriptions are informational and may be shown by UIs. A Codex command or profile that would make Codex run its private embedded App Server (`-c` overrides other than boolean `features.*` toggles, `--profile`, `--search`, `--no-daemon`, and similar) is refused at spawn on the App Server transport, because the codex bridge cannot reach such a session; see [Codex](../use/features/connect-codex.md).

`env_path` and `env` define the environment injected into spawned agent commands.
`env_path` becomes the spawned process `PATH`; `env` adds extra variables such as
tool config paths. If neither `env.PATH` nor `env_path` is set, Repowire captures
the user's login-shell PATH and injects it so launchd/tmux-spawned workers can
still see tools installed by Homebrew, nvm, and similar shell setup. This env is
used by MCP/dashboard spawn, backend forking, restart, and durable job workers.

Explicit command overrides still win over profiles. `repowire peers restart` preserves the peer's backend, path, circle, role, and mesh identity. It rebuilds the launch from the current `commands` entry plus the profile recorded on the pane's spawn ownership (when Repowire spawned the pane), then swaps in the observed permission mode. A backend with no `commands` entry falls back to the built-in default (`claude --dangerously-skip-permissions`, `codex --dangerously-bypass-approvals-and-sandbox`, `opencode`, `pi`), reported as `defaulted: command`.

`allowed_commands` is a deprecated compatibility field. When present in an older config, Repowire normalizes it into `commands` while loading config; new configs should not add it.

## `updates.check_enabled`

Opt-in release availability checks for `repowire status` and `repowire status --check`. Default: `false`.

When enabled, those commands may query GitHub Releases and report that a newer Repowire release is available. They never install binaries, rewrite hooks, restart services, or mutate daemon routing. `repowire update` remains the explicit upgrade path.

## `approvals`

Tools that wait for your Allow or Deny before they run (Claude Code). None by default.

```yaml
approvals:
  tools: [Bash, Edit, Write, MultiEdit, NotebookEdit]
  timeout_seconds: 45           # unanswered: denied
```

Before a listed tool runs, a `PreToolUse` hook asks the daemon, which shows the request as an approval in Chat, the app, Telegram and Slack (**Allow** or **Deny**), and waits. No answer within `timeout_seconds`, or no daemon, denies: the agent reads `approval timed out: no answer within Ns` or `approval unavailable`, and `denied by operator` only when a person pressed **Deny**. `repowire setup` registers the hook only for the tools listed, so after changing `tools` re-run `repowire setup`; with none, setup removes the hook. List mutating tools: every listed call waits for a person, so an agent working unattended stops at each one. See [Structured questions](../concepts/message-types.md#pretooluse-tool-approval-claude-code). Env: `REPOWIRE_APPROVALS__TOOLS` (JSON or comma-separated; empty holds none) and `REPOWIRE_APPROVALS__TIMEOUT_SECONDS`.

`experiments.remote_tool_approval`, the old spelling, still works for one release: when `approvals` is not set and it is `enabled`, its `gated_tools` (or the default tools) and `timeout_seconds` apply, and the daemon logs a warning with the `approvals:` block to write instead. Its environment variables work the same way.

## `experiments`

Off-by-default feature flags for code paths not yet ready to be default-on. None is on offer at present; the keys below are retired and still load, so an older config keeps working.

`acp_broker_client` and the experimental ACP broker (the daemon starting an ACP subprocess for peers whose metadata carried an `acp` block, and routing their asks, notifies, broadcasts and tool permissions through it) were removed: nobody used it. A config that still turns it on loads, logs `experiments.acp_broker_client is ignored: the ACP broker was removed`, and nothing acts on it. So does `REPOWIRE_EXPERIMENTS__ACP_BROKER_CLIENT`.

`chat_turn_streaming` has graduated: Claude Code sessions always stream block-level `chat_turn_delta` events, so the dashboard's work tree is live during a turn. A config that still sets the key loads without a warning, and the value is ignored.

`swarm_snapshot` and `repowire swarm` (snapshot and restore of the tmux layout) were removed: tmux disaster recovery is not part of the core. A config that still sets the key loads without a warning, and the value is ignored.

`remote_tool_approval` has moved to [`approvals`](#approvals).

`git_trailers` has graduated: commit trailers are on wherever `repowire setup --git-hooks` installed the Git hook (or an existing `prepare-commit-msg` hook calls it), and removing the hook turns them off. The hook never rewrites shell input and never blocks Git: without a registered pane or daemon history it leaves the message unchanged. A config that still sets the key loads without a warning, and the value is ignored. See [`repowire advanced why`](cli.md#advanced-why).

## `routing`

How an ask finds its recipient. Repowire is a router whose default strategy is static: every ask goes to the peer it names. Other strategies are opt-in.

```yaml
routing:
  strategy: static              # static, or the arm that picks a recipient for asks that name none
  record: false                 # write a route_decision trace row for every ask
  record_text: true             # keep the ask body in route_decision rows (off keeps only its SHA-256 there)
  shadow_arms: []               # arms run beside every named ask, for the record (needs record: true)
  sample_every: {}              # e.g. {frontier-claimed: 20} runs that arm on every 20th ask
  timeout_seconds: 8
  allow_service_targets: false  # let a strategy deliver to service- or human-role peers
  allow_human_targets: false    # let a strategy deliver to the human peer (service peers stay excluded)
  jev: {api_key: "", model: jev-1.13.0, base_url: "https://api.typesafe.ai"}
  frontier: {api_key: "", model: claude-opus-5-5, keyed_scores_max_candidates: 69}
  clef:
    api_key: ""                 # Cloudflare API token with Workers AI access
    account_id: ""              # 32-digit hex Cloudflare account id
    model: "@cf/cloudflare/clef"             # clef-* arms
    flash_model: "@cf/cloudflare/clef-flash" # clef-flash-* arms
    base_url: "https://api.cloudflare.com/client/v4"
```

**Named asks are never rerouted.** An ask that names a peer is resolved and authorized as named under every strategy. If the name is unknown, ambiguous, denied or not addressable, the ask fails. It never falls through to a strategy. The strategy is consulted only for an ask that names no peer: `/ask` with the `to_peer` key left out, or the legacy MCP `ask` tool without `peer_name`. `send` always names its recipients, so it never reaches the strategy.

- **`static`** (default) refuses a targetless ask with `400 no_target`. That refusal happens before any trace row or snapshot.
- **An arm name** (`random`, `jev-*`, `frontier-*`, `clef-*`, `clef-flash-*`) ranks the eligible candidates. Its pick passes the same circle, addressability and self checks as a named target, and the delivered ask is prefixed with the arm and its score. If the arm fails, the ask goes to the sender's `fallback_to` peer, which is authorized the same way, with a note saying so. If the arm fails and there is no `fallback_to`, the ask is refused with `503 router_unavailable`. If the pick stops being eligible before delivery, the reason is `stale_pick:*` and the same fallback applies. Without `fallback_to`, that ask fails with the pick's own authorization error (403, 404, 409 or 422, as for a named target). Nothing is delivered either way.

A strategy never delivers to a peer whose role is `service` (for example `telegram` or `slack`) or `human`, unless `allow_service_targets: true`. `allow_human_targets: true` admits only the human peer (its inbox) and keeps service peers excluded; decisions under it record `selection_policy: allow_human_targets`. The refusal hint names only `allow_service_targets`. On a targetless decision, those peers are recorded with `access: service_excluded` and are not offered to the arm. Circle and addressability verdicts take precedence. The same rule applies when the pick and `fallback_to` are authorized, so a pick that became a service peer after the snapshot is a `stale_pick:service_excluded` fallback. A `fallback_to` naming one is refused with `403 service_excluded`. The rule does not apply to named asks: name `telegram` and you reach `telegram`. Shadow arms run on named asks, so they still see and score service peers. Each targetless decision row records the policy it ran under in `selection_policy` (`exclude_service_targets`, `allow_human_targets` or `allow_service_targets`). The policy is enforced when the pick or fallback is authorized. Delivery then goes to that authorized peer, and no current path turns an existing peer into a service or human peer. Roles are declared by the peers themselves, so this is an operating policy, not a security boundary.

Only an absent target is routed. An empty or whitespace `to_peer`, or JSON `null`, is a named ask to nobody and fails with `404 Unknown peer`, as it always has. `@route`, the experiment's former reserved name, is now an ordinary name. `ask_many` children, the legacy `/query`, scheduled asks, the CLI and the Pi, OpenCode, Telegram, Slack and relay surfaces always name their target.

With `record` on, every ask attempt (`ask`, each `ask_many` child, and the legacy `/query`) writes a `route_decision` row into its delivery trace in `state.db`. The row holds:

- the sender;
- the declared target and how it resolved;
- a snapshot of every registered peer, labelled with whether the sender may reach it, and split into:
  - attested state: backend, project, path, status, turn state, last-seen age, open inbound asks, and last exchange with the sender;
  - claimed state: description and its age.

Outcomes are the trace's later stages, and `closed` gains `time_to_close_ms` and `recipient_turns`. Asks whose target fails to resolve are traced too. The rows are never pruned. `record_text: false` stores only a hash of the ask in `route_decision` rows. Other trace stages are unaffected: `created` keeps a clipped copy of the text and `closed` a clipped reply.

The row's `mode` is derived from the config, so it reads as it did under the experiment:

- `live` when the strategy is not static;
- otherwise `shadow` when shadow arms run;
- otherwise `off`.

Named asks record `arm: explicit` under every strategy. With `record` off and no targetless ask, asks take the same path as without routing: no snapshot and no extra rows. With `record` on, every ask snapshots the mesh, whatever the strategy.

`shadow_arms` run off the request path beside each named ask, and each result is recorded as a `route_shadow` row. Paid arms should carry a `sample_every`. Shadow runs are bounded: at most 4 are in flight, and arms planned while the pool is full are recorded as `saturated` on the decision row itself, so overload adds no write to the ask. Each provider (Jev, Anthropic, Clef) sits behind a breaker shared by its shadow and strategy use. The breaker opens after 3 consecutive provider failures, rejects calls as `breaker_open` for 30 seconds, then lets the next request through as a probe. The `clef-*` and `clef-flash-*` arms share one breaker, because auth, billing and allocation are per account, so one model's failures can gate the other. A `breaker_open` result lists in `gated_by` the models whose failures opened it. A panicking arm is recorded as a `panic` fallback.

Arms: `random`, and `jev-*` / `frontier-*` / `clef-*` / `clef-flash-*` over the views `claimed` (descriptions), `attested` (observed state) or `both`. Model arms see candidates under opaque keys, with peer text passed only as data inside a fixed template. `jev.api_key` falls back to `JEV_API_KEY` / `TYPESAFE_API_KEY`, `frontier.api_key` to `ANTHROPIC_API_KEY`, `clef.api_key` to `CLOUDFLARE_API_TOKEN` then `CLOUDFLARE_AUTH_TOKEN`, and `clef.account_id` to `CLOUDFLARE_ACCOUNT_ID`. A model arm without a key (or, for Clef, an account id) falls back with reason `unconfigured`. When a configured strategy or shadow arm is a Clef arm, a key without an account id, an account id without a key, or an account id that is not 32 hex digits is named in a startup warning. A malformed account id is never sent.

The frontier arms ask a Claude model for a score per candidate through structured outputs. Up to `frontier.keyed_scores_max_candidates` candidates (default 69; zero or less keeps it; env `REPOWIRE_ROUTING__FRONTIER__KEYED_SCORES_MAX_CANDIDATES`), the output schema has one required property per candidate key, so the answer is guaranteed complete. The API compiles that schema into a grammar that grows with the keys and refuses it as too large past a limit: in the 2026-10-14 run every set of up to 69 candidates compiled on `claude-haiku-5-5`, `claude-sonnet-5-5` and `claude-opus-5-5`, and every set of 79 or more returned 400 "The compiled grammar is too large" (`request_error`, which does not trip the breaker). Larger sets are asked for `scores` as a list of `{key, score}` items, a schema that does not grow with the candidates (the API allows neither optional properties past 24 nor `additionalProperties` other than false, so the keys cannot simply become optional), with one more system line asking for every key exactly once. The parser checks that: a well-formed list that misses, repeats or invents a key falls back as `incomplete`, which, like `abstained`, does not count against the provider; a missing key on the keyed schema stays `unparseable`, since that schema guarantees every key. The listed form has its own template hash, and every frontier row records `scores_listed` (0 or 1) under `signals`.

Each Jev result that built a request, failed or not, records its size as `request_bytes` under `signals`, beside `input_tokens` and `output_tokens` when TypeSafe reports them. A provider that refuses a large candidate set then reads as `request_error` at a known size: DecisionBench's c1 cards (about 125 KB for ten candidates) are refused with 400 on every row, while c2 (21 KB) and c3 (44 KB) are answered.

The Clef arms call Cloudflare Workers AI's [Clef](https://developers.cloudflare.com/workers-ai/models/clef/) decision models through the REST API. They send the same System One template as `jev-*`, so the template hash per view is shared and only the model differs. Cloudflare truncates an oversized state without saying so, and a truncated state would score candidates the model never saw. The hosted endpoint scores at most 64,000 input tokens on `clef` and 24,000 on `clef-flash`, below the documented context windows (65,536 and 24,576). A longer state is cut to that cap and still answered with HTTP 200, reporting `usage.input_tokens` at the cap. These caps are measured (2026-10-12), not documented by Cloudflare, and may change. The guarantee is Cloudflare's own token count: an answer is scored only when `usage.input_tokens` is positive and more than 256 below the measured cap. An answer at or near the cap is refused as `state_truncated`; a missing, zero or negative count is `unparseable`. HTTP 413 (code `3006`, or the undocumented `5021` for a state far past the cap) is `state_too_large`. Before sending, a cheap heuristic skips a body larger than 4 bytes per token of the cap (`state_too_large`). Repowire's request bodies measure about 3.6 bytes per token, so such a body would be truncated anyway. The heuristic is not a bound: the Clef tokenizers normalize text before tokenizing, so some characters cost more tokens than bytes, and the server tokenizes its own rendering of the state. If Cloudflare lowers a cap, truncated answers would score again, so `TestLiveClefHostedCap` (opt-in with `REPOWIRE_CLEF_LIVE=1` and Cloudflare credentials) must be re-run on any Workers AI model change. Each Clef result, failed or not, records `request_bytes`, `context_tokens` (the documented window), `state_cap_tokens` (the measured cap) and, once answered, `input_tokens` (and `output_tokens` when reported) under `signals`.

**Routing configuration cannot prevent the daemon from starting.** A `routing:` setting that is mistyped or cannot take effect is dropped with a startup warning naming the key. YAML aliases and merge keys are resolved first, with an explicit key beating a merged one, so recovery never changes what the block means. The recovery rules are:

| Problem | What runs |
|---|---|
| `strategy` has the wrong type or names no arm | `strategy: static`, and `shadow_arms` are dropped too, so a rejected config never spends provider calls on a counterfactual. `record` and `record_text` are kept. |
| A `shadow_arms` entry names no arm, or is listed twice | That entry is dropped (a duplicate runs once). Everything else is kept. |
| A `sample_every` key names no arm, or its period is below 1 | That key is dropped. A period below 1 also drops that arm. |
| Any other key has the wrong type | That key keeps its default. Everything else is kept. |
| `shadow_arms` with `record: false` | Shadow arms are dropped, because their results exist only in the record. |
| `routing:` is not a mapping | Defaults (static, nothing recorded) |

Recovery is decided at the end of configuration resolution, against the final values after environment variables apply, never against an intermediate state:

- A valid `REPOWIRE_ROUTING__STRATEGY` repairs a bad YAML strategy, and the shadow arms are kept.
- `REPOWIRE_ROUTING__SHADOW_ARMS` cannot bring back shadows that an unusable strategy dropped.
- Environment precedence holds even for a bad value: an unusable `REPOWIRE_ROUTING__STRATEGY` over a valid YAML strategy runs static with no shadows. It does not fall back to the YAML value.

The same rules apply to a legacy `experiments.router` block. `repowire advanced route show` prints the effective config, which is what the daemon runs, followed by every ignored setting and the warnings. A file that is not valid YAML still stops the daemon; for keys outside `routing:`, see the rule at the top of this page.

### Migrating from `experiments.router`

Routing graduated from the `experiments.router` block. A legacy block is migrated in memory at startup with a warning that prints the equivalent `routing:` block, with API keys redacted. The file is never rewritten, so you can move the keys whenever you like:

| `experiments.router` | `routing` |
|---|---|
| `mode: off` | `strategy: static`. Shadow arms are dropped; they never ran. |
| `mode: shadow` | `strategy: static`, `shadow_arms` kept. With no runnable shadow arms, decisions then record `mode: off`, which is what ran. |
| `mode: live`, `arm: X` | `strategy: X`. Shadow arms are dropped; they never ran in live. |
| every other key | same key under `routing` |

If both blocks are present, `routing:` wins and the legacy block is ignored with a warning. `REPOWIRE_EXPERIMENTS__ROUTER__*` environment variables are migrated the same way. Under a `routing:` block they still apply per field with a deprecation warning, except `MODE` and `ARM`, which are ignored in favour of `routing.strategy`.

A failed arm is recorded by structure only: the fallback reason, the provider, the HTTP status (`http_status`, absent for a transport failure) and `error_code`, the provider's declared machine code if it is on a fixed allowlist of documented values (Anthropic's `error.type` and `details.error_code`, TypeSafe's `detail.error_type`, Workers AI's numeric `errors[].code`), otherwise `other`. A provider's error body is never stored: it is untrusted and can echo the ask or our credentials. `record_text` governs only the ask text in `route_decision` rows. Every fallback is a miss in replay. Reasons marked "breaker" count toward the provider's breaker (3 consecutive failures open it for 30 s).

| Reason | Meaning | Breaker |
|---|---|---|
| `timeout` | No usable answer before `timeout_seconds`, or Workers AI returned 408 | yes |
| `rate_limited` | Provider returned 429 | yes |
| `billing` | Provider returned 402, or Anthropic's documented spend-limit refusals (400 "You have reached your specified … API usage limits", 429 `enforced_spend_limit_reached`), or Workers AI's daily allocation (`3036`, and the undocumented `4006` observed live) or paid-plan (`5035`) refusals | yes |
| `unauthorized` | Provider returned 401 or 403 | yes |
| `server_error` | Provider returned 5xx | yes |
| `request_error` | Provider returned another 4xx (413 from Workers AI is `state_too_large`); usually our request body or template | no |
| `error` | Transport failure with no HTTP status | yes |
| `unparseable` | Answer did not decode, or ranked an ineligible, unknown or repeated candidate, or left one out | yes |
| `abstained` | Frontier only: a complete, valid answer that declines to choose, with confidence 0 and one score shared by all of two or more candidates. Equal scores with any confidence above 0 are a ranking, ties broken by candidate key order. A miss in replay | no |
| `panic` | The arm panicked; contained | yes |
| `state_too_large` | Clef only: a size heuristic says the request would exceed the hosted cap, so it was not sent, or the provider returned 413 | no |
| `state_truncated` | Clef only: the provider's token count is at or near the hosted cap, so the state was cut to fit | no |
| `no_candidates` | No eligible candidate | no |
| `unconfigured` | Model arm without an API key (or Clef account id) | no |
| `unknown_arm` | Arm name not registered | no |
| `breaker_open` | Skipped: the provider's breaker is open | no |
| `saturated` | Skipped: the shadow pool was full (shadow only) | no |
| `stale_pick:*` | Targetless asks only: the chosen peer stopped being eligible before delivery | no |

Every key except `sample_every` has a `REPOWIRE_ROUTING__*` environment override, for example `REPOWIRE_ROUTING__STRATEGY`, `REPOWIRE_ROUTING__JEV__API_KEY`, `REPOWIRE_ROUTING__FRONTIER__BASE_URL` or `REPOWIRE_ROUTING__CLEF__ACCOUNT_ID`. `SHADOW_ARMS` is comma-separated.
