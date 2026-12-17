# Jobs

## What it is

Jobs are durable tracked work records. They let humans and agents create work, inspect status, update progress, record results, cancel work, and run recurring worker templates.

## When to use it

Use jobs when work needs lifecycle state that survives across turns: queued/running/succeeded/failed/canceled state, result summaries, cancellation, retry, dashboard inspection, or recurring path/backend workers.

Use `send` with `expect_reply` for one question that needs a reply. Use [Scheduling](scheduling.md) for future mesh messages that do not need durable work state.

## Setup

Start the daemon. For executor-backed jobs, configure the backend command and allowed path through spawn configuration.

```bash
repowire daemon run
```

Worker folders can live under `.repowire/agents/<name>`:

```bash
repowire advanced agents create daily-brief
```

## Common workflows

Create a recurring worker job:

```bash
repowire advanced jobs create "Daily brief" \
  --path .repowire/agents/daily-brief \
  --backend codex \
  --cron "@daily" \
  --prompt "Prepare the brief."
```

Inspect jobs:

```bash
repowire advanced jobs list
repowire advanced jobs show job-...
```

Update progress or record a result:

```bash
repowire advanced jobs update job-... --state running --note "Started first pass"
repowire advanced jobs update job-... --state completed --result-summary "Brief posted"
repowire advanced jobs result job-...
```

Cancel work that should not continue:

```bash
repowire advanced jobs cancel job-...
```

Unassigned path/backend jobs run with per-fire executors by default: Repowire spawns or backend-resumes an executor for the run, delivers the job ask, and releases that executor when the fire completes. Reused persistent executors and explicitly assigned peers stay live. Recurring jobs can use `continuity=resume` to keep the backend-native runtime session id as the continuity handle for the next fire. Use `--continuity fresh` when a run should start without prior runtime context.

Fire completion is automatic: the executor's turn ending ends the run, and its final message is recorded as the result. A job created with `deadline_at` that is still going when that time passes ends as `expired` (`state_reason: deadline_exceeded`): its attempt is marked expired, its dispatch ask closes, a per-fire executor is released, and the owner is told, as for any terminal result. Work still being dispatched expires once dispatch settles. `jobs update` is optional progress/result enrichment, not a reporting requirement. Terminal results emit a `job_state_changed` event and best-effort notify the job's owner (falling back to the creator, then the circle's orchestrator).

## Commands and API

- CLI: `repowire advanced jobs create`, `list`, `show`, `update`, `result`, `cancel`.
- MCP: none. Jobs left the agent tools; agents and people both use the CLI.
- Dashboard: **Agents → Jobs** for listing durable work and recurring templates, then running, retrying, or canceling eligible records. Its sections (active, needs attention, closed) and counts follow each job's `group` as the daemon gives it, so a failure older than 7 days is closed, not needing attention. Against a daemon too old to send `group`, the dashboard groups by state.

A cron schedule is only for recurring mesh messages to an existing peer. Use `repowire advanced jobs create --cron ...` for recurring durable executor work.

## Inspect recorded runs in the dashboard

Open **Agents → Jobs**, then select a recurring job. **Recorded runs** shows one
mark per retained work record, newest first in daemon order. Marks are evenly
spaced: their size and distance do not represent duration or elapsed time. Each
mark names its state; an unusable recorded timestamp stays **Unknown**.

Select a mark to open that exact run in the existing job detail view, including
its recorded report, output names and attempts when available. Retries remain
attempts within the same run. **Back** returns to the same loaded history; use
**Load older runs** for another page, or refresh the history to start from the
newest records. Failed reads remain visible and do not become an empty history.

This is retained history, not a complete schedule ledger. Expired records and
unrecorded fires are not counted as successes or failures, and the dashboard
calculates no completion rates or durations. **Completed** means the agent
recorded a final report; it does not independently verify that report's outcome.
Run history requires a daemon with the [recurring run-history endpoint](../../reference/http-api.md#recurring-job-run-history).

## Limits

- Jobs complement mail and schedules; they do not replace a thread for conversations.
- Per-fire executor cleanup is tied to terminal job lifecycle state, not to replies, and only applies to the executor the daemon spawned or backend-resumed for that fire.
- A fire is one executor turn. Executors that must wait on a peer mid-job `send` with `expect_reply` and `wait` inside the turn; a fire blocked on something outside the mesh holds itself open with `jobs update --state running` plus an explicit phase, and must then report its own terminal state.
- Resume continuity depends on a backend that supports local resume and a captured runtime session id.
- Nothing is dispatched while the machine sleeps. Deadline waits recheck the wall clock at intervals of at most 30 seconds of awake time, reducing delays after sleep. Dispatch can take longer if deadline computation spans sleep or other work delays the runner. A recurring job that missed several slots creates one occurrence, then continues from the next slot after now.

## Troubleshooting

- A recurring job did not create another run: inspect the job template with `repowire advanced jobs show` and confirm it was created with `--cron`.
- A worker did not resume prior context: confirm the job continuity is `resume`, the first run captured a runtime session id, and the backend supports resume.
- A process stayed alive after work ended: check `jobs show` — the fire should have completed at the executor's turn end; if it is held open by an explicit phase, finish it with `jobs update` or `jobs cancel`.
- A fire completed early with a question as its result: the executor ended its turn to ask something. Job executors run unattended — fix the job prompt so the executor decides autonomously or waits with `wait`.
- A fire shows `failed` / `executor_died`: the executor session ended (or the daemon restarted and found it gone) before the fire's turn completed. `jobs show` keeps the attempt trail; retry with `repowire advanced jobs run`.
- A retry answers 409 "Job moved on since it was read": another retry, or a cancel or deadline, changed the job first. Read it with `jobs show` and decide again.

## See also

- [Scheduling](scheduling.md)
- [Jobs and schedules](../../concepts/jobs-and-schedules.md)
- [CLI reference](../../reference/cli.md#advanced-jobs)
- [MCP tools](../../reference/mcp-tools.md#lifecycle)
