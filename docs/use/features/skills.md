# Skills

## What it is

Repowire ships mesh usage patterns as backend-agnostic `SKILL.md` recipes. Skills teach agents how to use ask/ack, notify, broadcast, peer discovery, review, planning, and delegation flows without changing daemon semantics.

## When to use it

Use skills when an agent should load a repeatable workflow recipe instead of rediscovering mesh conventions from scratch.

Use the normal CLI/MCP references when you need exact command or tool schemas.

## Setup

The skills live in `daemon-go/skills/`, one directory each, and are built into the `repowire` binary.

**Served over MCP.** The `repowire` MCP server that `repowire setup` registers serves `repowire-patterns`, `cross-agent-review`, `cross-agent-plan` and `delegate` through the MCP Skills extension (`io.modelcontextprotocol/skills`). A client that supports the extension lists them as `repowire:<name>` with nothing to install, and each release's binary serves that release's text. Claude Code supports it from 2.1.331. Details: [MCP tools: Skills](../../reference/mcp-tools.md#skills).

**Installed as files.** If your client does not list the `repowire:*` skills (an older version, or a mode or organization setting that does not load MCP skills), install the four with `npx skills`, or one of them by its directory:

```bash
npx skills add https://github.com/prassanna-ravishankar/repowire/tree/main/daemon-go/skills
npx skills add https://github.com/prassanna-ravishankar/repowire/tree/main/daemon-go/skills/cross-agent-review
```

The repository root is not the pack: it also holds the relay companion's skills of the same names. If you installed with `npx skills add prassanna-ravishankar/repowire` before this release, `cross-agent-plan` and `cross-agent-review` may now resolve to the relay versions on update. Run the pack command above once, in the scope you installed in (add `-g` if you installed globally): it replaces the installed copies and tracks the new path.

### Retired Claude Code plugins

Earlier releases also shipped these skills as Claude Code plugins (`repowire@repowire`, and `repowire-remote@repowire` for the relay). Both are retired. A client that loads MCP skills lists a plugin's copy beside the served one, so uninstall them; the daemon, hooks and MCP entry stay:

```bash
claude plugin uninstall repowire@repowire
claude plugin uninstall repowire-remote@repowire
claude plugin marketplace remove repowire
```

## Common workflows

The pack:

- `repowire-patterns` — ask/ack vs notify, broadcast, peer discovery, and cross-agent workflows.
- `cross-agent-review` — have a different agent backend review your work.
- `cross-agent-plan` — get an independent plan from a different backend.
- `delegate` — hand a task to a peer and track its reply.

Cross-agent and delegate skills resolve backends in this order:

1. Explicit user argument.
2. Matching config default from `repowire advanced config get skills.<key>`.
3. Safe fallback to an available different backend, or ask for direction.

## Commands and API

Defaults live in `~/.repowire/config.yaml`:

```yaml
skills:
  default_backend: codex
  default_reviewer_backend: codex
  default_planner_backend: pi
  default_delegate_backend: codex
  default_circle: default
```

`repowire advanced config get skills.default_reviewer_backend` is the read-only seam skills use to fetch defaults without parsing YAML directly.

## Limits

- Skills call existing `mcp__repowire__*` tools with CLI fallbacks.
- Skills do not change daemon, hook, or command semantics.
- `repowire setup` remains the supported install path for Repowire itself.
- Backend choices should be parameterized; review/plan skills should not default to the current backend for independent review.

## Troubleshooting

- A skill picked the wrong backend: inspect the explicit invocation and `skills.*` config defaults.
- A skill cannot find Repowire tools: confirm `repowire setup` installed the MCP server for that runtime.
- A skill is listed twice: uninstall the retired plugins (see above).

## See also

- [Cross-agent review workflow](../workflows/cross-agent-review.md)
- [MCP tools](../../reference/mcp-tools.md)

## Relay skills

The relay's MCP server serves its own four skills (`talk-to-agents`, `delegate`, `cross-agent-review`, `cross-agent-plan`) with its remote tools, listed as `repowire-remote:<name>` when the server is added under that name. See [Relay MCP](../../reference/relay-mcp.md#skills). The remote surface is a scoped companion to the local daemon MCP tools.
