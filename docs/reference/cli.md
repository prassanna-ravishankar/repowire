# CLI

The native Go `repowire` command owns setup, daemon operation, hooks, mesh
control, Telegram and Slack peers, and the hosted relay server.

Run `repowire --help` to browse commands and `repowire <command> --help` for
command-specific usage and flags. Shell completions are available through
`repowire completion <bash|zsh|fish|powershell>`.

Interactive peer listings adapt to the terminal width. Redirected output keeps
the stable tab-separated format for scripts and pipelines.

## `repowire setup`

```bash
repowire setup [--git-hooks] [--relay] [--experimental-channels] [--http-mcp] [--update-checks|--no-update-checks] [--no-service] [--non-interactive]
```

One-time install. Detects Claude Code, Codex, OpenCode,
and Pi; wires each available transport; configures `/mcp` plus the stdio identity
shim; and installs the Go daemon as a user service.

Setup uses the SQLite daemon state store. The daemon applies idempotent
migrations on startup, imports legacy `schedules.json`, `events.json`, and
`sessions.json` once, and leaves those JSON files in place for downgrade/export
compatibility. Migrated state is written to `state.db`, not back to those JSON
files.

- `--git-hooks` installs only the current repository’s `prepare-commit-msg` hook; it does not configure runtimes or restart services. Run ordinary setup separately. Existing hooks and custom `core.hooksPath` are left unchanged with instructions for manual integration.
- `--relay` opts in to the hosted relay at `repowire.io`.
- `--experimental-channels` enables the experimental MCP channel / ACP transport for Claude Code (v2.1.80+, claude.ai login, bun).
- `--http-mcp` is accepted for older setup scripts. Normal setup already enables the localhost `/mcp` implementation and generates `daemon.auth_token` if needed.
- `--update-checks` lets `repowire status` and `repowire doctor` check GitHub Releases for newer Repowire versions and suggest `repowire update`. Checks are disabled by default and updates are never auto-applied. Use `--no-update-checks` to turn the check off again.
- `--no-service` skips daemon service installation; run `repowire serve` manually.
- `--non-interactive` skips prompts and uses flag values only.

## `repowire serve`

```bash
repowire serve [--host HOST] [--port PORT] [--relay]
```

Run the daemon in the foreground. Useful for debugging hooks or running outside the installed service. Defaults to `127.0.0.1:8377`.

## `repowire status`

```bash
repowire status
```

Show what's installed, which agents were detected, whether Claude's experimental
channel transport is enabled, and whether the daemon is running.

When `updates.check_enabled` is true, status also reports whether a newer Repowire release is available. It does not upgrade anything.

## `repowire service`

```bash
repowire service install
repowire service start
repowire service restart [daemon|bridge|all]
repowire service status
repowire service uninstall
```

Manage the installed user services. `install` writes and starts the daemon and,
when Codex auto-starts its shared App Server, the Repowire Codex bridge.
`start` starts installed services. `restart` defaults to the routing daemon;
`restart bridge` replaces the adapter; and `restart all` replaces both daemon
and adapter. None of them touch Codex's App Server or live Codex threads. `status` reports installed services. `stop` through
`repowire daemon stop` and `uninstall` stop every service. Prefer these commands
over raw `launchctl` or `systemctl` unless troubleshooting the service manager.

Codex owns its App Server: every Codex TUI starts the shared server when none is
running, and `io.repowire.codex-bridge` only attaches to its Unix socket. On
macOS, `service install` removes the `io.repowire.codex-app-server` LaunchAgent
that earlier releases installed and starts Codex's own server so open Codex
sessions reconnect.

Generated service environments keep normal executable search paths but omit
protected user folders (`Desktop`, `Documents`, `Downloads`, `Movies`, `Music`,
and `Pictures`) and ephemeral Codex shim directories. This prevents an unrelated
PATH lookup from causing macOS Files & Folders prompts under a service's name.

## `repowire doctor`

```bash
repowire doctor
```

Runs the same daemon/runtime/integration report as `status`, then checks the
host prerequisites used by the core (`tmux` and `git`). It exits non-zero when
the daemon is unavailable; missing optional host tools are reported as warnings.

## `repowire config`

```bash
repowire config path
repowire config show
repowire config get daemon.port
repowire config check [--file PATH] [--require relay,telegram,slack]
```

`check` loads a config file (by default the live one) with the daemon's own rules, the same ones `serve` applies at startup ([configuration](configuration.md)). It prints every load warning, then whether relay, Telegram and Slack come up enabled, plus the MCP HTTP and remote tool approval settings. Credentials are reported only as set or unset, and the relay URL as its scheme and host. A warning names the setting and its line, never the rejected value.

A mistyped key in a credential block (`relay`, `telegram`, `slack`) turns that whole block off, so run `check` before upgrading to confirm the new binary reads the config the way the old one did. Exit codes:
- `0`: the config loads.
- `1`: the file is missing or unreadable, or the daemon would refuse it.
- `2`: a subsystem named in `--require` would be off.

## `repowire machines`

```bash
repowire machines [list] [--json]       # the owner's online machines
repowire machines home MACHINE_ID       # make MACHINE_ID the home machine
```

Lists every machine on the relay with what it can spawn and do, and which is home: the machine whose inbox is the human's, where the hosted dashboard and the app go when they name no machine. Home is set by the first machine with an inbox to connect and never moves by itself; `machines home` moves it on purpose. While home is offline the list ends with the sentence every surface shows, "Your home machine, MACHINE_ID, is offline (last seen 5 min ago). Your inbox and messages wait there until it is back.", and the command that moves home on its own line. With the relay off, this machine is the only one listed, and it is home. See [Machines](http-api.md#machines).

## `repowire wire`

```bash
repowire wire                                   # same as `wire ls`
repowire wire ls [--stuck] [--circle C] [--peer P] [--kind ask|notify] [--state S]
                 [--since 24h] [--limit N] [--cursor C] [--json]
repowire wire show THREAD_ID [--json]
```

