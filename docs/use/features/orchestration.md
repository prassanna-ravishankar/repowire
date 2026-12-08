# Orchestration

## What it is

Orchestration is using one peer as a coordinator for other peers. An orchestrator dispatches work, collects status, routes reviews, schedules check-ins, and keeps multi-repo or multi-agent work moving.

## When to use it

Use orchestration when work spans multiple peers, repositories, backends, or time windows and needs explicit coordination. Use a direct `send` for one-off messages that do not need a coordinator.

## Setup

Any normal agent session can act as an orchestrator. A long-running coordinator should claim the orchestrator role:

```bash
repowire peers claim-role orchestrator
```

After upgrading Repowire, take the new workspace templates (your edits are kept as `.bak` files; `setup` and `update` print a hint when they have drifted):

```bash
repowire orchestrator diff
repowire orchestrator update
```

Persona helpers can make routing policy explicit:

```bash
repowire orchestrator persona ...
```

## Common workflows

- Claim or repair the orchestrator role for a coordinator peer.
- Check `peers` (the orchestrator is the row with role `orchestrator`) before dispatching long-running work.
- Dispatch handoffs that need an answer with `send(..., expect_reply=true)`.
- Use [Jobs](jobs.md) when delegated work needs durable lifecycle and result tracking.
- Track review work where the PR lives: GitHub review requests or your tracker.
- Schedule check-ins so the orchestrator wakes itself or workers later.
- Pair the orchestrator with a persona when routing policy should be explicit.

## Commands and API

- CLI: `repowire peers claim-role orchestrator`, `repowire orchestrator diff|update`, `repowire orchestrator persona ...`.
- MCP: the ten agent tools (`send`, `reply`, `forward`, `wait`, `inbox`, `read`, `peers`, `spawn`, `stop`, `describe`). Jobs, schedules and orchestrator role repair are CLI-only.

## Limits

- The orchestrator is a workflow role, not a magic global scheduler.
- It works best when the human gives explicit goals, scope, handoff expectations, and closure criteria.
- Long-running coordination still depends on peers acking asks or updating jobs.
- Role data is mesh state; do not infer routing-sensitive identity from display names.

## Troubleshooting

- Cross-circle asks are unexpectedly blocked: check the resolved peer identity, role, and circle with `peers`.
- Handoffs are lost: use tracked asks or jobs rather than untracked notifications.
- Status is stale: run `peers`, inspect open threads with `inbox`, and check for ghost peers.

## See also

- [Orchestrator pattern](../../concepts/orchestrator.md)
- [Personas](../../concepts/personas.md)
- [Orchestrator coordination workflow](../workflows/orchestrator-coordination.md)
- [CLI reference](../../reference/cli.md#repowire-orchestrator-persona)
- [MCP tools](../../reference/mcp-tools.md#peers)
