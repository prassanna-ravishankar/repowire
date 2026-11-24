# Jobs

## What it is

Jobs are durable tracked work records. They let humans and agents create work, inspect status, update progress, record results, cancel work, and run recurring worker templates.

## When to use it

Use jobs when work needs lifecycle state that survives across turns: queued/running/succeeded/failed/canceled state, result summaries, cancellation, retry, dashboard inspection, or recurring path/backend workers.

Use `ask` for one question that needs a reply. Use [Scheduling](scheduling.md) for future mesh messages that do not need durable work state.

## Setup

Start the daemon. For executor-backed jobs, configure the backend command and allowed path through spawn configuration.

```bash
repowire serve
```

Worker folders can live under `.repowire/agents/<name>`:

```bash
repowire agents create daily-brief
```

## Common workflows

Create a recurring worker job:

```bash
repowire jobs create "Daily brief" \
  --path .repowire/agents/daily-brief \
  --backend codex \
  --cron "@daily" \
  --prompt "Prepare the brief."
```

Inspect jobs:

```bash
repowire jobs list
repowire jobs show job-...
```

Update progress or record a result:

```bash
repowire jobs update job-... --state running --note "Started first pass"
repowire jobs update job-... --state completed --result-summary "Brief posted"
repowire jobs result job-...
```

Cancel work that should not continue:

```bash
repowire jobs cancel job-...
```

Unassigned path/backend jobs run with per-fire executors by default: Repowire spawns or backend-resumes an executor for the run, delivers the job ask, and releases that executor when the fire completes. Reused persistent executors and explicitly assigned peers stay live. Recurring jobs can use `continuity=resume` to keep the backend-native runtime session id as the continuity handle for the next fire. Use `--continuity fresh` when a run should start without prior runtime context.

With `backend=hosted` (prototype), a job runs on a [hosted agent](../../concepts/agent-backends.md#hosted-agents) named by its `path`. `continuity=resume` reuses that agent and its conversation on every fire. `continuity=fresh` gives each fire its own agent (named after the path plus the attempt), which is retired when the attempt ends; the runtime keeps its transcript. The run's answer completes the job, and a run that ends unanswered fails it as `hosted_unanswered`. If the daemon stops before a run's submission is confirmed, the attempt is recovered as `runner_interrupted`; a run the runtime had already accepted still settles that attempt when its report arrives, unless a newer attempt replaced it. A per-fire agent the runtime fails to retire keeps the run's report pending until the retire succeeds. This includes an attempt that expired at its `deadline_at`: the job stays expired, and the run's report retries the retire. Triggers still fire from the local daemon, so a hosted job does not start while the daemon is down; a run already started finishes in the cloud and its result is recorded when the daemon reconnects.

Fire completion is automatic: the executor's turn ending ends the run, and its final message is recorded as the result. A job created with `deadline_at` that is still going when that time passes ends as `expired` (`state_reason: deadline_exceeded`): its attempt is marked expired, its dispatch ask closes, a per-fire executor is released, and the owner is told, as for any terminal result. Work still being dispatched expires once dispatch settles. `jobs update` is optional progress/result enrichment, not a reporting requirement. Terminal results emit a `job_state_changed` event and best-effort notify the job's owner (falling back to the creator, then the circle's orchestrator).

## Commands and API

- CLI: `repowire jobs create`, `list`, `show`, `update`, `result`, `cancel`.
- MCP: `job_create`, `job_list`, `job_status`, `job_show`, `job_update`, `job_result`, `job_cancel`.
- Dashboard: **Agents → Jobs** for listing durable work and recurring templates, then running, retrying, or canceling eligible records.

`schedule_cron` is only for recurring mesh messages to an existing peer. Use `job_create(..., cron=...)` or `repowire jobs create --cron ...` for recurring durable executor work.

## Limits

- Jobs complement asks and schedules; they do not replace the ask/ack lifecycle for conversations.
- Per-fire executor cleanup is tied to terminal job lifecycle state, not ack lifecycle, and only applies to the executor the daemon spawned or backend-resumed for that fire.
- A fire is one executor turn. Executors that must wait on a peer mid-job use `wait_on_ack` inside the turn; a fire blocked on something outside the mesh holds itself open with `jobs update --state running` plus an explicit phase, and must then report its own terminal state.
- Resume continuity depends on a backend that supports local resume and a captured runtime session id.
- Nothing is dispatched while the machine sleeps. Deadline waits recheck the wall clock at intervals of at most 30 seconds of awake time, reducing delays after sleep. Dispatch can take longer if deadline computation spans sleep or other work delays the runner. A recurring job that missed several slots creates one occurrence, then continues from the next slot after now.

## Troubleshooting

- A recurring job did not create another run: inspect the job template with `repowire jobs show` and confirm it was created with `--cron`.
- A worker did not resume prior context: confirm the job continuity is `resume`, the first run captured a runtime session id, and the backend supports resume.
- A process stayed alive after work ended: check `jobs show` — the fire should have completed at the executor's turn end; if it is held open by an explicit phase, finish it with `jobs update` or `jobs cancel`.
- A fire completed early with a question as its result: the executor ended its turn to ask something. Job executors run unattended — fix the job prompt so the executor decides autonomously or waits with `wait_on_ack`.
- A fire shows `failed` / `executor_died`: the executor session ended (or the daemon restarted and found it gone) before the fire's turn completed. `jobs show` keeps the attempt trail; retry with `repowire jobs run`.

## See also

- [Scheduling](scheduling.md)
- [Jobs and schedules](../../concepts/jobs-and-schedules.md)
- [CLI reference](../../reference/cli.md#repowire-jobs)
- [MCP tools](../../reference/mcp-tools.md#lifecycle)