The operator's view of ask and notify threads across every circle, from `GET /wire/threads`: who asked whom, who holds each ask now, its state and stuck signals. Metadata only, like the orchestrator's [`wire_query`](mcp-tools.md#wire_query) and `wire_show`, which print the same text. `--since` takes a duration (`90m`, `24h`) or days (`7d`). For a thread's message text, the operator still has `repowire trace`.

```bash
repowire wire reassign THREAD_ID PEER --reason "better fit"   # move an open ask
repowire wire nudge THREAD_ID [--note "any news?"]           # remind the holder (once per 10 minutes)
repowire wire cancel THREAD_ID --reason "no longer needed"   # close it; the asker gets the reason
```

```bash
repowire wire visibility PEER visible|private               # set a peer's wire visibility
```

These are the operator's actions ([HTTP API](http-api.md)). They need `daemon.auth_token`: the CLI sends it, and the daemon accepts nothing else for them. A reassign tells the old holder and the asker; a cancel tells the holder and gives the asker the reason as the ask's outcome.

## `repowire peer`

```bash
repowire peer new PATH [--backend BACKEND] [--profile PROFILE] [--circle CIRCLE] [-m MESSAGE]
repowire peer list [--show-offline] [--include-hidden] [--source S] [--all-machines]  # god-view list (all circles, includes caller)
repowire peer describe NAME_OR_ID [--circle C]  # daemon state for one peer
repowire peer unregister NAME_OR_ID         # explicitly close and retire this peer identity
repowire peer ask NAME QUERY [--timeout SEC] [--circle C]  # blocking compatibility ask
repowire peer claim-role orchestrator [--peer NAME_OR_ID] [--circle C] [--force]
repowire peer restart NAME_OR_ID [--circle C] [--fresh] [--dry-run] [--no-wait] [-m MESSAGE]
repowire peer restart NAME_OR_ID --status | --cancel  # latest result / cancel an in-flight restart
repowire peer doctor NAME_OR_ID [--circle C] [--json] [--fix]  # deep diagnostic + contradictions
repowire peer rehook NAME_OR_ID [--circle C] [--apply]         # re-establish inbound ws-hook (non-destructive)
repowire peer prune [--dry-run] [--force]   # confirm, then remove offline peers
repowire peer whoami [--register --backend B --name NAME --circle C --path P]  # read-only identity, or self-register
repowire peer asks [--peer-id ID | --pane-id PANE | --peer NAME] [--direction inbound|outbound|both] [--json]
repowire peer deliveries [--peer-id ID | --pane-id PANE | --peer NAME] [--json]
repowire peer ack CORR_ID [-m MESSAGE] [--from-peer NAME]   # as the sender: closes your own ask, or your notice by delivery or inbox item id (#732)
repowire peer decline CORR_ID --reason REASON [--from-peer NAME]
repowire peer delegate CORR_ID PEER [--note TEXT] [--from-peer NAME]
repowire peer messages [--peer NAME_OR_ID] [--unread] [--limit N] [--cursor C] [--json]
repowire peer read MESSAGE_ID [--peek] [--json]
repowire peer delivery push|pull [--peer NAME_OR_ID]
```

`peer whoami`, `peer asks`, `peer deliveries`, `peer ack`, and `peer decline` are shellable mesh diagnostics. They wrap daemon HTTP endpoints and automatically use the local `daemon.auth_token` when configured. Identity resolves in this order: explicit `--peer-id` → `--pane-id` → `$TMUX_PANE` → `--peer NAME`.

Commands that need a sender identity resolve `$TMUX_PANE` to its registered canonical `peer_id`; they fail with a registration hint instead of lazily creating another runtime identity. Outside tmux they use the explicit `repowire-cli` admin identity.

`peer delegate` hands an open ask to another peer; the reply still reaches the original asker (see [delegation](../concepts/message-types.md#delegation)). `peer messages` lists the messages a peer received (default: this pane's peer); with `--limit` or `--cursor`, it and `inbox list` print `older: --cursor C` when there are older ones, `peer read` prints one (marking it read unless `--peek`), and `peer delivery` switches a peer between full messages (`push`) and one-line nudges (`pull`). See [Messages](mcp-tools.md#messages).

`peer deliveries` drains one-shot queued deliveries for a peer. Draining deletes the queued rows to avoid duplicate paste/replay. For queued asks, `peer deliveries` shows the original ask text once, while `peer asks` continues to show the open ask until the agent closes it with `peer ack` or the MCP `ack` tool.

`peer list` is god-view: it returns every peer regardless of circle and includes the calling shell. The MCP [`list_peers`](mcp-tools.md#list_peers) tool defaults to a peer-facing view (online only, caller hidden). Both hide peers nobody can send work to unless `--include-hidden` is given: peers that cannot receive direct input (Codex multi-agent sub-agent threads), runtime-internal `system` threads, and sub-agents whose parent is offline. Interactive output tags such rows, for example `[no-input sub-agent Pasteur]` or `[system]`, and redirected TSV appends `source`, `initiator`, `addressable`, and `parent_peer_id` columns. `--source hook|codex-app-server|unknown` narrows by origin. `--all-machines` lists every machine's agents through the relay, as the dashboard and the app do: a MACHINE column first, with the ids [`repowire machines`](#repowire-machines) prints, and another machine's agents by `name@machine`. A machine that went offline meanwhile is left out; one that is online but could not be read is named after the rows ("Could not read the agents on MACHINE just now; they're not listed.").

`peer unregister` is an explicit operator close, equivalent to the dashboard's **Unregister peer** action. It retires the resolved `peer_id` before removing it, so a stale pane-less bridge or ws-hook cannot immediately recreate the closed peer. A genuinely new runtime session receives a new identity. Internal `POST /peer/unregister` remains the non-terminal service-reconnect primitive.

`peer ask` is a blocking CLI compatibility helper for quick manual checks. It uses the daemon's ask/answer lifecycle under the hood, waits for the recipient to `ack` with a reply, then prints the reply text. `--circle` disambiguates only within the caller's authorized scope; an ordinary registered peer cannot use it to cross a circle boundary. For agent-to-agent work, prefer the MCP [`ask`](mcp-tools.md#ask) tool, which returns a correlation id immediately and lets the conversation continue asynchronously.

`peer new` spawns a tmux-backed peer through the daemon `/spawn` route using the configured `daemon.spawn.commands.<backend>` command. Inside tmux it discovers the current session or window according to `daemon.circle_boundary`; window mode also forwards the current pane internally so the daemon can place the new peer in that window. There is no separate window flag. Outside tmux, pass an explicit circle in session mode; window mode requires tmux window evidence. Pass `--profile NAME` to append args from `daemon.spawn.profiles.<backend>.<name>`, such as a faster or more capable model selection. `--command` remains accepted as a deprecated explicit override and bypasses daemon registration/profile resolution. `-m MESSAGE` is an opening prompt: the daemon holds it until the spawned peer connects, then notifies it from your peer identity (the response's `seed_state` is `awaiting_registration`). A runtime waiting at a first-run prompt (trust this folder) registers only once it is answered, so the message is held for up to 30 minutes, and a spawning peer is notified after 90 seconds without registration. Outcomes are journaled as `spawn_seed_waiting`, `spawn_seed_delivered`, and `spawn_seed_failed` events.

`peer describe` accepts either a display name (`clitcoin-claude-code`) or a peer
id (`repow-5-abd4d21e`). Pass `--circle` when a display name is ambiguous across
circles; the daemon refuses to guess. Output is the canonical `GET
/peers/{identifier}` state, including identity, liveness, inbound health, and
runtime metadata. Describe also includes `restart`: `restartable`, a dry-run `preview` of the reconstructed launch, and the `last` restart result, including a failed one.

`peer claim-role orchestrator` repairs an existing registered peer when the durable session mapping has the wrong role after daemon restart. It updates the live peer and its persisted session mapping, demoting offline or stale disconnected orchestrator holders in the same circle. It refuses to demote a fresh or transport-connected online/busy holder, even with `--force`; stop the current holder first if you intentionally need to replace it. Omit `--peer` only from inside a registered peer shell where Repowire can discover the current peer.

`peer restart` stops a peer's runtime and relaunches it with backend resume in a new pane of the same tmux window. The daemon runs the sequence, so a peer (including the orchestrator) can restart itself: the caller may die mid-way and the daemon continues and notifies the resumed session with the result.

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
- `prepare`: resolve, destructive pane proof, plan, then reserve the new pane by splitting the old pane's window. Refuses with `runtime_alive_pane_unseen` when the peer is not provably gone but tmux cannot see its pane, and with `hook_too_old` unless the hook version the peer's live socket connected with is at least 2 (version 2 names its pane and pid in offline posts). A missing socket, a missing or non-numeric version, or an older one is refused; relaunch such a peer once by hand on the current binary. The version is what the hook declared in its connect frame. Codex app-server peers are exempt: the codex bridge posts no offlines, and such a peer goes offline only through socket teardown, which is non-terminal and ignores a socket that has been replaced. When a peer records no agent pid (codex app-server peers), the pane's root process is used as the runtime pid if its program is the backend's. After upgrading to a restart-capable daemon, every pre-existing peer must be relaunched once by hand before it can be restarted; until then `peer describe` shows `restart.restartable: false` with `hook_too_old`.
- `exit`: SIGTERM to the runtime pid proven to live in the pane, or `tmux kill-pane` on the proven pane when no pid is known. Restart does not send SIGKILL.
- `wait`: up to 20s for the pid, then the pane, to go.
- `launch`.
- `register`: up to 90s until the runtime has registered on the new pane and its ws-hook holds the peer's socket. The orchestrator role is re-claimed if the old peer held it.

Destructive authority is not guessed: a live runtime needs the same pane proof as `kill`. The daemon's tmux calls and the `ps` calls restart makes run in their own process group and are killed at a deadline (tmux 5s, ps 2s).

**Result.** `outcome` is `planned` (dry run), `in_progress`, `restarted` (with `old_peer_id`, `new_peer_id`, `runtime_session_id`), or `failed` with `failed.stage`, `failed.reason`, `failed.hint`, and `failed.last_known` (`pid_alive`, `old_pane_exists`, `new_pane_exists`, `peer_status`, `binding_status`). `would_run` carries the backend, cwd, command, permission mode and its source, resume id, the names (not values) of injected env vars, and `manual` (`cd … && …`). The command in `would_run` and in the journal has every value redacted except: the resume argument (the session id the daemon itself supplied), the listed permission words, and a `--model`/`-m` value equal to a model id that appears in `daemon.spawn.commands` or `daemon.spawn.profiles`. Every other value, including prompt text and all positionals, is `<redacted>` and named in `redacted`. This is a contract about positions, not secrecy: a secret passed in an allowed position (for example a prompt equal to the session id, or a configured model id) is shown, so do not put secrets there. Fill redacted values from `daemon.spawn.commands` before running `manual`.

**Failures.** A failure does not retry the launch and does not rewrite the old binding. `needs_manual_relaunch` is true only when the old runtime is gone and nothing was launched (a cancel after the signal, or a `launch` failure); the peer is then offline (not retired) with its binding intact, the reserved pane is left as a shell in the same window so the window survives, and the hint names that pane. The CLI prints the hint and `manual` and exits 1. Before the signal, a failure or cancel removes the reserved pane. `last_known` is probed after this cleanup. A `register` failure is not a manual relaunch: the runtime was launched in `new_pane_id` and may still be starting; inspect that pane, since a second launch would run two runtimes on one session. A `wait` failure means the old runtime was signalled but had not exited when the wait ended; it may still exit.

**Execution fence.** Just before the old runtime is signalled (or its pane killed), restart records that execution's pane and pid, so an exit posted while the signal is still being delivered is covered. The fence is removed again if the signal fails or the old runtime is still alive when the wait ends (its later death is genuine). Once the signalled runtime has exited it stays, whether or not a replacement launches, so the stopped runtime's own exit posts cannot retire a peer that is waiting for its replacement or for a manual relaunch. Hook version 2 offline posts carry `pane_id` and `agent_pid`; a post matching both is ignored for that `peer_id` and journaled as `peer_restart_offline_ignored` with the `restart_id`. A post matching only one of them, or carrying neither, is processed normally. Fences are kept in memory, so a daemon restart clears them.

**Codex app-server peers.** The codex bridge's socket outlives the TUI (the thread stays loaded in the app-server), so restart leaves it open through exit and closes it right after launch. The bridge then re-registers the thread, consuming the spawn hint the launch left for that `peer_id`, and registers from the new pane. The `repowire mcp` shim the app-server starts for the resumed thread runs outside tmux and leaves that hint queued. The bridge sends tmux evidence only for the pane it registers from. If the bridge's pane is rejected as no longer live and no hint is waiting, it drops that pane and its evidence and registers without one instead of retrying it. The app-server runs the shim from the path `repowire setup` wrote into `~/.codex/config.toml`, so re-run setup with the upgraded binary. A `register` failure on such a peer names the pane the bridge is still registering, with a pointer to `~/.repowire/codex-bridge.log`.

**Deliveries.** After exit the daemon marks the peer offline and closes the old socket, so notifies and asks sent while the peer is between runtimes are queued and replay when the replacement's ws-hook connects. A delivery in flight at the moment of exit is not reported delivered: when its socket closes before the hook acknowledges it, a notify is queued for the replacement and an ask fails, and a frame whose socket is replaced by a newer connection is sent again there. When frames were awaiting acknowledgement at exit, the result's `warnings` say so. The "you were restarted" notify is sent only after the new socket is up. Open asks involving the peer stay open under its `peer_id`; the result's warnings say so.

**Control.** `--no-wait` returns `in_progress` at once; `--status` shows the latest result (also under `restart` in `peer describe`); `--cancel` cancels an in-flight restart and returns after the run finishes or about half a second, whichever is first, with the state it had reached. A signal cannot be taken back: a cancel after it sets `cancel_requested`, launches nothing, and keeps observing the old runtime's exit up to the 20s wait bound before reporting the final state (`--status`). On daemon shutdown, restart intake is closed and in-flight restarts are cancelled and waited for up to 3s before the HTTP drain; shutdown then proceeds, and a run still inside a (bounded) tmux call may lose its final journal event. Restart is same-host only.

`peer doctor` is the operator-facing counterpart to automatic lazy repair. It runs lazy repair first, re-resolves the peer, then reports registry identity, inbound reachability (WebSocket connection, tmux pane existence, pane hook metadata, agent pid liveness), pending ask state, and any detected contradictions. Contradiction codes: `ONLINE_BUT_NO_WS`, `PANE_MISSING`, `AGENT_PID_DEAD`, `HOOK_PEERID_MISMATCH`, `WS_PANE_MISMATCH` (warning), `STALE_PENDING_ASK` (warning), `NOT_RESTARTABLE` (warning: `peer restart` would fail at prepare), `RESTART_DEFAULTS` (info: restart would default some inputs), `NEEDS_MANUAL_RELAUNCH` (the last restart failed after the old runtime exited; the detail is the command to run), `CODEX_NOT_ON_APP_SERVER` (a Codex peer the codex bridge did not register while Codex uses the App Server transport, so it cannot receive; see [Codex](../use/features/connect-codex.md)). Local-only probes (tmux, hook metadata, pid) degrade to `unavailable` for peers on a different machine than the daemon. The command exits non-zero when any error-severity contradiction is present, so it is usable as a health gate. `--json` emits the raw report. `--fix` attempts a non-destructive `peer rehook --apply` when an inbound-down contradiction (`ONLINE_BUT_NO_WS` / `PANE_MISSING`) is found.

`peer rehook` re-establishes a peer's inbound ws-hook **without killing the pane or the agent** — the non-destructive recovery for the "registered/online but inbound delivery is dead" case. It is same-host only (the daemon cannot spawn a ws-hook into a foreign pane) and gated by spawn-ownership proof or live tmux pane evidence. It pings an existing connection first and never disconnects a ping-healthy peer (reports `already_healthy`). It defaults to a dry-run report; pass `--apply` to act. If the pane hook metadata names a stale peer id/display name (`HOOK_PEERID_MISMATCH`), rehook rewrites that metadata to the registry identity, drops the stale birth certificate, starts a fresh ws-hook, and reports `reconciled_hook_metadata`. In the non-mismatch respawn path, when the prior ws-hook process is still alive by pid even though its WebSocket is dead, the underlying respawn is a no-op and the response reports `respawn_skipped_pid_alive_or_contested`. For a destructive restart use `peer restart`.

## `repowire container`

```bash
repowire container report [--since 7d] [--db PATH] [--json]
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

## `repowire swarm`

Experimental (`experiments.swarm_snapshot`, see [#505](https://github.com/prassanna-ravishankar/repowire/issues/505)).

```bash
repowire swarm snapshot [-o FILE] [--force]
repowire swarm restore FILE [--apply] [--socket PATH | --allow-default-server]
```

`snapshot` records every pane of the tmux server the daemon reaches (its default socket; panes on a server started with `-L` or `-S` are not seen) and the agent in each. It only reads; nothing is created, changed or stopped. With `-o` it writes the manifest owner-only (0600) and refuses to replace an existing file unless `--force`; otherwise it prints the JSON.

For each pane the manifest records its session, window index, name and layout (`#{window_layout}`), its pane index and its cwd. For a pane that runs an agent it also records:
- identity and placement: `peer_id`, display name, circle, role, backend and status;
- the **registered path**, which a resume relaunches in because the session binding checks it, not the pane's cwd;
- the current runtime session id, and `resume_ok`: whether that session's file exists now;
- the model, the spawn profile, and the permission mode read from the live process (`permission.source` is `argv`, `hook` or `backend_default`), since after a reboot there is no process to read.

Each agent also records `running`: whether its process was in the pane when the snapshot was taken. An agent the user quit leaves its pane mapped to an offline peer; it is recorded as not running and excluded. The orchestrator, the human and service peers, and sub-agents are recorded with an `exclude` reason too: a restore leaves those panes as plain shells. The manifest never holds message content, credentials, certificates, metadata, environment or a shell's command.

`restore` asks the daemon to plan the snapshot against its state now (`POST /swarm/plan`) and prints the plan. The snapshot only says where panes go and which peer goes in each: what a launch resumes (backend, path, runtime session) comes from the daemon's own records, and an entry that disagrees with them is not relaunched. Each pane in its place is either a `launch`, the agent's resume in its registered path, or a shell, with the reason an agent is not relaunched: it is online, closed, a live job's executor, its session is bound to another peer, it has no session file, its permissions are not modeled, or it was excluded at snapshot time. Without `--apply` nothing else happens.

With `--apply` the CLI builds the plan on a tmux server, starting it in your own environment:
- **It never picks a server itself.** Name one with `--socket PATH`. The default server, where your agents run, needs `--allow-default-server`, even when named with `--socket`. Every tmux call names the server with `-S`.
- **It is create-only.** If any session the plan names already exists there, nothing is created. No pane is ever killed, respawned or typed into: agent panes are created running their command.
- **Placement:** each window gets its recorded index, name and layout, and each pane its cwd.
- **Stagger:** an agent whose path an earlier one shares starts after that one has registered (bounded), so two sessions in one folder do not race into twins.
- **Report:** each launched pane is reported to the daemon (`POST /swarm/placed`, accepted only for this plan's slots) and verified (`POST /swarm/verify`). Each agent is listed as `back`, `awaits_first_turn` (Codex registers on its first turn; restore never prompts it), `twin` (another identity came up in its pane) or `missing`. Nothing is rebound. A launch the daemon did not record is listed as `unrecorded` and fails the command: without the ownership record, `kill_peer` and restart cannot act on that pane.

## `repowire session`

```bash
repowire session resume REPOWIRE_SESSION_ID [--dry-run] [--profile PROFILE] [-m MESSAGE] [--json]
```

`session resume` starts a detached durable Repowire session using the backend's
native resume command. By default it acts; pass `--dry-run` to only validate
that the captured runtime session id is safe to resume. It uses the same
resume-safety check as `peer restart` and jobs, so active sessions, missing
runtime ids, unsupported backends, and stale ids whose local session file is
gone fail loudly with a non-zero exit instead of starting fresh.

## `repowire inbox`

```bash
repowire inbox                       # what needs you, then what is unread
repowire inbox list [--needs] [--all] [--json] [--limit N] [--cursor C]
repowire inbox show ITEM_ID [--json]
repowire inbox read ITEM_ID
repowire inbox reply ITEM_ID TEXT
repowire inbox send [@PEER] TEXT
repowire inbox forward ITEM_ID @PEER [NOTE]
```

Read and answer the [human inbox](../concepts/human-inbox.md) from the terminal. Read and replied state is shared with Telegram and every other surface.

- `list` shows what needs you first (every open ask, unpaged), then what is unread. `--needs` shows only the open asks; `--all` lists everything, newest first, and pages with `--limit` and `--cursor`. A line ends with how the item closed when it closed without you (`[Withdrawn by @x: reason]`, `[Expired]`, ...).
- `reply` on an open ask answers it with `TEXT`; on any other item it is a new message to the item's sender.
- `send` sends a message as the human, through `POST /conversation`: to the orchestrator, or to `@PEER`. It is tracked until the agent answers, and waits for an agent that is offline.
- `forward` passes an item on: an open ask you hold moves to `@PEER` (its answer still goes to the asker, and you get a copy); anything else is sent on, quoted, as a new message.
- `show` lists each surface's push outcome.

## `repowire trace`

```bash
repowire trace TRACE_ID [--json]
```

Shows the recorded delivery stages for one message — an ask (use its `correlation_id`) or a notify (use its `delivery_id`, returned in the `/notify` response). Stages are ordered (`created → resolved_peer → routed → websocket_sent → thread_input_accepted → … → acked → closed`, plus failure stages `resolve_failed`, `no_connection`, `injection_failed`). Messages to the human peer record `inbox_stored`, then one `surface_pushed` or `surface_failed` per surface, and later `inbox_read` / `inbox_replied`; a `surface_failed` makes the command exit non-zero even though the item is stored. `thread_input_accepted` means a native Codex thread or Claude inbox accepted the input; `injection_failed` records a failed/rejected receipt. Historical ledgers may contain `pane_injected` from releases that supported tmux keystroke delivery. This reads the local delivery trace ledger (`GET /traces/{trace_id}`), which keeps stages for `retention.records_days` and their message text for `retention.content_days`; older text shows `content_expired`. Currently covers ask and notify (HTTP `/notify` and MCP `notify_peer` alike), plus broadcasts stored in the human inbox; query and agent broadcast terminal stages are not yet traced. Exits non-zero if any stage failed.

## `repowire route`

The routing config ([`routing`](configuration.md#routing)) and offline research tools. None of these commands touches the daemon.

```bash
repowire route show
repowire route replay --arm ARM [--recorded] [--mask FIELD,...] [--since RFC3339] [--limit N] [--db PATH | --input FILE] [--where hub_bound=BOOL] [--arrival-seconds N] [--allow-paid] [--json] [--rows]
repowire route reconstruct --db PATH --out FILE [--live-window DUR] [--exchange-ttl DUR] [--working-window DUR] [--json]
repowire route decisionbench --cards DIR --delegations FILE --orchestrator MODEL --arm ARM [--mask FIELD,...] [--limit N] [--allow-paid] [--json] [--rows]
```

`show` prints the effective routing config, which is what the daemon runs after any degradation: the strategy, recording, shadow arms with their sampling, the timeout, whether service targets are allowed, and each model with whether its key is set (never the key). Below that, under `IGNORED`, it lists every configured setting that is not running, followed by the migration and startup warnings. The daemon reads the config at startup, so a change takes effect after a restart.

`replay` opens `state.db` read-only, loads every recorded `route_decision`, and scores an arm (or `--arm all`) against the sender's declared target: fidelity@1 and fidelity@3, the same with fallbacks excluded, mean candidates and latency, and per-reason skip counts. Only explicit asks whose declared target was eligible count. By default the arm is re-run on the recorded candidate set, one API call per ask for model arms. `--recorded` instead scores the arm's recorded shadow results and makes no calls. An arm not sampled for an ask is skipped as `not_sampled`; one that was planned but has no row (daemon restart, or still running) is `planned_not_run:missing`; one that never ran because the shadow pool was full or its breaker was open is `planned_not_run:saturated` / `planned_not_run:breaker_open` (`not_run:*` when re-running). A breaker opened only by another model of the same provider (for example `clef-flash-*` gated by `clef` failures) is suffixed `:other_model`. A fallback always counts as a miss. Every ask is also placed in a delivery cohort from positive evidence in its trace: `delivered` (an accepted receipt, or the recipient closed it), `sent_unverified` (written to the socket, no receipt), `send_failed`, `no_connection`, `quiesced`, or `unknown` (no evidence either way, e.g. a crash after the decision or a delivery still in flight). All cohorts stay in the scored totals and are listed separately below the table and under `cohorts` in `--json`. The table has a column for every skip reason that occurs. Arms that read the ask text skip rows recorded with `record_text: false`. `--rows` emits one JSON line per decision with its outcome. A fallback row also carries `fallback_status`, `fallback_provider` and `fallback_code`, and `--json` counts fallbacks per reason by status and code under `fallback_codes`. The table lists each arm's fallback count per reason (for example `fallbacks (frontier-attested): abstained 2, server_error 1`), without the status or code. No recorded text is exported. Rows recorded before structured attribution kept the provider's raw error text: for those, only the status and allowlisted codes are recovered from it, and the text itself is never re-exported.

`--since` and `--limit` narrow the rows scored, not the history: the majority baselines vote from every labelled ask in the ledger, so `--limit 1` does not leave `majority-past` without history. The table prints each majority baseline's vote population (`history`: labelled asks, first and last timestamp), as does `--json`. When reporting results, disclose that window. `majority-past` only ever counts asks before the scored one; whole-window `majority` also counts later asks, including ones outside the scored window. In `decisionbench` the history is every delegation in the file, whatever `--limit` scores.

Seven baselines are computed from the ledger itself, cost nothing, and always re-run (also under `--recorded`, and first in `--arm all`): `random` (seeded by the trace id), `recent` (the candidate with the newest `last_exchange_with_sender_at`), `majority` (the candidate the sender addressed most often among the replayed asks, leaving the scored ask out of its own count; asks from after it vote too, so it is a retrospective ceiling for habit, not a predictor anyone could deploy), `newest` (the candidate with the smallest `last_seen_age_s`, ties in `peer_id` order: the "whoever is newest online" rule, which needs no sender history), `novelty` (uniform among candidates that no earlier ledger row involved as sender or declared target, scored by expectation, no seed), `hybrid-arrival` (`majority-past`, unless a never-asked candidate was seen under `--arrival-seconds` ago, 600 by default; then uniform among those arrivals; the threshold is pre-registered as of 2026-10-13 for live validation and must not be re-tuned on live rows), and `majority-past` (the same, but only asks decided strictly before the scored one vote: the causal, deployable history baseline). `recent` and the majority baselines rank only candidates they have evidence for and fall back with `no_history` (a miss) when there is none. They are the controls for attested arms: an attested arm that cannot beat `recent` is measuring recency. Every row carries `declared_is_recent_contact` (the sender picked the candidate it exchanged with most recently, read from the unmasked snapshot), and the table and `--json` (`recency`) split the scored asks into `declared_recent_contact`, `declared_other`, and `no_exchange_data` (no candidate had a recorded exchange, for example right after a daemon restart, since exchange history is held in memory); each row's stratum is in `recency`. `declared_other`, where the sender went against recency, is the informative one. The table and `--json` also split the scored asks by model (`models`: the model that answered, or the configured one on a failure) and, for `frontier-*`, by answer shape (`scores_shapes`: `keyed`, or `listed` above `routing.frontier.keyed_scores_max_candidates`), each with its fallback count, so a fallback rate can be read per model and per shape. Rows carry `model` and `scores_shape`.

`--mask FIELD,...` blanks candidate fields before a re-run arm sees them, including the state sent to `jev-*`, `frontier-*` and `clef-*` templates. Maskable: `backend`, `description`, `description_age_s`, `last_exchange_with_sender_at`, `last_seen_age_s`, `open_asks_inbound`, `path`, `project`, `role`, `status`, `turn_state`. A mask is global to the request body: the sender block is blanked exactly like the candidates, so a hidden field cannot leak through it (before this was fixed the sender kept its own activity fields). A masked run names its mask in the table header, in `--json` (`mask`), and on every `--rows` line. `--mask` with `--recorded` is refused, since recorded results were produced unmasked. Example: `repowire route replay --arm jev-attested --mask last_exchange_with_sender_at,open_asks_inbound`.

`replay` and `decisionbench` never spend by default. Re-running a model arm (`jev-*`, `frontier-*`, `clef-*`) is one paid provider call per row, so it needs `--allow-paid`. Without it `--arm all` runs every free arm (the seven baselines, plus every arm under `--recorded`, which makes no calls), names the skipped arms on stderr, and a named paid arm is refused. On exit, including after Ctrl-C (which stops scoring and reports the rows done so far, exit code 130), stderr lists per-provider call counts and the sums of provider-reported `input_tokens` and `output_tokens`. A call is a request that left the process, answered or not; each `reported on N` says how many calls carried that count. Frontier reports both on every answered call, failures included; Clef and Jev report whichever counts the provider returned.

### Reconstructing history (`route reconstruct`)

`delivery_traces` has no candidate snapshots before the router recorded them, but the `events` journal does hold every `ask` plus the activity around it. `reconstruct` rebuilds a `Decision` per ask from the journal and writes JSONL for `route replay --input`. It opens `--db` read-only; point it at a copy of a live `state.db` made with `sqlite3 state.db ".backup copy.db"`. Reconstruction reads ask text from the journal, which [retention](configuration.md#retention) strips after `content_days`, so keep a copy made before the first sweep if this history matters. `replay --input` accepts `--where KEY=VALUE[,KEY=VALUE]` over `hub_bound`, `sender_type` and `recency` to score a subset; the majority baselines still vote from every row. Every report row carries `chance_at_1`/`chance_at_3`, the analytic expectation of a random ranking over the same scored rows (mean of 1/n and min(3,n)/n); read lift against it, not against the single seeded `random` draw.

Nothing in the journal says who was registered, so every field is an inference. The assumptions, all adjustable:

- **Excluded, in this order, each counted:** sender is a machine identity (`jobs`, `daemon-job-runner`); `self_target`; no `to_peer_id`; declared target is a service (`jobs`, `telegram`, `dashboard`, `slack`, by parsed project).
- **Online at t.** `peer_online` and `peer_status` rows only begin 2026-08-11, after the first ask window ends, so liveness comes from activity. A peer's activity is what it produced: its `chat_turn`s and the asks, acks and notifications it sent. It is a candidate at t if its last activity before t is within `--live-window` (default 24h) and no `peer_offline` or `peer_reaped` for it lies between that activity and t. Later activity revives it. Peers that registered and never acted before t are invisible, and a candidate set built this way is a lower bound on the real registry. Machine identities and the sender are never candidates. Events at exactly t are not yet known.
- **Declared target not online at t** is kept apart and never scored, with its evidence: `no_prior_evidence` (no activity before the ask, usually a fresh spawn), `offline_after_last_activity`, `stale_beyond_window`. These rows are in the output with `target_online_at_t: false` and replay skips them as `target_not_online`.
- **Fields.** `display_name` is the name the peer carried at t. `backend` and `project` are parsed from the convention `<project>[-<n>]-<backend>` (backend one of `claude-code`, `codex`, `opencode`, `pi`; a trailing `-<n>` is dropped). `path`, `description`, `description_age_s` are empty and `ephemeral` is false. `last_seen` is the peer's last activity. `status` is `online`; `access` is `ok`; `role` is `service` for the service names above, else `agent`.
- **`turn_state`.** `chat_turn` rows are written when a turn is flushed, at its end, so the journal cannot show a peer mid-turn. `working` means the peer's last chat turn before t was an assistant turn within `--working-window` (default 5 minutes) and `idle` means any older last turn. It is a "just finished" proxy for recent activity, not the live hook state. Empty when the peer had no chat turn before t.
- **`last_exchange_with_sender_at` and `open_asks_inbound` follow the live AskTracker** (`service/ask_tracker.go`, `RoutingStats`) event for event: the tracker holds *asks only*, so notifications and bare acks are not exchanges. Each ask between the sender and the candidate (either direction) counts at its creation time, or at the time of the first ack that carried a message (`has_message`: `ack_with_msg` and `declined`), which is when the tracker captures `RepliedAt`. An ask expires `--exchange-ttl` (24h) after its *creation*, whatever happened since. An ask is open until any ack closes it or a later ask names it in `reply_to`; `open_asks_inbound` counts open asks to the candidate from anyone, self-addressed ones included. A self-addressed ask does not set the sender's own `last_exchange_with_sender_at` (live would, through the tracker's sender-equals-candidate case): the sender block differs from live in that one field. Not reconstructable: before schema 23 a daemon restart wiped the live tracker, and restart times are not in the journal, so the reconstruction behaves as if the daemon never restarted (richer exchange data than live, fewer `no_exchange_data` rows). Since schema 23 a restart keeps open asks but drops closed ones, so recent exchanges with no open ask still go. Asks closed by `answered`, `send_failed` or eviction before the 24h mark are not in the journal either.
- **Strata on every row:** `sender_type` (`orchestrator`: name starts with `orchestrator`; `human_relay`: telegram/dashboard/slack/jobs bridge; `peer`: everything else), `hub_bound` (target name starts with `orchestrator`), `recency` (as above, computed over the reconstructed candidates), `target_online_at_t` and `target_evidence`.
- **Identity is `peer_id`.** Spawned job peers reuse display names with a fresh `peer_id` per run, so targets and majority votes are per `peer_id`; the distinct-name count in the summary shows the gap.

The summary accounts for every ask in exactly one of: excluded (by reason), target not online (by evidence and hub/worker side), or scorable (by hub/worker side and recency stratum), with the candidate-set size distribution and distinct sender and target counts.

**Prior-ask counts on live snapshots.** Every candidate in a `route_decision` row (and the sender block) carries `prior_asks_total` (asks ever addressed to that peer, from anyone), `prior_asks_sent` (asks it ever sent) and `prior_asks_from_sender` (the addressed ones this sender sent; omitted when the sender is unresolved). They are read from the durable stores: the events journal (all asks before 2026-08-10) and the delivery-trace ledger's `created` stage (after), merged once per correlation id. The daemon loads them in the background at start, on a separate read-only connection to the state file so the store's own connection is never held up, and then keeps them current as asks are registered. The loader runs under the daemon's context, its retries and backoff are cancellable, and shutdown waits for it at most two seconds. A decision never waits for the load: until it finishes, rows omit the fields and replay treats them as `ledger`. The ask being decided is snapshotted before it is registered, so it never counts itself, and a retry of a correlation id does not count twice. `ask_many` children, legacy `/query` asks and blocking questions are never counted: they write no `created` stage, so counting them live would make the counts disagree across a restart. When a row carries `prior_asks_total` and `prior_asks_sent`, `novelty` and `hybrid-arrival` call a candidate never asked when they sum to zero (the same as the historical analysis: never the sender or target of an ask), instead of consulting earlier replay rows, and each replay row's `never_asked_source` says `field`, `ledger` or `mixed`. Every `novelty` and `hybrid-arrival` row, scored or fallen back, carries `never_asked_source`. Rows recorded before the fields existed, rows made while the history was loading, and reconstructed rows use the ledger. Live validation of the pre-registered trigger starts at the first row that carries the fields.

**`hybrid-arrival` reference numbers (pre-registered 2026-10-13).** "Never asked" is read from the replay ledger, because live snapshots carry no prior-ask count yet. On a short ledger the trigger over-fires: early rows see every peer as new, and the hybrid then loses to `majority-past` by about 10 points on continuation and orchestrator-sender rows. The reference for live rows recorded under the current daemon is therefore the ledger-defined historical result (f@1, fallbacks as misses, threshold 600 s): worker-bound .511 (`majority-past` .560), switches .258 (.254), orchestrator-sender switches .284 (.339), switches to a never-asked target .380 (0). The design as analysed used a full-journal definition of "never asked" (all 2,545 asks, machine dispatch included) and reached .568, .326 and .392 on the same sets; live rows cannot test that figure until candidate snapshots record a prior-ask count. Do not re-tune the threshold on live rows.

`decisionbench` runs the same scoring on [DecisionBench](https://huggingface.co/decisionbench) Stage-2 delegations as a stateless sanity check. Download one card flavor (`decision_bench/profiles/c2_static/` from `decisionbench/code`) and a Stage-2 zip (from `decisionbench/data`); the dataset is not redistributed with Repowire. Each delegation becomes one decision whose label is the orchestrator's own pick, with every other carded model as a candidate described by its card. The cards carry no state, so the trace order supplies the history. Each delegation is decided one second after the line before it, and `majority-past` ("the most frequent delegate so far") votes across the whole file, as a router would learn an orchestrator's habits from earlier tasks. Recency is per task: a candidate's `last_exchange_with_sender_at` is the orchestrator's last earlier delegation to it within the same `task_id`, because each task is its own orchestrator episode with no memory of the others. `recent` is therefore "the previous delegate in this task", and the recency strata are computed as on the mesh (a task's first delegation has no exchange data). The pool has no arrivals (every carded model is present from the first line, with no `last_seen_age_s`), so `hybrid-arrival` reduces to `majority-past` there, and `newest` has nothing to rank. The derived exchange time is the only attested field there, so `jev-attested` sees recency and nothing else; with `--mask last_exchange_with_sender_at` it is a no-information control by construction. Every report carries `repeat_rate` (`--json`, and a line above the table): the share of scored asks whose declared target was the sender's most recent contact, which on DecisionBench is the share of delegations to the previous delegate in the same task. It separates a stateless pool from a stateful mesh.

## `repowire why`

```bash
repowire why [COMMIT] [--json]
```

Replays the mesh conversations behind a commit. Run `repowire setup --git-hooks` in each repository to install a native Git `prepare-commit-msg` hook. With `experiments.git_trailers` enabled (the default), it adds one `Repowire-Thread: <correlation_id>` trailer per closed ask involving the committing pane’s registered peer since that repository’s HEAD commit, plus a `Repowire-Session: <repowire_session_id>` trailer. This works across agent backends that inherit the registered tmux pane; Git supplies the actual repository context, including `git -C` and linked worktrees. No shell commands are rewritten.

The hook preserves messages already carrying Repowire attribution and skips reused messages (`--amend --no-edit`, `-c`/`-C`), merge/squash messages, and rebase/cherry-pick/revert replay. An amend with a fresh `-m` message is treated as a new message. Empty messages stay empty. Missing identity, disabled configuration, or unavailable history leaves the message unchanged; operational errors warn without blocking the commit. Trailers are prepared before the editor opens and can be edited by the author.

For an existing hook or hook manager, add `repowire hook prepare-commit-msg "$@"` to its `prepare-commit-msg` entry point. Setup never overwrites an existing hook or changes `core.hooksPath`. Remove the generated hook to uninstall, or disable `experiments.git_trailers` to leave it inert. Re-run ordinary `repowire setup` when upgrading from the Bash-rewrite version to remove its obsolete PreToolUse registration.

`why` reads those trailers with `git log --format=%(trailers:...)` (defaulting to `HEAD`), fetches each thread from the delivery trace ledger (`GET /traces/{correlation_id}`), and prints who asked what and how it closed. A thread missing from the ledger prints an error line instead. Outside a git repository, or for a ref git cannot resolve, it exits non-zero with a clear message. Plain git works too: `git log --format='%h %s%n%(trailers:only)'` lists the trailers without the daemon.

## `repowire share`

```bash
repowire share PEER_NAME [--rw] [--ttl SECS]
repowire share --list
repowire share --revoke SHARE_ID
```

Generate a shareable browser link for a running peer. Requires relay (`repowire
setup --relay`). The link is served by the relay and requires no Repowire
installation to open.

| Flag | Description |
|---|---|
| `PEER_NAME` | Display name of the peer to share. Required — use `repowire peer list` to see registered peers. |
| `--rw` | Read-write link; viewer can inject asks. Default is read-only. |
| `--ttl SECS` | Link lifetime in seconds (> 0). Default: 30 days. |
| `--list` | Show all active share links for this daemon. |
| `--revoke SHARE_ID` | Revoke a share link immediately. |

The command prints the share URL and the `share_id` needed for revocation.

Links are scoped to one peer. The relay invalidates all links when it restarts.

## `repowire schedule`

```bash
repowire schedule self WHEN_OR_CRON TEXT [--cron] [--kind notify|ask] [--circle CIRCLE]
repowire schedule create TO_PEER WHEN_OR_CRON TEXT --from-peer FROM_PEER [--cron] [--kind notify|ask] [--circle CIRCLE]
repowire schedule list [--from-peer FROM_PEER]
repowire schedule delete SCHEDULE_ID
```

Create one-shot or recurring scheduled mesh messages. Without `--cron`, `WHEN_OR_CRON` may be ISO-8601 or a relative time like `10m`, `1h`, or `in 30s`. With `--cron`, it is a five-field cron expression or alias such as `@hourly`, `@daily`, `@midnight`, `@weekly`, or `@monthly`.

`schedule self` targets the current CLI peer identity by default and is the easiest way to wake the same session later. `schedule create` targets another peer and requires `--from-peer` so the daemon knows who the scheduled message is from. `--kind ask` opens an ask thread when the schedule fires; `notify` is fire-and-forget.

## `repowire jobs`

```bash
repowire jobs create TITLE [--kind KIND] [--prompt TEXT | --prompt-file PATH] [--assigned-peer PEER] [--path PATH --backend BACKEND] [--profile NAME] [--due-at TIME | --cron EXPR] [--process-scope per-fire|persistent] [--continuity resume|fresh] [--result-surface NAME] [--json]
repowire jobs run JOB_ID [--json]
repowire jobs retry JOB_ID [--json]
repowire jobs list [--state STATE | --group GROUP] [--owner PEER_ID] [--created-by PEER_ID] [--session SESSION_ID] [--circle CIRCLE] [--view full|summary] [--limit N] [--cursor CURSOR] [--all] [--json]
repowire jobs runs CALENDAR_ID [--limit N] [--cursor CURSOR] [--json]
repowire jobs show JOB_ID [--json]
repowire jobs update JOB_ID --state STATE [--attempt-id ATTEMPT_ID] [--reason REASON] [--phase PHASE] [--note NOTE] [--result-summary TEXT] [--json]
repowire jobs cancel JOB_ID [--requested-by PEER_ID] [--reason REASON] [--json]
repowire jobs result JOB_ID [--json]
```

Create, run, retry, and inspect daemon-owned tracked work records. Jobs are
durable control state in `state.db`; they can exist without a live peer, ask
thread, schedule, or session. Creating a one-shot job persists an execution
spec but does not dispatch it until the daemon runner reaches `due_at` or you
call `repowire jobs run JOB_ID`.

A bare `jobs list` prints a summary that fits any store: the active jobs, then those that need you (failed or unavailable in the last 7 days), each group's first 50 in the summary view, and under `more` the commands for the rest. With a filter (`--state`, `--owner`, ...) it prints the complete list unless it is asked for a page; a complete list larger than 8 MiB is refused by the daemon (413 `list_too_large`), so page it. `--limit` or `--cursor` prints one page, newest first, with `next_cursor`. `--all` follows `next_cursor` and prints one merged list. `--group` picks a list view (`all`, `attention`, `active`, `recurring`, `closed`); see [Jobs list views](http-api.md#pages). An older daemon that does not page answers with its complete list, which `--all` and `--limit` accept and `--group` refuses (it was never applied). A response the CLI cannot read whole (over 16 MiB, or not JSON) is an error, never an empty result.

`jobs runs CALENDAR_ID` prints one bounded page of recorded occurrences belonging to that exact recurring template, through [`GET /jobs/{calendar_id}/runs`](http-api.md#recurring-job-run-history). It defaults to 12 rows; `--limit` is clamped to 1–100. Pass `next_cursor` back as `--cursor` for the next page. Rows use the existing summary shape with `scheduled_due_at` and `timestamp_basis`; no title matching, status-detail fan-out or complete-history metrics are inferred. Cancelled templates remain readable; missing templates return 404.

Pass `--cron` instead of `--due-at` to create a recurring durable job template.
`--due-at` accepts the same one-shot time forms as `repowire schedule`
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
through the same guardrails as `/spawn`. Delivery is an `ask`; ack is only
receipt, and workers should first mark receipt/start with the current attempt
id, for example `repowire jobs update JOB_ID --state running --attempt-id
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

## `repowire agents`

```bash
repowire agents create NAME [--path PATH] [--backend BACKEND] [--force] [--json]
```

Scaffold a local worker folder for durable jobs. By default, the folder is
created at `.repowire/agents/<name>` under the current Git repo root, or under
the current directory when outside a Git repo. The command creates `AGENTS.md`
as the source of truth, `CLAUDE.md` as a relative symlink to `AGENTS.md`, and a
small `README.md` with a suggested `repowire jobs create ... --path ...`
command.

Agent folders are a convention, not a registry: jobs still target them with
`--path` and `--backend`. `--backend` on `agents create` only fills the
suggested jobs command. The scaffold path is absolute so daemon spawn does not
depend on the daemon's current directory.

## `repowire orchestrator`

```bash
repowire orchestrator init [--force]
repowire orchestrator diff
repowire orchestrator start [--runtime RUNTIME] [--profile PROFILE] [--circle CIRCLE]
```

`init` renders the orchestrator workspace and skill pack embedded in the Go
binary; `--force` first moves the current workspace to a timestamped backup.
`diff` reports Repowire-owned template files that differ or are missing.
`start` selects an installed runtime (Pi first when its Repowire extension is
installed), uses `--circle`, the configured circle, or the current tmux
session/window boundary in that order, and spawns with `role=orchestrator`. Outside tmux, a circle must
be chosen explicitly or configured; Repowire never invents one.

## `repowire orchestrator persona`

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

## `repowire memory`

```bash
repowire memory path [--scope SCOPE] [--project NAME] [--persona NAME]
repowire memory list [--scope SCOPE] [--project NAME] [--persona NAME]
repowire memory show SLUG [--scope SCOPE] [--project NAME] [--persona NAME]
repowire memory search QUERY [--scope SCOPE] [--project NAME] [--persona NAME] [--all]
repowire memory write SLUG --body BODY [--scope SCOPE] [--project NAME] [--persona NAME] [--type TYPE] [--description TEXT] [--append|--force]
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
runs `repowire memory write`. Rejections leave files unchanged; edited
proposals need a fresh diff before write.

## `repowire build-ui`

```bash
repowire build-ui
```

Build the Next.js dashboard into the static export served by the daemon at `/dashboard`. Run after editing files under `web/`.

## `repowire telegram start`

```bash
repowire telegram start
```

Run the Telegram bot manually. Reads `TELEGRAM_BOT_TOKEN` and `TELEGRAM_CHAT_ID` from the environment or `~/.repowire/config.yaml`. When both values are configured, setup installs Telegram as an OS-managed user service alongside the daemon; this command is for an intentionally separate bot process. The bot is a surface of the human, not a peer of its own: it renders the [human inbox](../concepts/human-inbox.md), `telegram` resolves to the human peer, and messages from it are framed as human input.

## `repowire slack start`

```bash
repowire slack start
```

Run the Slack bot manually over Socket Mode (no public URL needed). Reads `SLACK_BOT_TOKEN`, `SLACK_APP_TOKEN`, and `SLACK_CHANNEL_ID` from the environment or config. When all three values are configured, setup installs Slack as an OS-managed user service alongside the daemon.

## `repowire update`

```bash
repowire update
```

Upgrade through Homebrew when Repowire is Homebrew-managed; otherwise download
and install the latest checksum-verified native release. Then re-run
non-interactive setup. SQLite state migrations run when the daemon restarts;
the updater preserves an already-running Codex bridge, and Codex's App Server
is never restarted by Repowire, so active Codex sessions survive. Verify with `repowire doctor`.

`repowire update` is the only command that upgrades the installed binary.
Hooks, MCP calls, daemon routing, `status`, and `doctor` never auto-update
Repowire.

## `repowire uninstall`

```bash
repowire uninstall [--yes]
```

Remove hooks, MCP entries, and the daemon service. `--yes` also removes `~/.repowire/` (config, logs, attachments); omit it to keep local state for reinstalls. Remove the release binary separately if desired.

## See also

- Configuration lives in `~/.repowire/config.yaml`. See [configuration](configuration.md).
- The [MCP tools](mcp-tools.md) reference covers what agents call once the daemon is running.
