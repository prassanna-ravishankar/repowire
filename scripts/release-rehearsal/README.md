# Release rehearsal proposals

The Python framework below is a preserved, unused prototype. Do not merge or
install it. The smaller current proposal is in [minimal/](minimal/README.md).

These are owned, review-only replacements for the operator's rollout helpers.
Do not install them over shared scripts or use them for a live switch. No live
service, credentials, configuration, tag or human-facing send is part of this work.

## Safe merge proposal

`safe-merge.sh PR EXPECTED_FULL_SHA [--relay-ok]` checks the expected reviewed head,
its check rollup, relay paths, and the head again before merging with
`--match-head-commit`. Failures propagate. It requires MERGED and agreement between
GraphQL and REST on the reviewed head and actual squash commit. It also checks
that the squash tree equals the reviewed head merged onto its actual parent. This proposal is
separate from the rehearsal controller; adoption needs independent review.

## Sandbox commands, after load clearance

Set `REHEARSAL_WORKTREE` to the explicitly owned clean source checkout when
the assembled main candidate differs from the scripts branch. Scripts remain
in their owned checkout; they never fetch, checkout or reset a different tree. The
bundle is local to that checkout; nothing installs a binary into the launcher.

```bash
N="$PWD/scripts/release-rehearsal"
SHA=$(git rev-parse HEAD)
bash "$N/build-bundle.sh" "$SHA"
BUNDLE="$PWD/.rehearsal/bundle-$SHA"
bash "$N/prepare-smoke.sh" "$SHA" "$BUNDLE" /tmp/rwsmoke-0223
H=/tmp/rwsmoke-0223 bash "$N/smoke.sh"
bash "$N/teardown.sh" /tmp/rwsmoke-0223
BUNDLE="$BUNDLE" REHEARSAL_DIR="$PWD/.rehearsal/rwm-$SHA" bash "$N/two-machine-up.sh" "$SHA"
# Exercise delivery, echo, jobs and rendering only through this local relay.
bash "$N/two-machine-down.sh" "$SHA"
```

Smoke is pinned to schema 24 and port 8378. It refuses a changed generated config,
occupied port, missing owned-HOME marker, missing explicit socket or a tmux server
PID matching the live server. All tmux mutation names the sandbox socket. Teardown
requires the saved server PID, only signals the proved daemon PID, and retains
artifacts. Inspect remaining sandbox processes and repeat read-only live health
checks after cleanup. A missing or mismatched proof means stop and investigate.
Two-machine rehearsal refuses occupied loopback ports 18700–18702, existing rwm
containers/network and reused artifact directories. It generates a throwaway key;
containers reach only the local relay configuration. Cleanup checks exact run
labels before removing named resources. No live configuration or database is copied.

## Binary-only rollback proposal

`watchdog.py` is deliberately sandbox-only and has no launchd, setup, notifications
or restore path. It runs only on 8383 (or test port 18383), with an owned HOME marker,
fresh state and explicit binaries/manifests. The serving child PID must match the
listener. Child exit and vacant port are required before every launcher change.

Build manifests bind binary hashes, source revision, schema and a conservative
fingerprint of **all production state code**. Generate each manifest in the clean
source checkout that actually built its binary, using `manifest.py ROOT BINARY`.
Do not infer an old binary's provenance from today's checkout. Missing provenance,
unequal schemas, changed state code or mismatched binary hashes refuse the switch
before starting a process. This intentionally rejects some same-schema releases
whose state code changed; narrowing the fingerprint requires explicit review of
the migration/startup surface. Schema equality alone does not prove compatibility.

```bash
python3 "$N/watchdog.py" /tmp/rwrb-0223 "$OLD_BINARY" "$NEW_BINARY" "$OLD_MANIFEST" "$NEW_MANIFEST" --force-fail
```

The HOME must have `.release-rehearsal` and no existing daemon config or state.
The controller creates a sandbox-only config on its dedicated port with relay,
Telegram and Slack disabled; it never accepts a copied live config. Stop and inspect on any failed proof.
No snapshot is restored: DB, WAL and config changes made after the candidate
starts remain through rollback. There is no migration restore policy here.
Existing shared launchd watchdog behavior has not been changed or approved.

## Focused validation

```bash
python3 -m unittest discover -s scripts/release-rehearsal -p 'test_*.py' -v
bash -n scripts/release-rehearsal/*.sh
```

Nine focused tests exercise changed heads/checks, merge failures and result
mismatches; real child-process forced rollback with SQLite and config sentinels
written after candidate readiness; occupied ports; schema/state/binary mismatch;
and unowned HOME refusal. The process fixture is a tiny local HTTP/SQLite server,
not a model or full daemon. These tests do not establish full delivery/UI behavior,
launchd correctness or production readiness. Heavy rehearsals remain a later gate.
