# Spawning

## What it is

Spawning starts or restarts agent peers from configured backend commands and allowed project paths. It is the daemon-controlled alternative to opening another terminal manually.

## When to use it

Use spawning when an orchestrator, dashboard, CLI command, or MCP tool should launch another peer in a known project folder. Use manual launch when you need ad hoc terminal control outside the configured allowed paths.

Use restart to stop a peer and relaunch it with backend resume in a new pane of the same window, keeping its `peer_id`, circle, and role. Restart reconstructs the launch from the backend template, cwd, permission mode, and resume id, defaults whatever is missing (listed in the result), and fails with a typed stage and the exact command to run by hand. A peer can restart itself.

Use a fork (`POST /peers/{name}/fork-backend`) when you want a second backend to join the same project and circle without stopping the source peer. A fork shares the working tree, not the source runtime's private conversation history, so coordinate before both peers edit overlapping files.

## Setup

Configure spawn commands and allowed paths in `~/.repowire/config.yaml`:

```yaml
daemon:
  spawn:
    allowed_paths:
      - ~/projects
    commands:
      claude-code: claude
      codex: codex
    env_path:
      - ~/.local/bin
      - ~/.nvm/versions/node/v23.9.0/bin
      - /opt/homebrew/bin
      - /usr/bin
      - /bin
```

Profiles can append structured args to configured backend commands. Repowire does not hardcode provider model names.

`env_path` is optional. When set, Repowire injects it as the spawned agent's `PATH`
before launching the backend command. This is useful for durable job workers
started by the daemon, because they should not depend on whichever PATH the tmux
server happened to inherit. When `env_path` is omitted, Repowire captures the
user's login-shell PATH and injects that as a fallback.

## Common workflows

Spawn a peer from CLI:

```bash
repowire spawn ~/projects/project-a
repowire spawn ~/projects/project-b --backend codex --profile fast
```

Inside tmux, omitted `--circle` means the current tmux session or window,
according to `daemon.circle_boundary`. Outside tmux, pass `--circle`; there is no implicit `default` circle. The literal name
`default` remains valid when you choose it explicitly.

From an agent, use the `spawn` MCP tool when the path is allowed.

Verify registration:

```bash
repowire peers list
```

The new peer appears after its runtime starts and registers. Codex registers
when App Server creates the thread; a spawn message is optional opening context,
not a registration seed.

Restart a peer (resumes when its session file exists, otherwise a fresh launch):

```bash
repowire peers restart <peer> --dry-run   # show the reconstructed launch
repowire peers restart <peer>
repowire peers restart <peer> --status    # latest result
```

Dashboard spawn and backend controls use the same spawn configuration as CLI and MCP surfaces.

### Spawn into Rex

