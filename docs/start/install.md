# Install

Repowire runs on macOS and Linux without Python. The default Claude Code workflow uses tmux. Codex, OpenCode and Pi can connect without it. See [spawning](../use/features/spawning.md) for tmux and rex options.

## Homebrew (recommended)

```bash
brew install prassanna-ravishankar/repowire/repowire
repowire setup
```

Homebrew upgrades work through either `brew upgrade repowire` or
`repowire update`.

Agents that were already running keep their hooks on the old binary until
those hooks are replaced. `repowire update` tells you when that is the case;
`repowire peers rehook --stale --apply` replaces them without restarting the
agents.

## Native installer

```bash
curl -fsSL https://github.com/prassanna-ravishankar/repowire/releases/latest/download/install.sh | sh
```

The installer detects the current OS and architecture, downloads the matching
GitHub Release archive, verifies its SHA-256 checksum, and then runs [setup](setup.md).

Set `REPOWIRE_VERSION=v0.X.Y`, `REPOWIRE_INSTALL_DIR`, or `REPOWIRE_BIN_DIR`
before running the installer to pin a version or choose alternate locations.

## What gets installed

The release archive ships:

- The native `repowire` CLI and daemon (HTTP + WebSocket on `127.0.0.1:8377`).
- The daemon-owned Streamable HTTP MCP implementation and per-agent stdio identity shim.
- Native hook/ws-hook handlers for every detected agent runtime.
- Embedded OpenCode, Pi, Claude channel, and orchestrator workspace assets.
- The Next.js dashboard, pre-built and served from the daemon at `/dashboard`.

The installer runs [setup](setup.md) after placing the files, wiring hooks and
starting the local daemon.

Repowire's own skills (delegate, review, plan, patterns) come with the MCP
server that setup registers, as `repowire:<skill>`, so there is nothing more to
install; see [Skills](../use/features/skills.md). Repowire does not install
third-party agent skills. If you want reusable `SKILL.md` packages, use a
skills installer such as [Vercel Labs `skills`](https://github.com/vercel-labs/skills)
alongside Repowire.

## Verify

```bash
repowire --version
repowire peers whoami    # this session is on the mesh
repowire peers           # the other agents
repowire status --check  # health and drift checks
```

If `peers whoami` or `peers` fails, run `repowire setup` again and recheck;
don't start a second daemon.
