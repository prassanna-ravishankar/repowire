# CLI

The native Go `repowire` command owns setup, the daemon and its services, the mail verbs, and the operator's tools.

```text
setup         Install Repowire and connect every detected runtime, or one
status        What is installed and running; --check also checks host and config
update        Update Repowire to the latest release
uninstall     Remove Repowire's integrations, or one runtime's
daemon        Start, stop, restart and read the daemon and its services
machines      The owner's machines, and which is home
peers         List and manage the agents on the mesh
spawn         Start a new agent
send          Send mail (--wait for the reply, --forward to hand a message on)
reply         Reply to a message
inbox         Your mail: this agent's (its Codex thread, tmux pane or rex block), or yours at a plain terminal
orchestrator  The durable orchestrator
advanced      Jobs, schedules, sessions, shares, the wire, tracing and more
```

Run `repowire <command> --help` for usage and flags, and `repowire --version` for the version. Shell completions are available through `repowire completion <bash|zsh|fish|powershell>`.

Interactive peer listings adapt to the terminal width. Redirected output keeps the stable tab-separated format for scripts and pipelines.

The names from before this layout still work for one release, hidden from help. Each prints one line on stderr naming its replacement; see [old names](#old-names).

## `repowire setup`

```bash
repowire setup claude|codex|opencode|pi
repowire setup link --pane PANE --backend BACKEND [--name NAME] [--circle C] [--cwd DIR]
repowire setup telegram|slack
repowire setup [--git-hooks] [--relay] [--experimental-channels] [--http-mcp] [--update-checks|--no-update-checks] [--no-service] [--non-interactive]
repowire setup --new-machine|--replace-machine [--db PATH]
```

One-time install. `setup RUNTIME` connects one runtime (`claude-code` works
for `claude`, as in `uninstall`). With no runtime named, it detects Claude Code, Codex, OpenCode,
and Pi; wires each available transport; configures `/mcp` plus the stdio identity
shim; and installs the Go daemon as a user service.

MCP servers are registered through `claude mcp add` and `codex mcp add`. Hook
files are edited in place and replaced by atomic rename, rewriting only the
events that change. For Codex, setup turns on the shared App Server
(`daemon_auto_start`) unless `~/.codex/config.toml` turns it off. Each runtime
prints what changed, or `up to date`:

```text
claude-code: up to date
codex: App Server turned on (codex features enable daemon_auto_start); restart open Codex sessions to give them a native inbox; hooks updated: SessionStart, Stop, UserPromptSubmit
```

Setup uses the SQLite daemon state store. The daemon applies idempotent
migrations on startup, imports legacy `schedules.json`, `events.json`, and
`sessions.json` once, and leaves those JSON files in place for downgrade/export
compatibility. Migrated state is written to `state.db`, not back to those JSON
files.

- `--git-hooks` installs only the current repository’s `prepare-commit-msg` hook; it does not configure runtimes or restart services. Run ordinary setup separately. Existing hooks and custom `core.hooksPath` are left unchanged with instructions for manual integration.
- `--relay` opts in to the hosted relay at `repowire.io`.
- `--experimental-channels` enables the experimental MCP channel transport for Claude Code (v2.1.80+, claude.ai login, bun).
- `--new-machine` and `--replace-machine` settle a state directory copied from another machine, which the daemon keeps off the relay. `--new-machine` makes this copy its own install (a new install id); give it a name of its own too (its hostname, or `daemon.machine_name`), since setup warns but does not check. `--replace-machine` keeps the install, so home carries over to this machine. Either one leaves a request beside the state database (`--db PATH`, default `~/.repowire/state.db` or `$REPOWIRE_STATE_DB`) for that database's daemon, which applies it at its next start. The request is valid only on this machine and only for the install that database holds when setup runs: a different database restored to the path before the daemon starts discards it. Setup restarts nothing: restart the daemon that serves that database (`repowire daemon restart` for the service), then check `repowire status --check`. On the machine that already owns the state directory, a request changes nothing. See [Configuration](configuration.md).
- `--http-mcp` is accepted for older setup scripts. Normal setup already enables the localhost `/mcp` implementation and generates `daemon.auth_token` if needed.
- `--update-checks` lets `repowire status` and `repowire status --check` check GitHub Releases for newer Repowire versions and suggest `repowire update`. Checks are disabled by default and updates are never auto-applied. Use `--no-update-checks` to turn the check off again.
- `--no-service` skips daemon service installation; run `repowire daemon run` manually.
- `--non-interactive` skips prompts and uses flag values only.

`setup RUNTIME` connects only that runtime, as the full setup does for it. `setup link` links a tmux pane already running an agent. `setup telegram` and `setup slack` check that the surface's keys are in `config.yaml`, naming any missing one, then install the services, which run every configured surface.

## `repowire status`

```bash
repowire status [--check] [--file PATH] [--require relay,telegram,slack]
```

Show what's installed, which agents were detected, whether Claude's experimental
channel transport is enabled, which transport Codex uses, and whether the daemon
is running. Hooks-only Codex gets one line with how to switch:

```text
codex: runtime=detected integration=installed transport=hooks
hooks-only: codex sessions get mail only at their turn end (run repowire setup to turn on the Codex App Server)
```

Status also lists each live session with no native inbox, whose mail waits for
its next turn end, with the fix:

```text
hooks-only: old-codex gets mail only at its turn end (no native inbox; turn on the Codex App Server (repowire setup))
```

When `updates.check_enabled` is true, status also reports whether a newer Repowire release is available. It does not upgrade anything.

`--check` runs the same report, then checks the
host prerequisites used by the core (`tmux` and `git`). It exits non-zero when
the daemon is unavailable; missing optional host tools are reported as warnings.

It also counts the agent sessions on this machine holding an older MCP tool list: each runtime lists its tools once, when it starts its `repowire mcp` server, which outlives daemon updates. A Claude Code session refreshes on its first call to a removed tool; a Codex session keeps the mesh through the CLI until it is restarted ([removed names](mcp-tools.md#removed-names)). A second line counts the stale calls the daemon has answered since it started, by runtime:

```text
warn: mcp sessions that listed their tools before 2026-12-11 01:39: 6 Claude Code (each refreshes on its first call to a removed tool), 2 Codex (each keeps the mesh through the repowire CLI until it restarts: quit it, wait a minute for its thread to close, then resume it)
mcp stale calls answered since the daemon started: 5 Claude Code, 1 Codex
```

Run the new binary's `status --check` before switching the daemon to it: when the new build lists other tools than the running daemon, it counts every running session. A daemon too old to report its tool set (`mcp_tools` on [`/health`](http-api.md)) gets a line saying the count is unknown.

It then loads a config file (by default the live one) with the daemon's own rules, the same ones the daemon applies at startup ([configuration](configuration.md)). It prints every load warning, then whether relay, Telegram and Slack come up enabled, plus the MCP HTTP and remote tool approval settings. Credentials are reported only as set or unset, and the relay URL as its scheme and host. A warning names the setting and its line, never the rejected value.

A mistyped key in a credential block (`relay`, `telegram`, `slack`) turns that whole block off, so run `status --check` before upgrading to confirm the new binary reads the config the way the old one did. Exit codes:
- `0`: the config loads.
- `1`: the daemon is unavailable, or the file is missing or unreadable, or the daemon would refuse it.
- `2`: a subsystem named in `--require` would be off.

## `repowire update`

```bash
repowire update
```

Upgrade through Homebrew when Repowire is Homebrew-managed; otherwise download
and install the latest checksum-verified native release. Then re-run
non-interactive setup. SQLite state migrations run when the daemon restarts;
the updater preserves an already-running Codex bridge, and Codex's App Server
is never restarted by Repowire, so active Codex sessions survive. Verify with `repowire status --check`.

`repowire update` is the only command that upgrades the installed binary.
Hooks, MCP calls, daemon routing and `status` never auto-update
Repowire.

## `repowire uninstall`

```bash
repowire uninstall [claude|codex|opencode|pi] [--yes]
```

Remove hooks, MCP entries, and the daemon service. `--yes` also removes `~/.repowire/` (config, logs, attachments); omit it to keep local state for reinstalls. Remove the release binary separately if desired.

Naming a runtime removes only that runtime's hooks and MCP entries.

## `repowire daemon`

```bash
repowire daemon start [--foreground]
repowire daemon stop
repowire daemon restart [daemon|bridge|all]
repowire daemon status
repowire daemon logs [daemon|telegram|slack|bridge] [-n N] [-f]
repowire daemon run [--host HOST] [--port PORT] [--relay]
repowire daemon run telegram|slack
repowire daemon uninstall
```

Manage the daemon and its user services. `start` writes and starts the daemon and,
when Codex auto-starts its shared App Server, the Repowire Codex bridge.
`restart` defaults to the routing daemon;
`restart bridge` replaces the adapter; and `restart all` replaces both daemon
and adapter. None of them touch Codex's App Server or live Codex threads. `status` reports installed services. `stop` stops every service, and `uninstall` stops and removes them. Prefer these commands
over raw `launchctl` or `systemctl` unless troubleshooting the service manager.

`daemon run` (and `daemon start --foreground`) runs the daemon in the
foreground as that same process, so a supervisor, a container stop or
`kill <pid>` that signals it stops the daemon and frees its port.

Codex owns its App Server: every Codex TUI starts the shared server when none is
running, and `io.repowire.codex-bridge` only attaches to its Unix socket. On
macOS, `daemon start` removes the `io.repowire.codex-app-server` LaunchAgent
that earlier releases installed and starts Codex's own server so open Codex
sessions reconnect.

Generated service environments keep normal executable search paths but omit
protected user folders (`Desktop`, `Documents`, `Downloads`, `Movies`, `Music`,
and `Pictures`) and ephemeral Codex shim directories. This prevents an unrelated
PATH lookup from causing macOS Files & Folders prompts under a service's name.

`logs` shows a service's log: the file under `~/.repowire/` on macOS, the user journal (`journalctl --user`) elsewhere. `-n` sets how many lines (default 50); `-f` follows, across rotations. On macOS each service keeps its log file to 10 MB: a line that would take it past that first moves it to `NAME.log.1` (and `.1` to `.2`, `.2` to `.3`), so at most three older files are kept and the oldest is dropped. The service rotates its own file on the write that needs it, with no timer, and anything written straight to its output after that, a panic included, goes to the new file. A file that something else has replaced is left alone, and the service says once in its log that it stopped rotating. The journal manages its own size.

`run` runs the daemon in the foreground, for debugging hooks or running outside the installed service. It listens on `127.0.0.1:8377` by default. `start --foreground` does the same.

`run telegram` runs the Telegram bot in the foreground. It reads `TELEGRAM_BOT_TOKEN` and `TELEGRAM_CHAT_ID` from the environment or `~/.repowire/config.yaml`. When both are configured, setup installs a user service beside the daemon that runs this same command, so run it by hand only for an intentionally separate bot process. The bot is a surface of the human, not a peer of its own: it renders the [human inbox](../concepts/human-inbox.md), `telegram` resolves to the human peer, and messages from it are framed as human input. `run slack` runs the Slack bot over Socket Mode (no public URL needed), reading `SLACK_BOT_TOKEN`, `SLACK_APP_TOKEN` and `SLACK_CHANNEL_ID` the same way.

## `repowire machines`

```bash
repowire machines [list] [--json]       # the owner's online machines
repowire machines home MACHINE_ID       # make MACHINE_ID the home machine
```

Lists every machine on the relay with what it can spawn and do, and which is home: the machine whose inbox is the human's, where the hosted dashboard and the app go when they name no machine. Home is set by the first machine with an inbox to connect and never moves by itself; `machines home` moves it on purpose. While home is offline the list ends with the sentence every surface shows, "Your home machine, MACHINE_ID, is offline (last seen 5 min ago). Your inbox and messages wait there until it is back.", and the command that moves home on its own line. With the relay off, this machine is the only one listed, and it is home. See [Machines](http-api.md#machines).

## `repowire peers`

```bash
repowire peers [list] [--show-offline] [--include-hidden] [--source S] [--all-machines] [--json]  # god-view list (all circles, includes caller)
repowire peers describe NAME_OR_ID [--circle C]  # daemon state for one peer
repowire peers whoami [--register --backend B --name NAME --circle C --path P]  # read-only identity, or self-register
repowire peers restart NAME_OR_ID [--circle C] [--fresh] [--dry-run] [--no-wait] [-m MESSAGE]
repowire peers restart NAME_OR_ID --status | --cancel  # latest result / cancel an in-flight restart
repowire peers doctor NAME_OR_ID [--circle C] [--json] [--fix]  # deep diagnostic + contradictions
repowire peers rehook NAME_OR_ID [--circle C] [--apply]         # re-establish inbound ws-hook (non-destructive)
repowire peers rehook --stale [--apply]                         # every hook running an older binary than the daemon
repowire peers register --backend B [--name NAME] [--circle C] [--path P]
repowire peers unregister NAME_OR_ID         # explicitly close and retire this peer identity
repowire peers prune [--dry-run] [--force]   # confirm, then remove offline peers
repowire peers claim-role orchestrator [--peer NAME_OR_ID] [--circle C] [--force]
repowire peers delivery push|pull [--peer NAME_OR_ID]
repowire peers asks [--peer-id ID | --pane-id PANE | --peer NAME] [--direction inbound|outbound|both] [--json]
repowire peers deliveries [--peer-id ID | --pane-id PANE | --peer NAME] [--json]
```

A bare `repowire peers` lists, taking `list`'s flags.

`peers whoami`, `peers asks` and `peers deliveries` are shellable mesh diagnostics. They wrap daemon HTTP endpoints and automatically use the local `daemon.auth_token` when configured. Identity resolves in this order: explicit `--peer-id` → `--pane-id` → the caller's place (`$TMUX_PANE`, else `$REX_BLOCK` outside tmux and outside a Codex thread's shell) → `--peer NAME`.

Commands that need a sender identity resolve the caller's place to its registered canonical `peer_id`: `$TMUX_PANE` in the tmux server `$TMUX` names (a pane id is unique only within one tmux server), else, outside tmux, `$REX_BLOCK` on `$REX_SERVER`. A shell in tmux that lost `$TMUX_PANE` names no place, rather than the rex block a tmux may be nested in, and a Codex thread's shell names only its `$TMUX_PANE`, and only an agent there that is the thread itself (see [`send`](#repowire-send)). They fail with a registration hint instead of lazily creating another runtime identity. Outside both they use the explicit `repowire-cli` admin identity.

`peers deliveries` drains one-shot queued deliveries for a peer. Draining deletes the queued rows to avoid duplicate paste/replay. For queued asks, `peers deliveries` shows the original ask text once, with the reply hint. `peers asks` lists, inbound, only the structured questions a peer holds until they are answered.

`peers list` is god-view: it returns every peer regardless of circle and includes the calling shell. The MCP [`peers`](mcp-tools.md#peers) tool defaults to a peer-facing view (online only, caller hidden). Both hide peers nobody can send work to unless `--include-hidden` is given: peers that cannot receive direct input (Codex multi-agent sub-agent threads), runtime-internal `system` threads, and sub-agents whose parent is offline. Interactive output tags such rows, for example `[no-input sub-agent Pasteur]` or `[system]`, and redirected TSV appends `source`, `initiator`, `addressable`, and `parent_peer_id` columns. `--source hook|codex-app-server|unknown` narrows by origin. `--all-machines` lists every machine's agents through the relay, as the dashboard and the app do: a MACHINE column first, with the ids [`repowire machines`](#repowire-machines) prints, and another machine's agents by `name@machine`. A machine that went offline meanwhile is left out; one that is online but could not be read is named after the rows ("Could not read the agents on MACHINE just now; they're not listed.").

`peers unregister` is an explicit operator close, equivalent to the dashboard's **Unregister peer** action. It retires the resolved `peer_id` before removing it, so a stale pane-less bridge or ws-hook cannot immediately recreate the closed peer. A genuinely new runtime session receives a new identity. Internal `POST /peer/unregister` remains the non-terminal service-reconnect primitive.

`peers describe` accepts either a display name (`clitcoin-claude-code`) or a peer
id (`repow-5-abd4d21e`). Pass `--circle` when a display name is ambiguous across
circles; the daemon refuses to guess. Output is the canonical `GET
/peers/{identifier}` state, including identity, liveness, inbound health, and
runtime metadata. Describe also includes `restart`: `restartable`, a dry-run `preview` of the reconstructed launch, and the `last` restart result, including a failed one.

`peers claim-role orchestrator` repairs an existing registered peer when the durable session mapping has the wrong role after daemon restart. It updates the live peer and its persisted session mapping, demoting offline or stale disconnected orchestrator holders in the same circle. It refuses to demote a fresh or transport-connected online/busy holder, even with `--force`; stop the current holder first if you intentionally need to replace it. Omit `--peer` only from inside a registered peer shell where Repowire can discover the current peer.

`peers restart` stops a peer's runtime and relaunches it with backend resume in a new pane of the same tmux window. The daemon runs the sequence, so a peer (including the orchestrator) can restart itself: the caller may die mid-way and the daemon continues and notifies the resumed session with the result.

**Launch command.** The base is the backend's `daemon.spawn.commands` entry (plus the spawn profile recorded when Repowire spawned the pane; the relaunched pane keeps it), else a built-in default. Missing inputs are defaulted and listed in `defaulted` (`command`, `permission_mode`, `resume_id`). The working directory comes from the session binding; restart does not apply the `allowed_paths` gate.

**Permissions.** Restart rebuilds only argument shapes it models, taken from `claude --help` and `codex --help` (codex-cli 0.162): claude `--dangerously-skip-permissions` and `--permission-mode <acceptEdits|auto|bypassPermissions|manual|dontAsk|plan>`; codex `--dangerously-bypass-approvals-and-sandbox`, `-s/--sandbox <read-only|workspace-write|danger-full-access>`, `-a/--ask-for-approval <on-request|never>`.

- Observed argv with only modeled permission arguments: the template's permission arguments are removed and the observed ones appended (`permission_mode` names them, e.g. `plan`, `sandbox=read-only,approval=never`).
- Observed argv with no permission arguments: none are added (`default`).
- Words after `--` are positional (a prompt), never permission arguments; they stay after `--` in the composed command, and the resume argument is placed before `--`.
- Observed argv with any other permission-family argument (variadic `--allowedTools`/`--disallowedTools`/`--tools`, unknown modes or values, `-c` overrides naming sandbox or approval, conflicting sets, flags codex 0.162 does not list such as `--full-auto`): the observed argv itself is relaunched (`argv-verbatim`), with its session arguments replaced by the new resume argument.
- No observed argv: the `permission_mode` the Claude hook recorded, else no permission arguments at all (`default`, listed in `defaulted`); the template's own permission arguments are removed in both cases.
- On macOS argv is read through `ps`, which joins arguments with spaces, so arguments containing spaces cannot be reconstructed exactly. When that argv would be relaunched verbatim and a recorded `permission_mode` exists, restart uses the recorded mode instead and says so in `warnings`; otherwise it relaunches the split argv and warns.

**Resume.** The resume id comes from the binding's `resume_capability`, else its runtime session id, else the peer's `hook_session_id`, and is validated against the backend's session file after the old runtime has exited. A runtime may write the file after its pid is gone, so restart polls for it for up to 5s before concluding it is absent; a missing id or a file still absent gives `resume_mode=fresh` with a `resume_reason`. `resume_check` in the result records the paths checked, the path found, when, and how long it waited. Session arguments already in the command are removed before the new one is appended: claude `--resume`, `-r`, `--session-id`, `--continue`, `-c`, `--fork-session`; codex `resume [OPTIONS] [SESSION_ID|--last|--all] [PROMPT]` (the options are kept, ahead of the subcommand; a flag value that happens to read `resume`, or a `resume` after a top-level `--`, is not treated as the subcommand); opencode `--session`, `--continue`; pi `--session`, `--continue`, `--resume`. With `--fresh` none of these remain. The same resume-safety check is shared by restart, durable/recurring jobs, and session control.

| Backend | Resume command | Session store validated |
|---------|----------------|-------------------------|
| claude-code | `claude --resume <id>` | `~/.claude/projects/<slug>/<id>.jsonl`, slug = cwd with every non-alphanumeric character replaced by `-` (the older `/`-only slug is also checked) |
| codex | `codex resume <id>` | `~/.codex/sessions/**/rollout-*<id>.jsonl` |
| opencode | `opencode --session <id>` | `~/.local/share/opencode/storage/session/*/ses_<id>.json` (id + directory) |
| pi | `pi --session <id>` | `~/.pi/pi-acp/session-map.json` (cwd + sessionFile) |

**Stages**, one attempt each:
- `prepare`: resolve, destructive pane proof, plan, then reserve the new pane by splitting the old pane's window. Refuses with `runtime_alive_pane_unseen` when the peer is not provably gone but tmux cannot see its pane, and with `hook_too_old` unless the hook version the peer's live socket connected with is at least 2 (version 2 names its pane and pid in offline posts). A missing socket, a missing or non-numeric version, or an older one is refused; relaunch such a peer once by hand on the current binary. The version is what the hook declared in its connect frame. Codex app-server peers are exempt: the codex bridge posts no offlines, and such a peer goes offline only through socket teardown, which is non-terminal and ignores a socket that has been replaced. When a peer records no agent pid (codex app-server peers), the pane's root process is used as the runtime pid if its program is the backend's. After upgrading to a restart-capable daemon, every pre-existing peer must be relaunched once by hand before it can be restarted; until then `peers describe` shows `restart.restartable: false` with `hook_too_old`. A pane with no current hook metadata but an old bare-numbered file naming the peer (left by a hook from before per-server pane files, #1399) is refused with `hook_meta_too_old` rather than `missing_pane_metadata`; the old file is not destructive proof. Relaunch the agent on the current binary (in Claude Code, `/clear` also rewrites the metadata); if `repowire setup` still records an older binary for the hooks, rerun setup first.
- `exit`: SIGTERM to the runtime pid proven to live in the pane, or `tmux kill-pane` on the proven pane when no pid is known. Restart does not send SIGKILL.
- `wait`: up to 20s for the pid, then the pane, to go.
- `launch`.
- `register`: up to 90s until the runtime has registered on the new pane and its ws-hook holds the peer's socket. The orchestrator role is re-claimed if the old peer held it.

Destructive authority is not guessed: a live runtime needs the same pane proof as `kill`. The daemon's tmux calls and the `ps` calls restart makes run in their own process group and are killed at a deadline (tmux 5s, ps 2s).

**Result.** `outcome` is `planned` (dry run), `in_progress`, `restarted` (with `old_peer_id`, `new_peer_id`, `runtime_session_id`), or `failed` with `failed.stage`, `failed.reason`, `failed.hint`, and `failed.last_known` (`pid_alive`, `old_pane_exists`, `new_pane_exists`, `peer_status`, `binding_status`). `old_pane_exists` and `new_pane_exists` are null when tmux did not answer for that pane: its existence is unknown. After a `tmux_unavailable` refusal restart does not ask about the old pane again. Restart's wait for the old pane to go ends only on its own server's word that it is gone: a server that stops answering leaves the wait to its bound, nothing is launched, and the failure reason is `exit_unconfirmed` (the exit is unknown), not a runtime seen alive. `would_run` carries the backend, cwd, command, permission mode and its source, resume id, the names (not values) of injected env vars, and `manual` (`cd … && …`). The command in `would_run` and in the journal has every value redacted except: the resume argument (the session id the daemon itself supplied), the listed permission words, and a `--model`/`-m` value equal to a model id that appears in `daemon.spawn.commands` or `daemon.spawn.profiles`. Every other value, including prompt text and all positionals, is `<redacted>` and named in `redacted`. This is a contract about positions, not secrecy: a secret passed in an allowed position (for example a prompt equal to the session id, or a configured model id) is shown, so do not put secrets there. Fill redacted values from `daemon.spawn.commands` before running `manual`.

**Failures.** A failure does not retry the launch and does not rewrite the old binding. `needs_manual_relaunch` is true only when the old runtime is gone and nothing was launched (a cancel after the signal, or a `launch` failure); the peer is then offline (not retired) with its binding intact, the reserved pane is left as a shell in the same window so the window survives, and the hint names that pane. The CLI prints the hint and `manual` and exits 1. Before the signal, a failure or cancel removes the reserved pane. `last_known` is probed after this cleanup. A `register` failure is not a manual relaunch: the runtime was launched in `new_pane_id` and may still be starting; inspect that pane, since a second launch would run two runtimes on one session. A `wait` failure means the old runtime was signalled but had not exited when the wait ended; it may still exit.

**Execution fence.** Just before the old runtime is signalled (or its pane killed), restart records that execution's pane and pid, so an exit posted while the signal is still being delivered is covered. The fence is removed again if the signal fails or the old runtime is still alive when the wait ends (its later death is genuine). Once the signalled runtime has exited it stays, whether or not a replacement launches, so the stopped runtime's own exit posts cannot retire a peer that is waiting for its replacement or for a manual relaunch. Hook version 2 offline posts carry `pane_id` and `agent_pid`; a post matching both is ignored for that `peer_id` and journaled as `peer_restart_offline_ignored` with the `restart_id`. A post matching only one of them, or carrying neither, is processed normally. Fences are kept in memory, so a daemon restart clears them.

**Codex app-server peers.** The codex bridge's socket outlives the TUI (the thread stays loaded in the app-server), so restart leaves it open through exit and closes it right after launch. The bridge then re-registers the thread, consuming the spawn hint the launch left for that `peer_id`, and registers from the new pane. A newly spawned thread takes the spawn hint for its pane when exactly one tmux pane runs codex in its project, not the oldest hint queued for the project. So a spawn into a project where an earlier spawn's pane has since closed still registers from its own pane and receives its opening message. When the bridge finds no such single pane, the thread takes the oldest hint whose pane still exists, as that pane's own server reports it. The daemon launches App Server Codex spawns into one project one at a time: each waits until the previous one's runtime has registered on its pane, or its pane is gone, so that oldest hint is the starting thread's own. (A restart does not wait here. When it resumes a thread, its hint names that thread and no other takes it; hooks-only Codex claims by its own pane and does not wait.) The wait ends early when that pane closes, and lasts at most 25 seconds (under the relay's default request budget), after which the spawn is refused with 409 `codex_spawn_pending` (an earlier spawn stuck at a first-run prompt). A hint whose pane is gone is dropped as it is read. When the pane it finds has no hint, the thread takes the oldest rex block's hint, because the scan cannot see rex blocks. The `repowire mcp` shim the app-server starts for the resumed thread runs outside tmux and leaves that hint queued. The bridge sends tmux evidence only for the pane it registers from. A thread's tmux pane registers on no tmux server, so `kill` closes the peer and leaves the pane, and `restart` asks to rehook first: neither the hint nor the scan (a codex process in a pane of the thread's path, which another thread of that path also matches) shows that this thread runs there. A scanned pane on another tmux server than the hint's is not the hint's pane, even with the same id. If the bridge's pane is rejected as no longer live and no hint is waiting, it drops that pane and its evidence and registers without one instead of retrying it. The app-server runs the shim from the path `repowire setup` wrote into `~/.codex/config.toml`, so re-run setup with the upgraded binary. A `register` failure on such a peer names the pane the bridge is still registering, with a pointer to `~/.repowire/codex-bridge.log`.

**Deliveries.** After exit the daemon marks the peer offline and closes the old socket, so notifies and asks sent while the peer is between runtimes are queued and replay when the replacement's ws-hook connects. A delivery in flight at the moment of exit is not reported delivered: when its socket closes before the hook acknowledges it, a notify is queued for the replacement and an ask fails, and a frame whose socket is replaced by a newer connection is sent again there. When frames were awaiting acknowledgement at exit, the result's `warnings` say so. The "you were restarted" notify is sent only after the new socket is up. Open asks involving the peer stay open under its `peer_id`; the result's warnings say so.

**Control.** `--no-wait` returns `in_progress` at once; `--status` shows the latest result (also under `restart` in `peers describe`); `--cancel` cancels an in-flight restart and returns after the run finishes or about half a second, whichever is first, with the state it had reached. A signal cannot be taken back: a cancel after it sets `cancel_requested`, launches nothing, and keeps observing the old runtime's exit up to the 20s wait bound before reporting the final state (`--status`). On daemon shutdown, restart intake is closed and in-flight restarts are cancelled and waited for up to 3s before the HTTP drain; shutdown then proceeds, and a run still inside a (bounded) tmux call may lose its final journal event. Restart is same-host only.

`peers doctor` is the operator-facing counterpart to automatic lazy repair. It runs lazy repair first, re-resolves the peer, then reports registry identity, inbound reachability (WebSocket connection, tmux pane existence, pane hook metadata, agent pid liveness), pending ask state, and any detected contradictions. `tmux_pane_exists` is null, with `tmux_error`, when tmux did not answer for the pane; that is not `PANE_MISSING`. While the daemon's own tmux server is not identified (its discovery got no answer, or tmux says none runs), `tmux_server` and `tmux_pane_exists` are null and `tmux_error` says why: the pane's server is unknown, not another. Contradiction codes: `ONLINE_BUT_NO_WS` (never for a peer that lives in the daemon, such as the human, which has no WebSocket to have), `PANE_MISSING`, `AGENT_PID_DEAD`, `HOOK_PEERID_MISMATCH`, `WS_PANE_MISMATCH` (warning), `STALE_PENDING_ASK` (warning), `NOT_RESTARTABLE` (warning: `peers restart` would fail at prepare), `RESTART_DEFAULTS` (info: restart would default some inputs), `NEEDS_MANUAL_RELAUNCH` (the last restart failed after the old runtime exited; the detail is the command to run), `CODEX_NOT_ON_APP_SERVER` (a Codex peer the codex bridge did not register while Codex uses the App Server transport, so it cannot receive; see [Codex](../use/features/connect-codex.md)), `HOOK_REFUSED` (the daemon refused this peer's ws-hook because its agent was not running in its pane, and the hook exited; see [Ghost peers](../troubleshooting/ghost-peers.md)), `HOOK_HANDOVER_STALLED` (warning: a new ws-hook was started for the peer over 30 s ago and has not connected, so the older one still holds its socket; `peers rehook --apply` starts another). Local-only probes (tmux, hook metadata, pid) degrade to `unavailable` for peers on a different machine than the daemon. The command exits non-zero when any error-severity contradiction is present, so it is usable as a health gate. `--json` emits the raw report. `--fix` attempts a non-destructive `peers rehook --apply` when an inbound-down contradiction (`ONLINE_BUT_NO_WS` / `PANE_MISSING`) is found.

`peers rehook` re-establishes a peer's inbound ws-hook **without killing the pane or the agent** — the non-destructive recovery for the "registered/online but inbound delivery is dead" case. It is same-host only (the daemon cannot spawn a ws-hook into a foreign pane) and gated by spawn-ownership proof or live tmux pane evidence. It pings an existing connection first and never disconnects a ping-healthy peer (reports `already_healthy`). When the pane must be proven by live evidence and tmux does not answer for it, or tmux did not say which server is the daemon's, rehook answers 503 `tmux_unavailable` and changes nothing; retry once tmux answers. `pane_not_live` is kept for tmux saying no server runs. It defaults to a dry-run report; pass `--apply` to act. If the pane hook metadata names a stale peer id/display name (`HOOK_PEERID_MISMATCH`), rehook rewrites that metadata to the registry identity, drops the stale birth certificate, starts a fresh ws-hook, and reports `reconciled_hook_metadata`. A rehook hands the pane over rather than signalling the running hook: the new hook presents a one-time hook epoch, and when it connects the daemon closes the old hook's socket and ignores that hook's offline report. Against a daemon too old to issue an epoch, the old hook is stopped only when its pid record names this tmux server and its start time and command still match; a prior hook alive but unproven leaves the respawn a no-op and the response reports `respawn_skipped_pid_alive_or_contested`. A peer whose tmux server is another one than the daemon's is refused with `foreign_tmux_server`. For a destructive restart use `peers restart`.

A pane id names a pane only within its tmux server, so `kill` and `restart` act only on a pane of the daemon's own tmux server: a peer recorded on another server is refused with `foreign_tmux_server`, and one recorded with no server (a hook from an earlier version: see [After upgrading](../troubleshooting/hooks.md#after-upgrading-repowire)) with `rehook_first`, which `peers rehook --apply` clears. `peers list` tags a peer whose hook handover has stalled `[hook-handover-stalled]`, and redirected TSV appends a `handover_pending_since` column and, last, `label`: the name a person reads for the peer. Interactive output prints a session's own title on a line under its row (`└ Fix: the login flow`); the NAME column stays the address.

A running ws-hook keeps the code of the binary it started with, so after an update, a hook whose build differs from the daemon's is `stale_binary`, even when healthy. `peers rehook --stale` lists every such hook; `--apply` replaces each one whose pane is proven this peer's and whose own metadata names it (a few seconds without inbound delivery each), and reports any it could not. `repowire update` names this command when stale hooks remain. `repowire rehook` is short for `repowire peers rehook`.

## `repowire spawn`

```bash
repowire spawn PATH [--backend BACKEND] [--profile PROFILE] [--circle CIRCLE] [--container tmux|rex] [-m MESSAGE] [--session ID]
```

`spawn` starts a tmux-backed peer through the daemon `/spawn` route using the configured `daemon.spawn.commands.<backend>` command. Inside a tmux pane or a rex block it discovers the current session or window according to `daemon.circle_boundary`; window mode also forwards the current pane (or block) internally so the daemon can place the new peer in that window. There is no separate window flag. Outside both, pass an explicit circle in session mode; window mode requires tmux or rex window evidence. Pass `--profile NAME` to append args from `daemon.spawn.profiles.<backend>.<name>`, such as a faster or more capable model selection. `--command` remains accepted as a deprecated explicit override and bypasses daemon registration/profile resolution. `-m MESSAGE` is an opening prompt: the daemon holds it until the spawned peer connects, then notifies it from your peer identity (the response's `seed_state` is `awaiting_registration`). A runtime waiting at a first-run prompt (trust this folder) registers only once it is answered, so the message is held for up to 30 minutes, and a spawning peer is notified after 90 seconds without registration. Outcomes are journaled as `spawn_seed_waiting`, `spawn_seed_delivered`, and `spawn_seed_failed` events. With `--backend antigravity`, `--session ID` adopts an existing agy conversation instead of starting one; PATH must be its directory ([Adopt a conversation](../use/features/connect-agy.md#adopt-a-conversation)). `--container tmux|rex` opens this agent in that container instead of [`daemon.container`](configuration.md#daemoncontainer), which it does not change. Without `--container` the spawn goes into the container its circle's live agents on this host all run in. A circle can span containers; same name = same circle. When they run in both, or the circle has none, an agent spawned from inside a rex block opens in rex, but only when that block is held by a live registered peer (the spawner, when one is named) and rex reads it live now: `$REX_BLOCK` alone is not enough. Otherwise it uses `daemon.container`. A window-boundary spawn goes into the current or named window, in its container; a `--container` naming the other one is refused (`container_mismatch`). The CLI asks the daemon first, so a daemon older than the choice refuses `--container` instead of ignoring it. In a Codex thread's shell the CLI sends no rex block (see `send`), so pass `--container rex` there.

## `repowire send`

```bash
repowire send TO[,TO...] MESSAGE [--expect-reply | --wait [--timeout SEC]] [--cc NAME,...] [--in-reply-to ID] [--circle C] [--json]
repowire send --forward MESSAGE_ID TO [--note TEXT]
```

`send`, `reply`, `send --forward` and `inbox wait` are the [mail verbs](mcp-tools.md#mail). The sender is this agent's peer unless `--from-peer` names one: in a shell a Codex thread runs (`CODEX_THREAD_ID`), that thread's peer, else the tmux pane's or rex block's; outside all of them it is the `repowire-cli` admin identity. The thread comes first because a Codex App Server thread has no pane, and a pane it inherited may be another agent's. In a Codex thread's shell the place is `$TMUX_PANE` alone, and its agent is the caller only when it is that thread: a Codex peer whose runtime session id is `$CODEX_THREAD_ID`. Any other agent there (the one that started the thread, say) is refused with a hint to name the peer explicitly, so the thread cannot read that agent's mail or answer as it; `spawn -m` stops on the same refusal rather than send unattributed. A rex block the thread inherited is not used. `peers whoami --register` from a thread's shell registers the thread without the pane, since claiming a pane another agent holds could detach that agent. With `--backend codex` the thread is the new peer's runtime session, and the certificate the daemon answers with is recorded under the thread, as the Codex bridge records a bridged thread's; the thread's shells then name that peer as their caller. Otherwise it prints the peer id to pass with the flags. Commands that need a sender resolve their pane or block to its registered `peer_id` and fail with a registration hint rather than create another identity.

`--expect-reply` opens a thread to wait on; `--wait` expects a reply and blocks until it arrives. A recipient on another machine whose delivery is uncertain is printed with its note (`(uncertain): … do not resend; wait on the thread`), and with `--wait` the note goes to stderr as `warning: … (thread ID)` before the wait starts, so an interrupted wait can resume with `inbox wait ID`. `reply` prints the same `warning:` when its new mail's delivery is uncertain. `--forward MESSAGE_ID` hands a message you received to a better-placed peer instead of sending a new one: an open ask moves, and its reply still reaches the original asker (see [hand-off](../concepts/message-types.md#hand-off-forward)). When it moves to another machine and that agent's connection ends before it confirms, the command prints `warning: delivery to … is uncertain; do not delegate again`: the ask is not sent again, so do not forward it again.

## `repowire reply`

```bash
repowire reply MESSAGE_ID MESSAGE [--peer NAME | --human] [--json]
repowire reply MESSAGE_ID --option ID [MESSAGE]
repowire reply MESSAGE_ID [REASON] --withdraw
```

Replies as whoever `inbox` would show: in a Codex thread's shell, as the thread's peer; in a tmux pane or rex block an agent registered, as that agent; at a plain terminal, as you, through the [human inbox](../concepts/human-inbox.md). On an open ask you hold, the reply answers it; on anything else it is a new message to the sender. `--peer` replies as that agent and `--human` as you, wherever you run it. `--option` picks an option of a structured question, and `--json` prints the daemon's answer, either way. To decline, reply with the reason: nothing needs closing, so a plain reply is the whole answer. As an agent, a reply on a message it sent adds to that thread and closes nothing; `--withdraw` withdraws it instead, with the rest of the line as the reason (see [`reply`](mcp-tools.md#reply)).

## `repowire inbox`

```bash
repowire inbox [--peer NAME | --human] [flags]
repowire inbox read ID [--peek] [--json]
repowire inbox wait THREAD_ID|MESSAGE_ID [--timeout SEC]
repowire inbox send [@PEER] TEXT
repowire inbox forward ITEM_ID @PEER [NOTE]
```

Your mail. The first line names whose it is (`Inbox: worker-claude-code`, or `Inbox: you`). In a tmux pane an agent registered, it is that agent's messages, addressed by its `peer_id`; `REPOWIRE_PEER_ID`, when set, names the agent first, then a Codex thread's own peer (a failed lookup of it, other than a 404, stops `inbox`); inside a rex block outside tmux, the agent registered to the block (`$REX_BLOCK` on `$REX_SERVER`), except in a Codex thread's shell. At a plain terminal it is the [human inbox](../concepts/human-inbox.md). An agent runtime with no identity that resolves (it sets Claude Code's `CLAUDECODE`, Codex's `CODEX_CI`, `CODEX_THREAD_ID` or `CODEX_SESSION_ID`, OpenCode's `OPENCODE`, Pi's `PI_CODING_AGENT`, or `AI_AGENT`, which several runtimes set: a Codex App Server thread, an agent in a container, an agent in a pane nobody registered) is refused instead, unless `--peer` or `--human` says whose mail to use. In a tmux pane the daemon says no agent holds (a 404), it is also the human inbox, and stderr says `acting as you (human)`. Any other failure to look the pane up (the daemon down, an error) stops `inbox` and `reply` with a hint to pass `--peer NAME` or `--human`, so an agent never reads or answers your mail by accident. `--peer` and `--human` choose explicitly.

- An agent's inbox takes `--unread`, `--from NAME`, `--limit N`, `--cursor C` and `--json`, and prints `older: --cursor C` when there are older messages. See [`inbox` / `read`](mcp-tools.md#inbox-read).
- Your inbox shows what needs you first (every open ask, unpaged), then what is unread. `--needs` shows only the open asks; `--all` lists everything, newest first, and pages with `--limit` and `--cursor`. A line ends with how the item closed when it closed without you (`[Withdrawn by @x: reason]`, `[Expired]`, ...). An item whose delivery to an agent on another machine is uncertain ends with its warning in brackets (which delivery, and what not to do again); `inbox read --human` prints its `warning:` line, and `reply --human` prints one, with the sent item's id to check it by (`inbox read --human --peek ID` leaves it as it is), when its reply's delivery is uncertain. The message is not sent again, so do not resend it (#1441). Read and replied state is shared with Telegram and every other surface.
- `read ID` prints one message or item and marks it read; `--peek` leaves it unread. Your items also list each surface's push outcome.
- `wait` blocks for the reply to a send that expects one.
- `send` and `forward` act as you, through `POST /conversation`: `send` messages the orchestrator, or `@PEER`, and is tracked until the agent answers, waiting for an agent that is offline. `forward` passes an item on: an open ask you hold moves to `@PEER` (its answer still goes to the asker, and you get a copy); anything else is sent on, quoted, as a new message.

## `repowire orchestrator`

```bash
repowire orchestrator init [--force]
repowire orchestrator diff
repowire orchestrator update
repowire orchestrator start [--runtime RUNTIME] [--profile PROFILE] [--circle CIRCLE]
```

`init` renders the orchestrator workspace and skill pack embedded in the Go
binary; `--force` first moves the current workspace to a timestamped backup.
`diff` reports Repowire-owned template files that differ or are missing.
`update` takes this release's templates: each differing template is renamed to
`FILE.bak.<UTC timestamp>` before the shipped file is written, missing ones are
added, and the skill links are refreshed. Templates are `AGENTS.md`,
`orchestrator.yaml.example` and everything under `.agents/`; `BOOTSTRAP.md`,
`SOUL.md`, `comms.md`, `projects.md`, `memory/` and `orchestrator.yaml` are
yours and are never written. `repowire setup` and `repowire update` print a
one-line hint when the workspace's templates have drifted. Restart the
orchestrator afterwards so it reads the new files.
`start` selects an installed runtime (Pi first when its Repowire extension is
installed), uses `--circle`, the configured circle, or the current tmux
session/window boundary in that order, and spawns with `role=orchestrator`. Outside tmux, a circle must
be chosen explicitly or configured; Repowire never invents one.

### `repowire orchestrator persona`

```bash
repowire orchestrator persona list
repowire orchestrator persona show [NAME]
repowire orchestrator persona path [NAME]
repowire orchestrator persona use NAME
repowire orchestrator persona clear
```

Manage orchestrator persona `SOUL.md` files. Repowire resolves personas from
`~/.repowire/orchestrator/personas/<name>/SOUL.md` first, then
`~/.repowire/personas/<name>/SOUL.md`. `use` writes the workspace active marker,
then points `~/.repowire/orchestrator/SOUL.md` at the resolved persona file.
The orchestrator template references that stable shim with `@SOUL.md`. Persona
context is identity guidance, not a permission policy.

## `repowire advanced`

The commands most people never need. Each is `repowire advanced NAME`; the old top-level name works for one release.

### `advanced jobs`

```bash
repowire advanced jobs create TITLE [--kind KIND] [--prompt TEXT | --prompt-file PATH] [--assigned-peer PEER] [--path PATH --backend BACKEND] [--profile NAME] [--due-at TIME | --cron EXPR] [--process-scope per-fire|persistent] [--continuity resume|fresh] [--result-surface NAME] [--json]
repowire advanced jobs run JOB_ID [--json]
repowire advanced jobs retry JOB_ID [--json]
repowire advanced jobs list [--state STATE | --group GROUP] [--owner PEER_ID] [--created-by PEER_ID] [--session SESSION_ID] [--circle CIRCLE] [--view full|summary] [--limit N] [--cursor CURSOR] [--all] [--json]
repowire advanced jobs runs CALENDAR_ID [--limit N] [--cursor CURSOR] [--json]
repowire advanced jobs show JOB_ID [--json]
repowire advanced jobs update JOB_ID --state STATE [--attempt-id ATTEMPT_ID] [--reason REASON] [--phase PHASE] [--note NOTE] [--result-summary TEXT] [--json]
repowire advanced jobs cancel JOB_ID [--requested-by PEER_ID] [--reason REASON] [--json]
repowire advanced jobs result JOB_ID [--json]
```

Create, run, retry, and inspect daemon-owned tracked work records. Jobs are
durable control state in `state.db`; they can exist without a live peer, ask
thread, schedule, or session. Creating a one-shot job persists an execution
spec but does not dispatch it until the daemon runner reaches `due_at` or you
call `repowire advanced jobs run JOB_ID`.

A bare `jobs list` prints a summary that fits any store: the active jobs, then those that need you (failed or unavailable in the last 7 days), each group's first 50 in the summary view, and under `more` the commands for the rest. With a filter (`--state`, `--owner`, ...) it prints the complete list unless it is asked for a page; a complete list larger than 8 MiB is refused by the daemon (413 `list_too_large`), so page it. `--limit` or `--cursor` prints one page, newest first, with `next_cursor`. `--all` follows `next_cursor` and prints one merged list. `--group` picks a list view (`all`, `attention`, `active`, `recurring`, `closed`); see [Jobs list views](http-api.md#pages). An older daemon that does not page answers with its complete list, which `--all` and `--limit` accept and `--group` refuses (it was never applied). A response the CLI cannot read whole (over 16 MiB, or not JSON) is an error, never an empty result.

`jobs runs CALENDAR_ID` prints one bounded page of recorded occurrences belonging to that exact recurring template, through [`GET /jobs/{calendar_id}/runs`](http-api.md#recurring-job-run-history). It defaults to 12 rows; `--limit` is clamped to 1–100. Pass `next_cursor` back as `--cursor` for the next page. Rows use the existing summary shape with `scheduled_due_at` and `timestamp_basis`; no title matching, status-detail fan-out or complete-history metrics are inferred. Cancelled templates remain readable; missing templates return 404.

Pass `--cron` instead of `--due-at` to create a recurring durable job template.
`--due-at` accepts the same one-shot time forms as `repowire advanced schedule`
(ISO-8601 or compact relatives such as `10m`, `1h`, or `in 30s`). `--cron`
uses the same five-field cron syntax and aliases as schedules (`@daily`,
`@hourly`, and so on). The returned id starts with `cal-`. The daemon
materializes each due calendar template into a normal child `work-` job and
then dispatches that child through the same runner. Missed recurring fires
coalesce into one child occurrence before the next future fire; Repowire does
not backfill a flood of missed runs. Cancel a `cal-` id to stop future child
creation. Existing child jobs are not cancelled automatically. Recurring Codex
jobs preserve the latest observed runtime binding for the same calendar/path
and can launch `codex resume <runtime-session-id>` when compatible resume
metadata exists; otherwise the runner falls back to normal spawn behavior.
Unassigned path/backend jobs default to `process_scope=per_fire`: each run uses
a daemon-spawned or backend-resumed executor process, and terminal completion
releases that process. Reused persistent executors and explicitly assigned peers
are left alive.
One-shot jobs default to `continuity=fresh`; recurring jobs default to
`continuity=resume` so the next fire uses the backend-native runtime session id
when available. Pass `--continuity fresh` on recurring jobs to start each fire
without backend-native resume, or `--process-scope persistent` for the older
live-peer reuse behavior.

Use `--assigned-peer` for an exact peer id/name. Ambiguous display names are
rejected before persistence. Without an assigned peer, pass `--path` and
`--backend` (plus optional `--profile`) so the daemon can reuse a live matching
worker, resume a recorded Codex runtime when available, or spawn a worker
through the same guardrails as `/spawn`. Delivery is mail that expects a reply; a reply is only
receipt, and workers should first mark receipt/start with the current attempt
id, for example `repowire advanced jobs update JOB_ID --state running --attempt-id
ATTEMPT_ID`, then complete with a terminal update using the same attempt id.

Agent folders are a convention, not a registry. For standing workers such as a
daily brief, create a folder with runtime instructions (`AGENTS.md` for Codex,
`CLAUDE.md` for Claude Code, or both via symlink/copy), then target it with
`--path <folder> --backend <runtime>`. `--result-surface` is metadata only in
this slice; the daemon does not automatically send email, Telegram, or
dashboard notifications from it.

Jobs commands are script-safe: daemon connection failures, missing jobs, and
HTTP errors exit non-zero. Pass `--json` when scripts need the status, list, or
result payload.

### `advanced schedule`

```bash
repowire advanced schedule self WHEN_OR_CRON TEXT [--cron] [--kind notify|ask] [--circle CIRCLE]
repowire advanced schedule create TO_PEER WHEN_OR_CRON TEXT --from-peer FROM_PEER [--cron] [--kind notify|ask] [--circle CIRCLE]
repowire advanced schedule list [--from-peer FROM_PEER]
repowire advanced schedule delete SCHEDULE_ID
```

Create one-shot or recurring scheduled mesh messages. Without `--cron`, `WHEN_OR_CRON` may be ISO-8601 or a relative time like `10m`, `1h`, or `in 30s`. With `--cron`, it is a five-field cron expression or alias such as `@hourly`, `@daily`, `@midnight`, `@weekly`, or `@monthly`.

`schedule self` targets the current CLI peer identity by default and is the easiest way to wake the same session later. `schedule create` targets another peer and requires `--from-peer` so the daemon knows who the scheduled message is from. `--kind ask` opens an ask thread when the schedule fires; `notify` is fire-and-forget.

### `advanced session`

```bash
repowire advanced session resume REPOWIRE_SESSION_ID [--dry-run] [--profile PROFILE] [-m MESSAGE] [--json]
```

`session resume` starts a detached durable Repowire session using the backend's
native resume command. By default it acts; pass `--dry-run` to only validate
that the captured runtime session id is safe to resume. It uses the same
resume-safety check as `peers restart` and jobs, so active sessions, missing
runtime ids, unsupported backends, and stale ids whose local session file is
gone fail loudly with a non-zero exit instead of starting fresh. `-m MESSAGE` is held until the resumed runtime registers on its pane, then delivered to it as ordinary mail (like a restart's message, not a spawn brief); the result reports it as `seed_state`.

### `advanced share`

```bash
repowire advanced share PEER_NAME [--rw] [--ttl SECS]
repowire advanced share --list
repowire advanced share --revoke SHARE_ID
```

Generate a shareable browser link for a running peer. Requires relay (`repowire
setup --relay`). The link is served by the relay and requires no Repowire
installation to open.

| Flag | Description |
|---|---|
| `PEER_NAME` | Display name of the peer to share. Required — use `repowire peers list` to see registered peers. |
| `--rw` | Read-write link; viewer can inject asks. Default is read-only. |
| `--ttl SECS` | Link lifetime in seconds (> 0). Default: 30 days. |
| `--list` | Show all active share links for this daemon. |
| `--revoke SHARE_ID` | Revoke a share link immediately. |

The command prints the share URL and the `share_id` needed for revocation.

Links are scoped to one peer. The relay invalidates all links when it restarts.

### `advanced wire`

```bash
repowire advanced wire                                   # same as `wire ls`
repowire advanced wire ls [--stuck] [--circle C] [--peer P] [--kind ask|notify] [--state S]
                 [--since 24h] [--limit N] [--cursor C] [--json]
repowire advanced wire show THREAD_ID [--json]
```

The operator's view of ask and notify threads across every circle, from `GET /wire/threads`, newest activity first: who asked whom, who holds each ask now (and who held it before, after a delegation), its state, its age, the holder's assistant turns since it was assigned, and stuck signals. `--since` takes a duration (`90m`, `24h`) or days (`7d`). Pages follow latest activity, so a thread that gets new activity while you page can move ahead of the cursor (skipped) or show twice.

It is metadata only: no message text, delegation notes or reasons. For a thread's message text, the operator still has `repowire advanced trace`. Display names are agent-chosen and printed with control characters removed. A party the daemon no longer knows is printed as `@name(gone)`, with the last display name its thread recorded, or its `peer_id`; that name is historical, not an address. A thread id that is not plainly printable is shown as an `h-` alias, which `wire show` accepts. `wire show` prints one thread's envelope and its stage timeline (`seq`, `at`, `stage`, `status`, `peer`, `close_reason`), oldest first. An ask's timeline includes how each of its queued copies left the queue (`dequeued` when handed over; `expired`, `lost` or `dropped` when not, including a copy dropped because its ask closed or moved while it waited; a copy of an ask already closed reads `dropped` with reason `ask_settled` rather than `expired` or `lost`, and a Stop drain withheld because its peer stopped taking input adds `dropped` with reason `peer_not_addressable`). Only a drop for `queue_cap` or `peer_not_addressable` is a failed stage; a drop because the ask moved, closed or was already settled is not, with `peer` the holder the copy was for; for an ask whose asker was warned `undelivered`, the timeline has an `undelivered` stage (failed, `peer` the holder) and `repowire advanced trace` shows its `queue_outcome`.

- **States** of an ask: `sent`, `queued`, `deferred` (its holder is busy or unreachable, or it waits in an ACP agent's inbox behind the current turn; read from the delivery queue, so it holds only while the holder still has a takeable copy), `unconfirmed` (it was deferred, but the holder's queued copy is gone with no delivery recorded: it may have expired or been dropped, or reached the holder on a replay that returns no receipt; the ask stays open), `delivered` (to the current holder), `delegated`, a close reason when closed (`acked`, `declined`, `answered`, `cancelled`, `expired`, `send_failed`, ...), `undelivered` while the ask stays open but its holder's queued copy expired, was replayed 5 times and never taken, or was dropped by the per-peer cap (the asker was warned; a late reply still closes it as usual; the state clears once a reminder reaches the holder), or `unknown` when the daemon lost the open ask without recording its close. A notify is `sent`, `queued` (waiting in the delivery queue for an offline recipient), `dequeued` (the queue handed it to the reconnected peer; not a receipt), `expired`, `lost` or `dropped` (left the queue undelivered: its TTL passed, it was replayed 5 times and never taken, or the per-peer cap or a peer that cannot take input removed it; the conversation view reads each of these "not delivered"), `delivered`, `failed`, `remote_<outcome>` across machines, `remote_uncertain` (your own mail to another machine whose confirmation was lost: it may have landed, is never sent again, and is not open; it reads `delivered` once its recipient reads it), or `unverified` (sent on a transport that returns no receipt, sent with its receipt lost so that it may or may not have landed, or queued before the queue recorded its outcomes).
- **Stuck signals**, computed when read, never on a timer, with thresholds under [`wire.stuck`](configuration.md#wire): `ignored` (the holder is online and took `ignored_turns` turns since the ask was assigned to it), `slow` (no holder turn `slow_minutes` after assignment), `holder_offline`, and `undelivered` (a notify queued `undelivered_minutes` ago).
- **`protected`** names why a thread is protected, or `-`: a party, now or as recorded when the thread was created or moved, is the `human`, a `service` surface, `private` (its wire visibility, below) or unknown to the daemon (`unknown_party`); or the thread was recorded without its parties (`no_provenance`).

```bash
repowire advanced wire reassign THREAD_ID PEER --reason "better fit"   # move an open ask
repowire advanced wire nudge THREAD_ID [--note "any news?"]           # remind the holder (once per 10 minutes)
repowire advanced wire cancel THREAD_ID --reason "no longer needed"   # close it; the asker gets the reason
```

```bash
repowire advanced wire visibility PEER visible|private               # set a peer's wire visibility
```

A peer's wire visibility is `visible` by default. `private` protects every thread it takes part in, earlier ones included: the wire view still shows the envelope, never the text. It is kept per `peer_id` across daemon restarts, and dropped when the `peer_id` is closed for good; a session that comes back under a new `peer_id` sets it again. A closed peer's threads stay protected, since a party the daemon no longer knows protects them.

These are the operator's actions ([HTTP API](http-api.md)), and only the operator's: an agent moves work with `forward` and withdraws its own ask by closing it. They need `daemon.auth_token`: the CLI sends it, and the daemon accepts nothing else for them. A reassign tells the old holder and the asker; a cancel tells the holder and gives the asker the reason as the ask's outcome.

### `advanced trace`

```bash
repowire advanced trace TRACE_ID [--json]
```

Shows the recorded delivery stages for one message — an ask (use its `correlation_id`) or a notify (use its `delivery_id`, returned in the `/notify` response). Stages are ordered (`created → resolved_peer → routed → websocket_sent → thread_input_accepted → … → acked → closed`, plus failure stages `resolve_failed`, `no_connection`, `send_failed`, `injection_failed`). Messages to the human peer record `inbox_stored`, then one `surface_pushed` or `surface_failed` per surface, and later `inbox_read` / `inbox_replied`; a `surface_failed` makes the command exit non-zero even though the item is stored. `thread_input_accepted` means a native Codex thread or Claude inbox accepted the input; `injection_failed` records a failed/rejected receipt; `websocket_sent` with `verified: false` means no receipt came back, so the outcome is unknown: the message may or may not have landed (`error: receipt_lost` when the connection or the sender went away first). A failed notify's `error` is a fixed reason such as `inbox_full` or `unknown_peer`. Historical ledgers may contain `pane_injected` from releases that supported tmux keystroke delivery. This reads the local delivery trace ledger (`GET /traces/{trace_id}`), which keeps stages for `retention.records_days` and their message text for `retention.content_days`; older text shows `content_expired`. Currently covers ask and notify (HTTP `/notify` and MCP `notify_peer` alike), plus broadcasts stored in the human inbox; query and agent broadcast terminal stages are not yet traced. Exits non-zero if any stage failed.

### `advanced why`

```bash
repowire advanced why [COMMIT] [--json]
```

Replays the mesh conversations behind a commit. Run `repowire setup --git-hooks` in each repository to install a native Git `prepare-commit-msg` hook. It adds one `Repowire-Thread: <correlation_id>` trailer per closed ask involving the committing pane’s registered peer since that repository’s HEAD commit, plus a `Repowire-Session: <repowire_session_id>` trailer. This works across agent backends that inherit the registered tmux pane; Git supplies the actual repository context, including `git -C` and linked worktrees. No shell commands are rewritten.

The hook preserves messages already carrying Repowire attribution and skips reused messages (`--amend --no-edit`, `-c`/`-C`), merge/squash messages, and rebase/cherry-pick/revert replay. An amend with a fresh `-m` message is treated as a new message. Empty messages stay empty. Missing identity, disabled configuration, or unavailable history leaves the message unchanged; operational errors warn without blocking the commit. Trailers are prepared before the editor opens and can be edited by the author.

For an existing hook or hook manager, add `repowire hook prepare-commit-msg "$@"` to its `prepare-commit-msg` entry point. Setup never overwrites an existing hook or changes `core.hooksPath`. Remove the generated hook to turn trailers off. Re-run ordinary `repowire setup` when upgrading from the Bash-rewrite version to remove its obsolete PreToolUse registration.

`why` reads those trailers with `git log --format=%(trailers:...)` (defaulting to `HEAD`), fetches each thread from the delivery trace ledger (`GET /traces/{correlation_id}`), and prints who asked what and how it closed. A thread missing from the ledger prints an error line instead. Outside a git repository, or for a ref git cannot resolve, it exits non-zero with a clear message. Plain git works too: `git log --format='%h %s%n%(trailers:only)'` lists the trailers without the daemon.

### `advanced container`

```bash
repowire advanced container report [--since 7d] [--db PATH] [--json]
```

This command summarises the exit-watch soak (`rfcs/agent-container.md`, step 2) for the given window (default 7 days; `all`, `36h` or an RFC-3339 time also work). Every tmux offline signal for a spawned peer (`pane_died`, `session_closed`) is checked against the agent's own process. The report shows:

- **confirmed:** the agent had exited.
- **refuted:** the agent was still running and did not exit within 5 seconds, which makes the signal a spurious offline.
- **dying:** the agent was still running but exited within 5 seconds (it briefly outlived its pane), so the signal was not spurious.
- **unknown:** there was no identity to compare.
- **unwatched:** no watch was armed for the peer, which is a coverage gap.
- **exits observed:** the agent exits the watch saw, including how many it saw before tmux offlined the peer.
- **each refuted or dying signal:** listed with its peer, pane, pid and how long after the signal the agent exited.

It reads `state.db` read-only, so it is safe to run beside the daemon.

### `advanced memory`

```bash
repowire advanced memory path [--scope SCOPE] [--project NAME] [--persona NAME]
repowire advanced memory list [--scope SCOPE] [--project NAME] [--persona NAME]
repowire advanced memory show SLUG [--scope SCOPE] [--project NAME] [--persona NAME]
repowire advanced memory search QUERY [--scope SCOPE] [--project NAME] [--persona NAME] [--all]
repowire advanced memory write SLUG --body BODY [--scope SCOPE] [--project NAME] [--persona NAME] [--type TYPE] [--description TEXT] [--append|--force]
```

Inspect and explicitly write filesystem-backed mesh memory under
`~/.repowire/memory/`. The CLI resolves scope directories, lists Markdown memory
files, prints a memory by slug, searches memory text, and writes one curated
memory at a time. It never auto-writes from hooks, transcripts, scheduler jobs,
or daemon side effects.

Scopes are `global`, `user`, `project`/`projects`, `persona`/`personas`, and
`orchestrator`. When omitted, the default is `orchestrator` inside the
orchestrator workspace and `user` elsewhere. Project scope defaults to the
current directory name unless `--project NAME` is passed. Persona scope uses the
active orchestrator persona when one is set, or `--persona NAME`.

`write` creates `<slug>.md` with frontmatter (`name`, `description`,
`metadata.type`, `metadata.updated_at`) and refreshes the scope `MEMORY.md`
index. Existing memories are protected by default; pass `--force` to overwrite
or `--append` to add to the current body.

Approval is a product contract, not extra CLI magic in this slice: proposed
memory writes must show a user-visible full-file or unified diff before someone
runs `repowire advanced memory write`. Rejections leave files unchanged; edited
proposals need a fresh diff before write.

### `advanced agents`

```bash
repowire advanced agents create NAME [--path PATH] [--backend BACKEND] [--force] [--json]
```

Scaffold a local worker folder for durable jobs. By default, the folder is
created at `.repowire/agents/<name>` under the current Git repo root, or under
the current directory when outside a Git repo. The command creates `AGENTS.md`
as the source of truth, `CLAUDE.md` as a relative symlink to `AGENTS.md`, and a
small `README.md` with a suggested `repowire advanced jobs create ... --path ...`
command.

Agent folders are a convention, not a registry: jobs still target them with
`--path` and `--backend`. `--backend` on `agents create` only fills the
suggested jobs command. The scaffold path is absolute so daemon spawn does not
depend on the daemon's current directory.

### `advanced config`

```bash
repowire advanced config path
repowire advanced config show
repowire advanced config get daemon.port
repowire advanced config check [--file PATH] [--require relay,telegram,slack]
```

`check` is the config half of [`status --check`](#repowire-status).

### `advanced route`

```bash
repowire advanced route show
```

`show` prints the effective routing config, which is what the daemon runs after any degradation: the strategy, recording, shadow arms with their sampling, the timeout, whether service targets are allowed, and each model with whether its key is set (never the key). Below that, under `IGNORED`, it lists every configured setting that is not running, followed by the migration and startup warnings. The daemon reads the config at startup, so a change takes effect after a restart.

The routing config is [`routing`](configuration.md#routing). The offline research tools that lived here (`replay`, `reconstruct`, `decisionbench`) are removed, with their code and the replay-only baseline arms; recorded `route_decision` rows stay in `state.db`.

### `advanced relay`

```bash
repowire advanced relay start [--host HOST] [--port PORT]
repowire advanced relay generate-key [--user-id ID]
repowire advanced relay rotate-key [--overlap DURATION] [--keep-shares] [--revoke-devices] [--out-file PATH]
repowire advanced relay rotate-key --end-overlap
repowire advanced relay pair
repowire advanced relay devices [revoke KEY_ID]
```

Run the hosted relay server, print a new relay API key, rotate this machine's key, or pair a phone.

`rotate-key` replaces this machine's relay key. The relay mints a successor under the same tenant, the command saves it to `config.yaml` and, with `--out-file`, to a new file (mode 0600, refused if it exists), and the running daemon reconnects with it. The key is never printed, only its last four characters. The old key is revoked once the daemon holds the new one; if the daemon cannot take it, the old key is left working for an hour. `--overlap DURATION` (1s to 24h, such as `2h`) keeps the old key working beside the new one, so the owner's other machines, the iOS app and the dashboard can move over; `--end-overlap` ends that overlap early, without making a new key. `--now`, the old opt-in for the immediate revoke, is the default and stays accepted for one release. Share links and OAuth grants made under the old key are revoked, so remote MCP clients ask for consent again; `--keep-shares` keeps both. A key set in the environment is refused: rotate it where it is set. Paired phones keep their own keys through a rotation, and the command lists them; `--revoke-devices` revokes them too. See [Relay key rotation](../troubleshooting/relay-keys.md).

`pair` pairs a phone without showing the relay key (#1143). It prints a QR code and the same one-time code to type (`XXXXX-XXXXX`). The code works once and ends 5 minutes after it was issued. When a device claims it, the command shows where the claim came from first: its IP address, and whether that is the network this computer is on. Then it shows the name the device gave itself, which the device chooses. It asks `Pair this device? [y/N]`; anything but `y` denies it, and so does Ctrl-C. Only an approved device gets a key, its own, under this relay account. `pair` runs only at a terminal (not through a pipe or into a file), and it never prints a relay key. `devices` lists the paired phones (key id, name, when paired, whether connected now); `devices revoke KEY_ID` signs one out at once and stops its notifications. A paired phone's key cannot connect a machine, rotate the account's key or pair another device.

## Old names

The commands before this layout stay for one release, hidden from help. Each runs as it did and prints one line on stderr, for example ``repowire: `repowire peer send` is now `repowire send`; the old name goes in the next release``.

| Old | New |
|---|---|
| `peer list`, `describe`, `whoami`, `restart`, `doctor`, `rehook`, `register`, `unregister`, `prune`, `claim-role`, `delivery`, `asks`, `deliveries` | `peers ...` |
| `peer new` | `spawn` |
| `peer send`, `peer ask` | `send`, `send --wait` |
| `peer forward`, `peer delegate` | `send --forward` |
| `peer reply`, `peer ack ID -m MESSAGE`, `peer decline ID --reason REASON` | `reply`, `reply ID MESSAGE`, `reply ID REASON` |
| `peer inbox`, `peer messages`, `peer read`, `peer wait` | `inbox`, `inbox read`, `inbox wait` |
| `inbox list`, `inbox show`, `inbox reply` | `inbox --human`, `inbox read --human --peek`, `reply --human` (bare, they act as this pane's agent inside one) |
| `doctor`, `config check` | `status --check` |
| `link` | `setup link` |
| `claude`, `codex`, `opencode`, `pi`, `hooks` `install` / `uninstall` / `status` | `setup RUNTIME` / `uninstall RUNTIME` / `status` |
| `service install`, `start`, `restart`, `status`, `uninstall` | `daemon start`, `restart`, `status`, `uninstall` |
| `serve` | `daemon run` |
| `telegram start`, `slack start` | `daemon run telegram`, `daemon run slack` |
| `jobs`, `schedule`, `session`, `share`, `wire`, `trace`, `why`, `route`, `container`, `memory`, `agents`, `config`, `relay` | `advanced ...` |
| `version` | `--version` |

`route replay`, `route reconstruct` and `route decisionbench` are removed. `serve` stays as the name the installed service runs.

## Development

`repowire build-ui` (hidden) builds the Next.js dashboard into the static export the daemon serves at `/dashboard`. Run it after editing files under `web/`.

## See also

- Configuration lives in `~/.repowire/config.yaml`. See [configuration](configuration.md).
- The [MCP tools](mcp-tools.md) reference covers what agents call once the daemon is running.