With `daemon.container: rex` ([configuration](../../reference/configuration.md#daemoncontainer)), a spawn opens a tab in the rex session named after the circle instead of a tmux window. To try rex for one agent without changing that setting, pass `--container rex` (MCP `spawn`: `container="rex"`); `--container tmux` does the reverse. Without `--container`, a spawn goes where its circle's live agents run, when they all run in one container; otherwise it goes to rex when it comes from inside a rex block that is a live registered peer's and rex reads, and otherwise to `daemon.container`. A circle can span containers; same name = same circle. The agent runs in a rex block: Repowire reads its process, kills it with `block.close`, and restarts it in a new tab beside the old one, with the same ownership proof as a tmux pane. An agent you start yourself in a rex tab registers through its hooks as well, with the rex session as its circle: the session's label, or, when the label is not a valid circle id (rex accepts labels such as `Client Work`), the label with each run of other characters made one `-` (`Client-Work`), at most 64 characters. A label with no such character (`日本`) gets `rex-` and 8 hex digits of its hash. Sessions whose labels name the same circle share it (#1540). A spawn into circle `Client-Work` opens its tab in that session. (Or, under `daemon.circle_boundary: window`, its tab as `window-<uuid>`, and spawns into that circle split beside the tab's focused block). When a spawned agent exits, rex closes its block; Repowire hears that on rex's event stream and marks the agent offline. The circle's session stays when its last tab closes (rex keeps empty sessions), and the circle's next spawn opens its tab there. After a rex server restart, rex brings blocks back under the same ids. A program rex can resume comes back in its block: a Claude Code with the hook `rex skill setup` installs returns as `claude --resume` in the same conversation. Anything else comes back as a shell in the old directory, and Repowire does not relaunch it. Proof of a rex block is tied to the rex server instance it was spawned under, so proof from before the restart no longer holds, with one exception. The spawn's record keeps the runtime session its agent last registered with. When the resumed agent registers from its block with that session, with its agent inside the block's process tree and the block's tab and directory unchanged, the record moves to the new instance once the registration is accepted, and the agent keeps its role and kill and restart proof. Its `peer_id` is kept by the registry as for any resume. This holds whichever registration arrives first (its hook's, its WebSocket's, which names the session too, or an MCP registration, which leaves the record waiting) and across a Repowire daemon restart (#1550). Any other registration in the block (another conversation, another path or tab) starts without that record, as does one from a record written before records kept their session. An agent rex brought back without its program (the block holds a shell) is offline, since its hook exits with it. Restart relaunches it beside the restored block, where restart places any relaunch, resuming its session where the backend can, with its spawn profile when the record is the peer's own (its block, backend and session; otherwise the result lists `profile` under `defaulted`, #1555), and leaves that block as it is: nothing in it is stopped, closed or typed into. Restart does this only while the peer is offline, its recorded agent process is not alive, and the block's foreground process is a shell (an agent rex is resuming there shows as that agent, and restart then refuses); otherwise it refuses, as kill does for that block. Repowire reads rex blocks only on the daemon's own rex server. A block recorded on another rex endpoint is not dialed and is not taken as gone: liveness leaves it undecided, and kill and restart refuse it (#1512). When rex does not answer for a block (no server, or output Repowire cannot read), nothing is decided about it: kill answers 503 `rex_unavailable` and keeps the peer registered, releasing a job's executor fails the same way, and restart refuses; retry once rex answers. Kill and restart read the block's server instance again just before closing it, and close nothing if rex restarted in between; a spawn whose block's server restarted between opening the block and starting the agent fails rather than writing into the restored block. Repowire reports a successful spawn once the block takes the launch script. If the placeholder fails to pick it up within 5 seconds, Repowire withdraws the script and reports a failed spawn. If withdrawal fails, the launch may still start. Check the block before spawning again (#1499). A spawned agent is its block's root process when its launch line is a plain command (no shell operators, variables, globs or double quotes), so restart stops a Codex that reports no agent pid with a signal rather than by closing its block; any other launch line runs through `sh -c`. Agents started in tmux before the switch stay in tmux and keep working.

Inside a rex block the `repowire` CLI finds its own peer by `$REX_BLOCK` on `$REX_SERVER`, as the hooks do, so `repowire peers whoami`, `peers asks`, `reply` act as the block's agent, and `repowire spawn PATH` defaults to the block's circle. Renaming a rex tab or session updates its agents as a tmux rename does. A Codex you start yourself in a rex tab joins the tab's circle when that is certain ([how a Codex thread gets its circle](connect-codex.md#how-a-codex-thread-gets-its-circle)). Pi and OpenCode cannot spawn into rex yet (their plugins know only tmux panes), nor can Claude in channel mode (`repowire setup --experimental-channels`: the channel server knows only tmux panes); with `daemon.container: rex` such a spawn is refused with 422. Repowire runs the `rex` on `PATH`, or else the CLI inside Rex.app, so a daemon started before rex was on your `PATH` (or under launchd) still finds it; with neither, a rex spawn fails with "rex CLI not found" and the daemon keeps running.

## Commands and API

- CLI: `repowire spawn`, `repowire peers restart`.
- MCP: `spawn`, `stop`. Restart is the CLI's: `repowire peers restart`.
- HTTP: `POST /spawn`, `POST /peers/{peer_id}/fork-backend`, and session-control routes exposed by the daemon.
- Dashboard: spawn dialog and backend/profile controls, and **Restart** and **Unregister** in an agent's work header. The dashboard has no fork control; use the HTTP route.

## Limits

- Spawning is disabled until `daemon.spawn.allowed_paths` and backend commands are configured.
- The configured command must resolve to an executable on the daemon's configured `PATH` before a pane is opened.
- A path outside the allowed roots is rejected.
- Killing a tmux pane (or a rex block) is allowed only when the daemon can prove the pane belongs to the target peer: Repowire spawn ownership, or live pane hook metadata whose `peer_id` matches the target. Ownership records and pane metadata outlive the agent that earned them, so the daemon also checks that the peer's known agent process is running in the pane. A stale peer cannot take down whatever runs in its old pane now.
- A tmux pane is read once for the proof, and the tmux server that answers names its socket. Within one kill or restart, a pane tmux did not answer for is not asked again, so a silent tmux costs one bounded wait, not one per read. A pane that answered is read afresh before anything is stopped. Every reading of a place, for any purpose, has three answers: live, gone (only on its own server's word), or no answer. No answer is never read as gone: a destructive step refuses and can be retried, and every other reader keeps what it knew. A rex window is gone only when rex listed and read every session and none has it. When the daemon's own tmux server is unknown because tmux did not answer, a pane is not taken to be another server's: kill and restart refuse retryably. A window-boundary spawn's target may also be a tmux selector such as `work:editor.0`. Every tmux action the daemon takes, and every read of a pane on its own server, runs the same way (bare tmux); the read checks that the answering server is the pane's recorded one, so an action is only ever licensed by a read of the server it reaches. Only a pane recorded on another local server is read with that server named, and nothing is done to it. A refusal that no reading changes (a pane on another tmux server, rehook first) stands as it is. That covers the proof, durable ownership (a record is never pruned, nor a candidate chosen, on a non-answer, and a candidate that did not answer outweighs a stale pane read gone), restart's wait for the old pane, rehook, a window-boundary spawn's target (503 until it answers), lazy repair, and `peers doctor`. The pane reads as gone only when its own recorded server says so: that server has no such pane, or no server is running at that socket. An older tmux that answers a missing pane with a bare `can't find pane` is then asked which socket it is, and the pane reads gone only when that is the pane's own. A server that answers as another socket means the pane is on another server: refused `foreign_tmux_server`, with no other proof consulted. When tmux does not answer conclusively (a timeout, a busy server, output Repowire cannot read (including a tab inside a socket path or window name, which cannot be told from a field separator), no server at another path, or the daemon's own server not identified yet), nothing is decided about the pane: kill answers 503 `tmux_unavailable` and keeps the peer registered, releasing a job's executor fails the same way, and restart refuses. Retry once tmux answers; restart does not probe the pane a second time and reports `old_pane_exists` as null (unknown). A pane the proof read gone is not read again when restart plans, so tmux going quiet after that read does not refuse an offline restart. tmux's no-server line names its socket on that line, so a line after it (a warning) does not hide it; a socket path holding a newline reads unknown, never gone. If you know the agent is gone, `repowire peers unregister PEER_ID` (the refusal names the `peer_id`) closes the peer without touching any pane. A peer registered with no tmux server (an older hook) is refused `rehook_first` as before.
- Externally attached peers without matching metadata cannot have their pane killed by Repowire.
- Restart falls back to a fresh launch when the resume id is missing or its session file is absent after exit, and says so (`resume_mode=fresh`, `resume_reason`).
- Restart sends SIGTERM and waits up to 20s; a runtime that has not exited by then is reported and nothing is relaunched. Restart does not send SIGKILL.
- Restart rebuilds only the permission arguments it models; with any other permission argument it relaunches the observed argv itself (`argv-verbatim`). With nothing observed or recorded it adds no permission arguments. See [`repowire peers restart`](../../reference/cli.md#repowire-peers).
- A peer whose live socket did not connect with hook version 2 or later is refused (`hook_too_old`); relaunch it once by hand on the current binary. After upgrading to a restart-capable daemon, every pre-existing peer must be relaunched once by hand before it can be restarted; until then `peer describe` shows `restart.restartable: false` with `hook_too_old`.
- Deliveries sent while a peer is between runtimes are queued and replay to the replacement; a delivery in flight at exit is queued (notify) or fails (ask) when its socket closes before the hook acknowledges it, and is sent again when a newer connection has replaced the socket. A runtime that has not registered within 90s reports a `register` failure (not a manual relaunch) even if it is still starting; check the new pane before doing anything by hand.
- Backend fork preserves the source peer and starts the target as an agent-role sibling; it does not copy backend-native conversation history.

## Troubleshooting

- Spawn is refused: check `daemon.spawn.allowed_paths` and backend command configuration.
- Spawned Codex peer is not visible yet: check `repowire daemon status` and `~/.repowire/codex-bridge.log`.
- Restart failed: `repowire peers restart <peer> --status` shows `failed.stage`, `failed.last_known`, and `would_run.manual`, the command to finish by hand.
- Kill is refused for an external pane: rehook/link the pane or retire it manually; destructive pane control requires proof.

## See also

- [Configuration: spawn](../../reference/configuration.md#daemonspawn)
- [CLI reference](../../reference/cli.md#repowire-peers)
- [MCP tools](../../reference/mcp-tools.md#spawn)
- [Peer identity lifecycle](../../concepts/peer-identity-lifecycle.md)
