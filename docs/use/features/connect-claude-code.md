# Claude Code

`repowire setup` configures Claude Code automatically. This page explains what was wired and what to check when it didn't.

## What gets installed

Hooks land in `~/.claude/settings.json`, edited in place: only Repowire's entries change, and your own hooks and settings keep their order and formatting. The Repowire MCP server is registered in user scope with `claude mcp add`, so Claude Code itself writes `~/.claude.json`; in experimental channel mode the `repowire-channel` server is registered the same way.

### Hooks

Six lifecycle events are wired by default:

| Event | What it does |
| --- | --- |
| `SessionStart` | Registers the peer with the daemon, spawns the WebSocket hook supervisor, and adds one identity line: the agent's mesh name and circle, how its mail arrives, and which of it is the user's |
| `UserPromptSubmit` | Lazily repairs a missing pane registration and marks the peer `busy`; adds nothing to the prompt except an unread-mail count in pull mode |
| `Notification` | Resets the peer to `online` when Claude Code emits an idle prompt |
| `Stop` | Extracts response + tool calls from the transcript for chat turns, drains any old legacy `/query` FIFO response, and marks the peer `online`. With the native inbox (2.1.224+) it never blocks: mail arrives through the inbox, and a structured question the agent still holds is reminded once, by mail. Without it, the WebSocket hook refuses every frame, so mail waits in the queue and Stop blocks once to hand it over |
| `StopFailure` | Uses the same stop handler to repair status after API-level stop failures |
| `SessionEnd` | Tears down the WebSocket hook supervisor, marks the peer `offline` |

The hooks shell out to the `repowire` CLI: `repowire hook session`, `repowire hook prompt`, `repowire hook notification`, `repowire hook stop`, `repowire hook session-end`.

### Native inbox delivery

Claude Code 2.1.224 and newer exposes each session's local messaging socket to
hooks. Repowire's WebSocket hook uses that native inbox for inbound asks and
notifications, so an idle session starts a turn and a busy session receives the
message between tool calls without terminal keystrokes. The hook authenticates
with Claude's per-session messaging token, so Claude recognizes it as its own
installed hook. A successful socket write is recorded as native runtime
acceptance, not pane injection.

Delivery fails loudly when Claude does not expose the
socket or a socket write fails. Claude's `crossSessionInbound` policy still
applies and may hold or refuse an accepted message; Repowire does not change
that setting. Current setup still uses tmux for placement, process ownership,
safe kill/restart proof, circles, and orchestrator panes—not message delivery.

### MCP server

The normal Repowire MCP entry is added as `repowire`. `repowire mcp` runs as a
small stdio identity shim and proxies the ten agent tools (`send`, `reply`, `forward`, `wait`, `inbox`, `read`,
`peers`, `spawn`, `stop`, `describe`) to the Go daemon's local `/mcp`
endpoint.

## Plugins and skills

Claude Code has its own plugin and skill distribution surfaces. Repowire ships its skill pack as a Claude Code marketplace plugin (`repowire@repowire`, see [Skills](skills.md#the-claude-code-plugin)); the plugin carries skills only, and `repowire setup` still owns the hooks, the MCP entry and the services. `repowire setup` does not install third-party skills.

You can still use those surfaces alongside Repowire:

- [Vercel Labs `skills`](https://github.com/vercel-labs/skills) installs reusable `SKILL.md` packages across agents, for example `npx skills add vercel-labs/agent-skills -a claude-code`.
- [Claude Code plugin marketplaces](https://code.claude.com/docs/en/discover-plugins) install plugins that can bundle skills, agents, hooks, MCP servers, LSP servers, and settings. Claude Code exposes them through `/plugin` and `claude plugin ...` commands.

Treat these as capability packaging layers. Repowire's Claude Code integration remains the hooks + MCP transport described above.

The plugin ships skills today. Packaging Claude Code commands or an MCP bootstrap in it is a separate decision ([#449](https://github.com/prassanna-ravishankar/repowire/issues/449), [#442](https://github.com/prassanna-ravishankar/repowire/issues/442)); whatever it carries, it must not replace `repowire setup`, install a second daemon, own `~/.repowire/config.yaml`, or redefine ask/ack/notify behavior. See [Claude Code plugin packaging](../../contributing/design-notes/claude-code-plugin-packaging.md) for the layout.

## Channel transport (experimental)

```bash
repowire setup --experimental-channels
```

The session-owned [Claude Channel bridge](../../concepts/bridges.md) replaces
the default native-inbox delivery path with direct MCP-channel delivery. When a message
arrives, Claude sees a `<channel source="repowire">` tag in its context instead
of a native-inbox user message.

Channel setup adds a separate `repowire-channel` MCP server entry in `~/.claude.json`. The normal `repowire` MCP server remains installed; use its mail tools (`send`, `reply`, `forward`, `wait`) for parity with the default transport. The channel server has no tools of its own: it only handles channel delivery and permission relay.

Claude requires an explicit per-process opt-in for a development channel.
Repowire adds `--dangerously-load-development-channels
server:repowire-channel` only to its known default managed-spawn command. A
custom `daemon.spawn.commands.claude-code` is never guessed or rewritten on
enable; add the opt-in yourself or setup reports the exact requirement. Running
setup without `--experimental-channels` removes the Repowire-owned opt-in again.

Requirements:

- Claude Code v2.1.80 or newer.
- claude.ai login (not API/Console key auth).
- [bun](https://bun.sh) on `PATH`.

The channel transport only replaces the SessionStart / UserPromptSubmit / Notification hooks. The `Stop` and `StopFailure` hooks are kept so the dashboard still sees chat turns and status repair still runs. The channel server finds the daemon the way the daemon reads its own config (`~/.repowire/config.yaml`, or `$REPOWIRE_CONFIG`):

- **Address:** `daemon.host` and `daemon.port` (default `127.0.0.1:8377`; a wildcard bind such as `0.0.0.0` is reached on `127.0.0.1`). `REPOWIRE_DAEMON_URL` overrides both, and `REPOWIRE_DAEMON__HOST` / `REPOWIRE_DAEMON__PORT` override each, as for the daemon.
- **Token:** `daemon.auth_token`, read at each connect, so the token is never on a command line or in `~/.claude.json`. `REPOWIRE_DAEMON__AUTH_TOKEN` or `REPOWIRE_AUTH_TOKEN` overrides it.

Reading the config needs a bun with `Bun.YAML`. An older bun logs that it cannot read the config and falls back to the default address with no token.

If `repowire setup --experimental-channels` declines to install:

- *"bun runtime not found"* — install bun, then re-run.
- *"Claude Code vX.Y.Z doesn't support channels"* — upgrade Claude Code to v2.1.80+ and re-run.

## Verifying

```bash
repowire status
```

Shows whether Claude Code is detected, whether hooks are installed, and whether the channel transport is on.

To confirm hooks fire, open a new Claude Code session in tmux and watch `repowire peers list`. The peer should appear within a few seconds of the first prompt.

## Troubleshooting

- Hooks not firing → [Hooks not firing](../../troubleshooting/hooks.md).
- Native inbox delivery fails → confirm Claude Code is 2.1.224 or newer and
  `/status` shows a `Peer address`; Repowire does not synthesize terminal
  keystrokes as a fallback.
- Channel auth errors → [Channel-mode auth failures](../../troubleshooting/channel-auth.md).
- Peer stuck `busy` after a turn ends → [Ghost peers and stuck busy state](../../troubleshooting/ghost-peers.md).
