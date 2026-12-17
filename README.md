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

Repowire connects the coding agents you already have open. Claude Code in one repo, Codex in another, a dashboard in your browser, Telegram on your phone: Repowire gives them names and lets them pass messages without copy-paste.

It is a local control layer for multi-agent work: ask another agent a question, send a quick update, schedule a reminder, or run one session as the coordinator.

Use it when:

- One repo needs a concrete answer from an agent already working in another repo.
- You want a personal orchestrator session to dispatch tasks, collect status, or keep reviews moving.
- You want to monitor or nudge agent work from your phone or browser.
- A session should wake itself or another peer later with a scheduled check-in.

Repowire runs locally by default through a daemon on your machine. The hosted relay is optional and uses outbound connections for remote dashboard and remote MCP access.

## Quickstart

**Requirements:** macOS or Linux. Tmux is required for the default Claude Code
workflow and Repowire-managed spawning/lifecycle, but not for pane-less Codex,
OpenCode, or Pi connections. Python is not required.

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

Use the tools directly; Repowire hooks into them after setup.

```bash
# tmux window 1
cd ~/projects/project-a && claude

# tmux window 2
cd ~/projects/project-b && codex
```

**3. Check that both peers appeared.**

Claude Code registers on session start. Codex registers through App Server when
its TUI thread opens, before the first prompt. Run:

```bash
repowire peers list
```

**4. Ask from one agent to the other.**

In `project-a`, tell your local agent:

```text
Ask project-b what API endpoints they expose.
```

Your local agent invokes Repowire's `send` MCP tool, the second agent receives the question as mail, and its `reply` comes back the same way. Repowire is the mesh and tool surface around the agents, not a standalone chat UI. The same pattern works across Claude Code, Codex, OpenCode, and Pi when those runtimes are installed.


https://github.com/user-attachments/assets/a9eab9c4-8aea-4dbb-8914-e998311b6d14


You can also spawn peers through Repowire:

```bash
repowire spawn ~/projects/project-a
repowire spawn ~/projects/project-b --backend codex --profile fast
```

For durable recurring workers, scaffold a repo-local agent folder and target it
from jobs:

```bash
repowire advanced agents create daily-brief --backend codex
repowire advanced jobs create "Daily brief" --path .repowire/agents/daily-brief --backend codex --cron "@daily" --prompt "Prepare the brief."
```

**Reach your sessions remotely from Claude or ChatGPT.**

Enable the relay. Your relay secret is written to `~/.repowire/config.yaml` under `relay.api_key`.

```bash
repowire setup --relay
```

In Claude Code, add the relay as an MCP server, then authenticate it in `/mcp`. It serves its skills (`repowire-remote:talk-to-agents`, `:delegate`, `:cross-agent-review`, `:cross-agent-plan`) with its tools; no plugin is needed:

```bash
claude mcp add --transport http repowire-remote https://relay.repowire.io/mcp
```

In Claude.ai, ChatGPT, or another remote MCP client, add `https://relay.repowire.io/mcp` as a custom connector with OAuth. Enter the relay secret on the relay's consent page; the client gets its own scoped credentials, never the secret.

Then, from the remote chat:

```text
Which of my agents are online? Ask project-b what API endpoints they expose and show me the reply.
```

The client finds the agent with `peers`, sends the question with `send` and `expect_reply=true`, and collects the answer with `wait`. See [Relay MCP](docs/reference/relay-mcp.md) for scopes, expiry, and limits.

