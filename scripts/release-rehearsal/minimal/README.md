# Minimal proposal against the existing rollout helpers

Candidate: `61228080beb937e95f0a00236f3b5c07dfd94695` (schema 24).
Previous release: `v0.22.2` / `1e6b729b` (schema 24).
Main CI `47280550207` and Docs `47280552548` passed at the candidate.

The parent directory's Python prototype is preserved, unused, and superseded
by this proposal. Do not merge, install or run that prototype. These five patches
are against the existing operator helpers, with no new runtime or release system:

- `safe-merge.sh.patch`: require the reviewed full head SHA, verify it before
  and after fetching checks, propagate merge failures, require MERGED at that
  head, and compare the actual squash tree with that head on its actual parent.
- `switch-with-watchdog.sh.patch`: require explicit schemas and refuse unequal
  schemas; verify the old serving binary/schema; stop the serving process and
  require its PID/listener gone before changing the launcher; roll back only the
  binary, retaining DB/WAL/config. Before any sandbox signal, pidfile must be
  positive numeric and match the unique listener, executable and launcher argv;
  an absent listener never signals a pidfile and refuses a still-live PID. Missing isolation refuses the switch.
- `rehearse-bundle.sh.patch`: parameterize the existing owned worktree/log paths
  and require the exact checked-out candidate instead of fetching/checking out
  someone else's worktree; tracked edits refuse the build. Smoke and cleanup
  statuses both propagate, with cleanup attempted after smoke failure. Existing
  smoke socket isolation stays unchanged.
- `two-machine-up.sh.patch`: parameterize owned paths, require that exact SHA,
  refuse tracked edits, an existing directory or occupied loopback ports. Source
  pin uses full SHA; bundle version uses the same short8 suffix as the builder.
  The existing local
  relay and fresh throwaway key stay unchanged.
- `smoke.sh.patch`: return nonzero when the smoke failure count is nonzero.

## Direct compatibility check for this exact pair

Compared v0.22.2 to 61228080 directly. `main.go`, config parsing,
`state/{migrate,store,legacy_import,snapshots,retention}.go`, and
`service/{acp_reconcile,inbox_quiet,job_completion,job_runner}.go` are byte-identical.
The schema remains 24; store opening skips migration at that version.
Only `state/conversation.go` and `state/work.go` changed in production state code:
new message-ID SELECT and job-window SELECT predicates against existing columns.
No new schema, data rewrite or persisted state enum is introduced. Hub startup
adds the inbox label callback; Telegram adds echo/keyboard behavior using existing
push records; setup adds private log permissions. These are runtime/permission
changes, not a one-way DB conversion.

Before using the patched watchdog, repeat that direct comparison on the exact
old release and built candidate, verify the serving old binary/version and the
candidate's build source, and run the existing config gate. If migrations or
startup compatibility differ, stop for review. This helper deliberately has no
migration restore policy. Do not infer compatibility from equal schema alone.

## Validation and remaining risk

Patches apply to copies of the current shared helpers; all patched shell files
pass `bash -n`. Targeted lightweight checks exercise the actual extracted stop
function against a disposable child: wrong PID, absent listener/stale pidfile,
wrong executable, wrong argv and negative PID all leave it alive. The actual
report/cleanup tail propagates all four smoke/cleanup success/failure combinations
while always attempting cleanup; the smoke failure-count exit predicate is tested.
Temporary git fixtures prove both builders refuse tracked edits before building
and full-SHA input derives the same short8 bundle version. No shared files changed. No heavy rehearsal or live switch ran.
The earlier nine Python prototype tests do not validate these shell patches.
After independent review, use the existing sandbox `rwrb.sh` forward/forced-fail
paths with schema24 and verify a DB/config sentinel written after the switch
survives rollback. Keep explicit sandbox sockets/ports and throwaway relay key.

Remaining risks are operational: `setup` still normalizes configuration and
restarts bridges, so preserving config means no backup restore, not preserving
YAML comments byte-for-byte. Retention/startup repairs can still make their usual
writes, identically on both versions. A shell syntax check does not establish
process-stop, restart, delivery/echo, or rollback behavior; existing sandbox and
served-content checks remain required before a notice/hold and live switch.
