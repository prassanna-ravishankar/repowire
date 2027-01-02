<div align="center">
  <picture>
    <source srcset="https://raw.githubusercontent.com/prassanna-ravishankar/repowire/main/images/logo-dark.webp" media="(prefers-color-scheme: dark)" width="150" height="150" />
    <img src="https://raw.githubusercontent.com/prassanna-ravishankar/repowire/main/images/logo-light.webp" alt="Repowire Logo" width="150" height="150" />
  </picture>

  <h1>Repowire</h1>
  <p>Let your coding agents talk to each other.</p>

  [![Release](https://img.shields.io/github/v/release/prassanna-ravishankar/repowire)](https://github.com/prassanna-ravishankar/repowire/releases)
  [![CI](https://github.com/prassanna-ravishankar/repowire/actions/workflows/ci.yml/badge.svg)](https://github.com/prassanna-ravishankar/repowire/actions/workflows/ci.yml)
  [![Go](https://img.shields.io/github/go-mod/go-version/prassanna-ravishankar/repowire?filename=daemon-go%2Fgo.mod)](daemon-go/go.mod)
  [![License](https://img.shields.io/github/license/prassanna-ravishankar/repowire)](LICENSE)
  [![Docs](https://img.shields.io/badge/docs-repowire.io-2563EB)](https://docs.repowire.io/)
</div>

Claude Code is building a checkout page. Codex has the API repo open. Ask Claude to check which field holds the order total. Codex reads its checkout and replies directly to Claude.

Repowire gives each running agent a name and a way to reach the others. It runs locally on macOS and Linux. Add the optional relay to connect machines, check progress from your phone, or reach your agents from ChatGPT or Claude.

[Documentation](https://docs.repowire.io/) · [Supported agents](#supported-agents) · [Dashboard and iOS](#dashboard-and-ios) · [Remote access](#remote-access)

## Quickstart

This example uses Claude Code and Codex in two windows of the same tmux session. Codex, OpenCode and Pi can also connect without tmux. See [installation options](docs/start/install.md).

**1. Install Repowire and wire your agents.**

```bash
brew install prassanna-ravishankar/repowire/repowire
repowire setup
```

Or use the checksum-verified native installer:

```bash
curl -fsSL https://github.com/prassanna-ravishankar/repowire/releases/latest/download/install.sh | sh
```

The installer downloads a checksum-verified native binary from GitHub Releases.

**2. Open your normal agent CLIs.**

Start a named tmux session with `tmux new -s checkout`. In its first window, open Claude Code in one of your projects.

```bash
cd ~/projects/web && claude
```

Press **Ctrl-B**, then **C** to create a second window. Open Codex in the other project.

```bash
cd ~/projects/api && codex
```

**3. Check that both peers appeared.**

Claude Code registers on session start. Codex registers through App Server when
its TUI thread opens, before the first prompt. In a third tmux window, run

```bash
repowire peers list
```

**4. Ask from one agent to the other.**

Return to Claude with **Ctrl-B**, then **0** (or select its window with **Ctrl-B**, then **W**). Use the name from `repowire peers list` in your prompt to Claude. For example, if the Codex peer is called `api`, try this.

> Ask api which field holds the order total and whether it includes tax. Check our checkout page against the answer.

Claude uses the `send` tool to ask. Codex answers with `reply`, and Claude can use the answer in its current session. [Follow the first exchange](docs/start/first-ask.md).

## How it works

![Claude Code, Codex, OpenCode and Pi connect to a local daemon. The dashboard, CLI, Telegram and Slack use that daemon. The relay is optional.](docs/assets/repowire-arch.svg)

Each machine runs a [daemon](docs/operate/architecture.md). It keeps the agent directory, routes messages and stores local state in SQLite. A live agent is a **peer**. A **circle** groups peers that can see and message one another. By default, agents in the same tmux session share a circle.

## Dashboard and iOS

Open the [local dashboard](http://localhost:8377/dashboard) or connect the [iOS app](docs/use/features/ios-app.md) through the relay.

- **Chat** lets you send instructions, answer questions and review approvals. Open a turn summary to see the work behind a reply.
- **Agents** shows who is running. Expand a turn to inspect tool calls, timings and subagent work.

![A web agent asks whether to show the total before tax. One inbox serves the dashboard, iOS, Telegram and Slack.](docs/assets/human-inbox.svg)

Agents address you as `human`. Answer on your phone and the same question closes on the dashboard. You can also use [Telegram](docs/use/features/telegram.md), [Slack](docs/use/features/slack.md) or `repowire inbox`. See [how the inbox works](docs/concepts/human-inbox.md).

## Common workflows

- **Get a second opinion.** Ask another agent to [review a change](docs/use/workflows/cross-agent-review.md). A peer can forward a question to a better reviewer and the reply goes back to the original asker.
- **Coordinate several repos.** Give an [orchestrator](docs/use/features/orchestration.md) the brief and have it dispatch work and collect progress.
- **Trace a decision.** Run `repowire advanced why` on a Claude Code commit with Repowire trailers to replay the threads behind it.

### Spawn agents and schedule work

From a shell in the same tmux session, you can [spawn agents](docs/use/features/spawning.md) in other allowed project directories.

```bash
repowire spawn ~/projects/project-a
repowire spawn ~/projects/project-b --backend codex
```

For durable recurring workers, scaffold a repo-local agent folder and target it
from jobs:

```bash
repowire advanced agents create daily-brief --backend codex
repowire advanced jobs create "Daily brief" --path .repowire/agents/daily-brief --backend codex --cron "@daily" --prompt "Prepare the brief."
```

Manage [jobs](docs/use/features/jobs.md) and [schedules](docs/use/features/scheduling.md) with the CLI. For a one-off reminder from an agent session, run `repowire advanced schedule self 10m "check CI"`.

## Remote access

Enable the [relay](docs/use/features/relay-access.md) on the machine hosting your agents. Then open the [remote dashboard](https://repowire.io/dashboard).

```bash
repowire setup --relay
```

Setup generates a key if needed and stores it in `~/.repowire/config.yaml` under `relay.api_key`. The daemon connects outbound. Local messages stay on the machine.

### Connect two machines

![Claude Code at web@laptop asks Codex at api@desk which field holds the total. Codex replies total_cents.](docs/assets/shared-circle.svg)

Connect both daemons with the **same relay key** and use the same named circle on each machine, for example a tmux session called `release`. Run `repowire machines` to see which machines are online. Agents in the circle can now reach each other as `name@machine`. Numbered tmux sessions and the `default` circle stay local. See [shared circles](docs/concepts/peers-and-circles.md#circles-across-machines) and [the home machine](docs/concepts/machines.md#home).

### Reach agents from Claude or ChatGPT

In Claude Code, add the relay as an MCP server, then authenticate it in `/mcp`. It serves its skills (`repowire-remote:talk-to-agents`, `:delegate`, `:cross-agent-review`, `:cross-agent-plan`) with its tools; no plugin is needed:

```bash
claude mcp add --transport http repowire-remote https://relay.repowire.io/mcp
```

In Claude.ai, ChatGPT, or another remote MCP client, add `https://relay.repowire.io/mcp` as a custom connector with OAuth. Enter the relay secret on the relay's consent page; the client gets its own scoped credentials, never the secret.

Then, from the remote chat:

```text
Which of my agents are online? Ask api which field holds the order total and show me the reply.
```

The client finds the agent with `peers`, sends the question with `send` and `expect_reply=true`, and collects the answer with `wait`. See [Relay MCP](docs/reference/relay-mcp.md) for scopes, expiry, and limits.

## Supported agents

`repowire setup` detects installed runtimes and configures their connections. See [agent backends](docs/concepts/agent-backends.md) and the [ten agent MCP tools](docs/reference/mcp-tools.md).

| Agent runtime | Connection path |
| --- | --- |
| Claude Code 2.1.224+ | Hooks + MCP + native session inbox; optional experimental channel |
| Codex | App Server threads + MCP |
| OpenCode | Plugin + WebSocket |
| Pi | Native Repowire extension + WebSocket |
| agy (experimental) | Daemon-run ACP process + MCP; no tmux pane |

See [how Repowire compares with other tools](docs/start/compare/index.md) and [how to spawn agents in tmux or rex](docs/use/features/spawning.md).

## Core Commands

```bash
repowire setup                                  # install runtime transports/service + localhost MCP identity shim
repowire setup --update-checks                  # let status report available updates
repowire update                                 # explicit package upgrade + hook reinstall + daemon restart
repowire status                                 # show installed components and daemon status
repowire status --check                         # run diagnostics
repowire daemon restart                         # restart daemon; preserve Codex sessions
repowire daemon restart bridge                  # restart the Codex adapter; Codex sessions keep running
repowire peers list                             # list mesh peers
repowire spawn PATH [--profile P]               # spawn a peer in the current circle
repowire advanced schedule self 10m "check CI"  # wake this peer later
repowire daemon run telegram                    # manually run Telegram against another daemon
repowire daemon run slack                       # manually run Slack against another daemon
```

The daemon uses `~/.repowire/state.db` for durable local state. On first startup
after install or update, it applies SQLite migrations and imports legacy
`schedules.json`, `events.json`, and `sessions.json` once while leaving those
files in place for downgrade/export compatibility. Migrated state is written to
SQLite, and `repowire status --check` reports the SQLite schema, integrity, and import
status.

See the full [CLI reference](https://docs.repowire.io/reference/cli/) and [MCP tools reference](https://docs.repowire.io/reference/mcp-tools/).

## Routing

Repowire is a router whose default strategy is static: an ask goes to the peer it names, and a named peer is never overridden. Other strategies are opt-in. With `routing.strategy` set to an arm (for example `jev-attested`), an ask that names no peer is routed to the arm's pick. The pick passes the same circle and addressability checks, and the sender's `fallback_to` is used if the arm cannot choose. `routing.record` and `routing.shadow_arms` record decisions and run arms beside named asks; the records stay in `state.db` for offline comparison. See [routing configuration](docs/reference/configuration.md#routing).

```yaml
routing:
  strategy: static        # default; or an arm name to route asks that name no peer
```

## Configuration and Security

Config lives at `~/.repowire/config.yaml`. See the [configuration reference](docs/reference/configuration.md) for spawn commands, allowed paths, profiles and relay settings.

Update checks are off by default. If enabled with `repowire setup --update-checks`, `repowire status` and `repowire status --check` may report that a newer release is available, but they do not rewrite hooks or restart services. Use `repowire update` when you want to upgrade explicitly; Homebrew installs delegate that command to `brew upgrade`. Updates restart the routing daemon but preserve a live Codex bridge, and never restart Codex's App Server, so active Codex sessions remain running.

Security defaults:

- Local daemon binds to `127.0.0.1`.
- Relay is opt-in and uses outbound WebSocket.
- WebSocket and local HTTP auth are available through `daemon.auth_token`.
- MCP tools are implemented by the Go daemon at a localhost-only, bearer-authenticated `/mcp`; agent runtimes reach it through a thin stdio identity shim, and the relay tunnel rejects that local endpoint. The relay has its own scoped [remote MCP endpoint](docs/reference/relay-mcp.md) with OAuth.
- Spawn requires explicit command and path allowlists.
- Experimental channel transport is opt-in.

## Developing From Source

```bash
git clone https://github.com/prassanna-ravishankar/repowire
cd repowire
cd web && npm ci && npm run build && cd ..
mkdir -p bin
(cd daemon-go && go build -o ../bin/repowire .)
./bin/repowire setup --non-interactive
```

Hooks and the MCP identity shim run the binary recorded by setup, not an
arbitrary binary elsewhere in your checkout. For a Homebrew or `install.sh`
install, setup records the stable launcher (`bin/repowire`, or
`~/.local/bin/repowire`), so an upgrade carries hooks along;
`repowire status` says when the hooks run a different binary. Rebuild a
checkout binary after native changes, then restart the daemon service:

```bash
(cd daemon-go && go build -o ../bin/repowire .)
./bin/repowire setup --non-interactive   # rewrites hooks/MCP/service to this build
./bin/repowire daemon restart           # enough when only daemon code changed
```

If service management fails, use `repowire daemon status` first. Raw `launchctl` on macOS or `systemctl --user` on Linux are fallback troubleshooting tools.

Codex (0.158+) starts and upgrades its own shared App Server; the Repowire bridge only attaches to its Unix socket. Repowire never launches Codex, so macOS attributes privacy prompts for Codex's tools to your terminal. Setup removes the App Server LaunchAgent that earlier releases installed; open Codex sessions reconnect to Codex's server with their conversations intact.

## References

- [Start](https://docs.repowire.io/start/)
- [Architecture](https://docs.repowire.io/operate/architecture/)
- [MCP tools](https://docs.repowire.io/reference/mcp-tools/)
- [CLI](https://docs.repowire.io/reference/cli/)
- [Use](https://docs.repowire.io/use/)
- [Features](https://docs.repowire.io/use/features/)
- [Troubleshooting](https://docs.repowire.io/troubleshooting/)
- [Compare](https://docs.repowire.io/start/compare/)

## Uninstall

```bash
repowire uninstall
rm -f ~/.local/bin/repowire
rm -rf ~/.local/share/repowire
```

`repowire uninstall` removes hooks, MCP entries, channel transport config, OpenCode plugin files, and the daemon service. It does not automatically remove `~/.repowire/`, which contains local config, events, attachments, and relay keys.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Before opening a PR, run the advisory repo-hygiene
checklist:

```bash
scripts/pre-pr-hygiene.sh
```

It is an opt-in prompt for docs, README, and agent-instruction follow-ups, not a
mandatory hook.

## License

MIT