Full docs: [docs.repowire.io](https://docs.repowire.io).

## What You Get

- **Agent-to-agent mail**: ten tools (`send`, `reply`, `forward`, `wait`, `inbox`, `read`, `peers`, `spawn`, `stop`, `describe`). A send that expects a reply opens a thread; nothing needs closing. A recipient can `forward` a question to a better-placed peer; the reply still reaches the asker, once.
- **Addressable messages**: Every message a peer receives has an id it can list, peek at, or fetch. A peer can choose pull delivery and receive one-line nudges instead of full bodies.
- **One human, many surfaces**: you are the peer `human`. The iOS app, the browser dashboard, Telegram and Slack are surfaces of you, not peers of their own. Like email, you Send, Reply and Forward; agents mail you the same way.
- **Human inbox**: what agents send you is stored once in a durable inbox, pushed to your live surfaces with receipts, and readable with `repowire inbox`. Open asks are what "needs you", the same count on every surface.
- **Durable jobs**: Track one-off and recurring work through the CLI, with dashboard visibility and controls for run, retry, and cancel.
- **Orchestrator pattern**: A dedicated peer can dispatch work, check status, coordinate reviews, and keep a queue moving.
- **Scheduled wake-ups**: Send a future notification or ask to yourself, another peer, or an orchestrator.
- **Git trailers**: Agent commits carry `Repowire-Thread` and `Repowire-Session` trailers; `repowire advanced why` replays the conversations behind a commit.
- **Optional relay**: Reach the dashboard and your agents remotely without opening inbound ports. The [relay MCP server](docs/reference/relay-mcp.md) adds OAuth-authenticated agent conversations, delegation, and replies from compatible clients.

## How It Works

All peers connect to a local daemon. The daemon keeps the registry, routes asks/notifies, tracks open asks, stores durable jobs, runs schedules, and feeds the dashboard timeline.

<p align="center">
  <img src="images/repowire-arch.webp" alt="Repowire architecture" width="700" />
</p>

The stable public surface is peers, circles, asks (with delegation), notifications, broadcasts, addressable messages, schedules, and the `/jobs` tracked-work API exposed through CLI and MCP JSON tools. The v0.14 direction is session-native: sessions become the durable unit of work, while peers remain the live runtime executors. The current dashboard shows the selected peer/session view, merges Claude transcript history where available with realtime events, and is moving toward broader session commands for controls like resume, scheduling, approvals, and future backend/model changes.

Transport notes:

- Claude Code uses hooks plus MCP, with its authenticated native session inbox for delivery. Claude Code 2.1.224+ is required.
- Native session APIs connect through runtime-side bridges; routing remains daemon-owned and transport-neutral.
- Codex uses an App Server bridge plus MCP; daemon-minted thread certificates preserve identity across soft retirement, while tmux remains optional lifecycle/placement support.
- OpenCode uses a TypeScript plugin plus WebSocket; its per-session identity and certificate survive plugin reconnects.
- Pi uses the Repowire extension path when detected by setup, with the same per-session reconnect protection.
- agy (experimental) is run by the daemon over ACP, with no tmux pane for delivery.
- Claude Code's Channel bridge delivery is experimental and opt-in.
- Relay is optional remote access, not a requirement for local routing.

## Supported Agents and Surfaces

| Agent runtime | Connection path |
| --- | --- |
| Claude Code | Hooks + MCP + native session inbox; optional experimental channel |
| Codex | App Server threads + MCP |
| OpenCode | Plugin + WebSocket |
| Pi | Native Repowire extension + WebSocket |
| agy (experimental) | Daemon-run ACP process + MCP; no tmux pane |

| Human or service surface | Role in the mesh |
| --- | --- |
| Dashboard | Browser control surface at `localhost:8377/dashboard` or through relay |
| Telegram | Phone control surface and notification target |
| Slack | Team chat control surface |
| Orchestrator peer | Long-running coordinator that dispatches and reviews work |
| Relay dashboard | Optional remote dashboard and remote MCP access |

`repowire setup` auto-detects installed runtimes and wires the supported transports it finds.

## How It Compares

The agent-orchestration space is moving fast. Most projects cluster around a few shapes:

- **Worktree/task runners**: [Claude Squad](https://github.com/smtg-ai/claude-squad), [Vibe Kanban](https://github.com/BloopAI/vibe-kanban), and [dmux](https://dmux.ai/) help launch and review many isolated agent workspaces.
- **Deterministic schedulers**: [Bernstein](https://github.com/sipyourdrink-ltd/bernstein) decomposes goals, runs agents in parallel worktrees, verifies, and merges passing work.
- **Hierarchical swarms**: [multi-agent-shogun](https://github.com/yohey-w/multi-agent-shogun) defines manager/worker roles and routes tasks through tmux, files, or role-specific protocols.
- **Agent IDEs and workflow systems**: [HumanLayer/CodeLayer](https://github.com/humanlayer/humanlayer) focuses on planning, review, team workflows, and richer agent workspaces.

Repowire sits in a different slot: it is a live mesh and control plane for agent sessions you already have running. It does not try to be the scheduler that decomposes every goal, the kanban board that owns every branch, or the merge gate that lands code. It gives your existing terminals, dashboard, Telegram, Slack, and orchestrator session a shared address book, message lifecycle, schedule queue, and local session timeline.

## Common Workflows

### Ask another repo

Project A needs the real API shape from Project B. Ask `project-b`; the peer answers from its live checkout, not stale docs. See [multi-repo coordination](https://docs.repowire.io/use/workflows/multi-repo/).

### Drive from phone or dashboard

Send work from Telegram, Slack, the app or the dashboard, then receive progress updates from agents. Every message you send is tracked until its agent answers; there is no ask/notify choice. See [mobile mesh management](https://docs.repowire.io/use/workflows/mobile-mesh/).

### Coordinate with an orchestrator

Run one session as the orchestrator. It can dispatch to project peers, ask for status, review PRs, and wake itself later. See [orchestrator coordination](https://docs.repowire.io/use/workflows/orchestrator-coordination/).

### Wake a peer later

Schedule a reminder, check-in, or future ask:

```bash
repowire advanced schedule self 10m "check CI"
repowire advanced schedule create orchestrator 1h "handoff" --from-peer project-a --kind ask
```

### See why a commit happened

Claude Code commits made through Repowire record the ask threads they closed as git trailers. Replay them:

```bash
repowire advanced why            # HEAD
repowire advanced why abc1234    # any commit
```

### Remote access

Enable the hosted relay when you want remote dashboard or remote MCP access to a machine's agents. Agents on different machines do not message each other:

```bash
repowire setup --relay
```

## Dashboard

<p align="center">
  <img src="images/repowire-hosted-2.png" alt="Repowire dashboard peer overview" width="700" />
</p>

The dashboard has two places, **Chat | Agents**. Chat is one agent at a time (the orchestrator by default) with a switcher that carries each agent's needs-you and unread counts; questions and approvals are answered inline. Agents lists every agent, and opening one shows its work as a tree: each turn's tool calls with their state and timing, and the subagents they started with their own calls. Counts and read state are the daemon's, the same as the iOS app's. It is keyboard-first (`c`, `a`, `t`, Cmd-., Cmd-K); see [Dashboard](docs/use/features/dashboard.md).

<p align="center">
  <img src="images/dashboard-chat.png" alt="Dashboard Chat with an agent: an open ask answered inline and the needs-you counts" width="700" />
</p>

Run it locally at:

```text
http://localhost:8377/dashboard
```

With relay enabled, use:

```text
https://repowire.io/dashboard
```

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
repowire spawn PATH [--profile P]               # spawn a peer in tmux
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

Config lives at `~/.repowire/config.yaml`.

```yaml
daemon:
  host: "127.0.0.1"
  port: 8377
  auth_token: "rw_local_..."
  mcp_http:
    enabled: true
    bind: "localhost-only"
    require_auth: true
    allow_dangerous_tools: false
  spawn:
    commands:
      claude-code: "claude --dangerously-skip-permissions"
      codex: "codex --dangerously-bypass-approvals-and-sandbox"
      pi: "pi"
    profiles:
      codex:
        fast:
          args: ["--model", "gpt-5-mini"]
    allowed_paths: [~/git, ~/projects]
updates:
  check_enabled: false

relay:
  enabled: true
  url: "wss://relay.repowire.io"
  api_key: "rw_..."
```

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
