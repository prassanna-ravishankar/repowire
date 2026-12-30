# Setup

```bash
repowire setup
```

This is the one-time install step. It runs from your shell, not from inside an agent.

## What setup does

For every agent runtime it finds, the Go CLI wires the appropriate Repowire
transport. Auto-detection covers Claude Code, Codex,
OpenCode, and Pi. Then it installs the Go daemon as a user service (launchd on
macOS, systemd on Linux), which gives the daemon 30 seconds to shut down
cleanly when stopped (`ExitTimeOut`, `TimeoutStopSec`); `repowire update`
rewrites the service. For Codex, setup turns on its shared App Server
(`codex features enable daemon_auto_start`) where Codex has the feature and you
have not turned it off, and installs the thread bridge that delivers to it.
Codex sessions on the App Server need no Repowire hook.

Runtime config belongs to the runtime, so setup changes as little of it as it
can:

- MCP servers are registered through the runtime's own CLI (`claude mcp add`,
  `codex mcp add`), and only when the registered server differs.
- Hook files (`~/.claude/settings.json`, `~/.codex/hooks.json`) are edited in
  place: only the events setup changes are rewritten, the rest of the file
  keeps its keys, order and formatting, and the result replaces the file by an
  atomic rename. A symlinked file is written through and stays a link.
- `~/.codex/config.toml` is edited line by line: tables are matched however
  they are spelled, comments and other keys stay, and Codex's own settings
  (MCP server, features) go through its CLI.
- Setup refuses rather than guesses. A hook file with a duplicate key, or a
  `config.toml` edit that would not parse, is an error that names the file,
  and the file is left as it was. A failed MCP replace puts the previous
  entry back.
- Each runtime line says what changed, or `up to date`. A re-run that finds
  everything current writes nothing.

Setup also removes Repowire-owned legacy Gemini CLI and Antigravity entries.
It preserves unrelated settings and leaves custom retired-backend spawn keys
inert; old defaults inserted by Repowire are removed.

When setup finishes, the daemon is listening on `127.0.0.1:8377`. Open a new agent session in any directory and it will register itself.

`repowire setup` owns Repowire's transport and routing layer. Repowire's own skills are served by its MCP server, so they need no separate install. Third-party skills or Claude Code plugins can be installed separately if you want more agent behaviors on top of the mesh.

## Useful flags

```bash
repowire setup --relay                  # also connect to the hosted relay at repowire.io
repowire setup --experimental-channels  # use the experimental channel transport (Claude Code v2.1.80+, claude.ai login, bun)
repowire setup --http-mcp               # accepted for compatibility; /mcp is configured by setup
repowire setup --update-checks          # let status report new Repowire releases
repowire setup --non-interactive        # take flag values only, no prompts
```

`--relay` makes the dashboard available at `https://repowire.io/dashboard` over an outbound WebSocket. See [relay access](../use/features/relay-access.md).

`--experimental-channels` replaces the default hook/native-inbox bridge with
direct MCP-channel delivery for Claude Code only. For Repowire-managed
Claude spawns it also adds Claude's explicit development-channel opt-in to the
configured default command. Without the flag, setup removes that Repowire-owned
opt-in and Claude Code 2.1.224+ uses its authenticated native session inbox.
Custom Claude spawn commands must include the channel opt-in explicitly or
setup fails loudly without rewriting them. Channel mode is experimental. See
[Claude Code setup](../use/features/connect-claude-code.md).

Setup always enables the localhost-only `/mcp` implementation and generates a
`daemon.auth_token` if needed, because agent runtimes reach it through
`repowire mcp`. That stdio command is a small Go proxy which preserves the
runtime's daemon-minted peer identity; it does not duplicate the MCP tools.
`--http-mcp` remains accepted for older scripts. Direct HTTP clients must send
`Authorization: Bearer <token>` and, without the stdio identity proof, act as
the restricted `mcp-http` caller.

`--update-checks` opts this machine into update availability checks from `repowire status` and `repowire status --check`. It only reports that a newer release exists; `repowire update` remains the explicit command that upgrades the installed binary and re-runs setup.

## Verifying

```bash
repowire status
```

Shows what was installed, which agents were detected, and whether the daemon is running. If something looks off, see [troubleshooting](../troubleshooting/index.md).

You only run `repowire setup` once per machine. Next: [open two agents and send a message](first-ask.md).
