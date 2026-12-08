# Orchestrator coordination

When the mesh has more than a few peers, manually routing work between them gets old. An orchestrator peer is the workflow that fixes this: one long-running session that picks up tasks, dispatches them to the right project peer, tracks progress, and reviews work as it lands.

## Setup

Spawn the orchestrator in its own tmux window:

```bash
cd ~/orchestrator && claude
```

In that session, register it as an orchestrator (just metadata):

```text
set role to orchestrator
```

Or simply work in a session named `orchestrator` — by convention other peers will treat any peer with `role=orchestrator` as the dispatch point. The role field shows up in `peers`.

## The loop

1. **Scan** the work queue. GitHub Project, beads, a markdown checklist — whatever your team uses.
2. **Dispatch**: `send(project_a, "claim this task: <brief>", expect_reply=true)` when you need an answer back, or create a job when the task needs durable lifecycle/result tracking. Flip the board item to `In Progress`.
3. **Receive** progress as mail from project peers. `describe("working on X")` on each peer keeps the dashboard honest.
4. **Review** completed work: the PRs your tracker or GitHub review requests say you owe a look.
5. **Release** when a batch lands. Tag, push, notify the team channel.

## Active fan-out

When items are independent, split them into parallel lanes rather than waiting
for one peer to finish before dispatching the next. A good split has one owner,
one worktree, and one clear reporting path per lane. Use separate review or
plan-critique lanes when they can run without touching the same files.

For each fan-out, schedule a watchdog wake before the lane can go stale:

```bash
repowire advanced schedule self 2026-05-20T15:30:00Z "watchdog: check project-a auth refactor lane and update board only if state changed"
```

Keep durable writes quiet. The board owns item state, peer descriptions own
current focus, session timelines or reports own detailed history, and memory
owns only lessons that should change future behavior.

One-off external shortcuts are a local policy choice, not a universal
orchestrator rule. Configure that in the workspace instructions for your team;
do not bake a generic ban into the pattern.

## Before dispatching

Call `peers()` first to confirm a live orchestrator (you) is present in the target circle: it is the row with role `orchestrator`. This is a presence check, not a mesh snapshot.

Useful when you have two orchestrators (one Claude Code, one Codex; an observer alongside a driver) and want to avoid double-claiming work.

## Co-orchestrators

A second orchestrator can run in parallel as an observer or learner. Use `peers` to see each other. Common shape:

- **Driver** (claude-code) — dispatches and reviews.
- **Observer** (Codex, OpenCode, or Pi) — watches the mesh log, runs the same review pass after the driver, surfaces findings the driver missed.

Pairing runtimes also hedges against rate limits and credit caps on either side.

## Scheduled check-ins

Schedules are the CLI's (`repowire advanced schedule`) or the runtime's own scheduler: `repowire advanced schedule create PEER WHEN TEXT` defers a single future message, plain or, with `--kind ask`, one that expects a reply. `--cron` makes it recurring, and `repowire advanced schedule self WHEN TEXT` is the convenience form for self-wake reminders.

Use `--kind ask` for scheduled checkpoints, reviews, and handoffs that need an
answer. Keep the default for reminders, nudges, and FYIs where no reply is
expected.

Typical uses:

- Wake yourself in 25 minutes to check on a long-running migration peer.
- Nudge a peer for a status update at the top of the hour, once or on a cron cadence.
- Schedule a release tag right after the freeze window ends.

## When to skip the orchestrator

- Two peers, ad-hoc work. Talk directly.
- One-off bursts. The board overhead isn't worth it.
- Heterogeneous tasks with no shared queue. The orchestrator helps when there's a queue to drain.

## See also

- [Concepts: orchestrator pattern](../../concepts/orchestrator.md) — same idea, less how-to.
- [`peers`](../../reference/mcp-tools.md#peers) (the orchestrator is the row with role `orchestrator`) and [`send`](../../reference/mcp-tools.md#send); schedules are the runtime's own scheduler or `repowire advanced schedule`.
