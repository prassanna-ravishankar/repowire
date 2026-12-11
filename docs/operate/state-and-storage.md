# State and Storage

## What is stored

Repowire stores local config, daemon state, event history, attachments, schedules, jobs, and relay keys under the user's Repowire data paths.

## Config

`~/.repowire/config.yaml` contains daemon host/port/auth, spawn commands and profiles, delivery queue settings, relay config, and optional update checks.

## SQLite state

The daemon persists operational state in SQLite. It uses lazy repair and debounced writes where practical so normal mesh operations do not become eager polling or disk-churn loops.

Schema version 16 adds the [human inbox](../concepts/human-inbox.md): `inbox_items` (one row per item, with read and replied state) and `inbox_pushes` (one outcome per item and surface), and `inbox_refs` (every surface message an item was rendered as, so a reply to any of them finds it). The inbox stages it writes to `delivery_traces` carry ids and error classes, never message text. A daemon refuses to open a database stamped with a newer schema, so once v16 has run, rolling back needs a v16-aware binary.

Schema version 17 adds [cross-machine circles](../concepts/peers-and-circles.md#circles-across-machines): `daemon_meta` (the database's `store_epoch`, so another machine can tell a replaced database from one that lost nothing), `remote_inbound` and `remote_fences` (requests other machines sent here, and ids read before they arrived), and `remote_outbound` (requests sent from here, with their immutable text and sender). Rows are deleted 7 days after creation: they are protocol state, so this window is fixed.

Schema version 19 adds `peer_wire_visibility`: each peer's chosen [wire visibility](../reference/cli.md#advanced-wire), kept like its message delivery mode: exempt from retention, and deleted with the delivery mode when the peer's id is closed for good (a hard retirement). From this version the stages that name a thread's parties (an ask's `created`, `delegated` and `reassigned`, a notify's `resolved_peer`) carry a `provenance` detail: each party's circle, role and visibility at that moment. Retention strips message text from trace details, never provenance.

Schema version 23 adds `peer_messages.surface` (where the human sent a message from; see [reply links](../reference/http-api.md)), `inbox_items.resolved_at`, `resolution`, `resolved_by` and `resolution_reason` (an item closed by its sender rather than by the human, #732), and `asks`: one row per open ask, holding the ask tracker's record of it (parties, text, question, hand-offs, generation, pending reply). The tracker writes each change through, deletes the row when the ask closes, and replaces the whole table with the open asks at graceful shutdown. On start the daemon puts every row back before it serves, so open asks survive a restart or a rollout switch. Each one gets a `restored` stage in its trace, and the human's open asks can be answered again. A row that cannot be read back is dropped, with a `restore_failed` stage. What does not survive: a blocked `wait_on_ack` (its reply is delivered as for a wait that timed out); blocking questions such as tool permissions and `/query` (their waiter or default answer settles them within a minute, so they are not kept); a reply stashed for an asker on a question that was already answered and closed; and the link from `ask_many` children to their batch, so `ask_many_result` for a batch from before the restart is not found while each child stays open on its own. Restored asks keep their creation time, so the ask lifetime (`daemon.prune_max_age_hours`) still ends them.

Schema version 24 adds `push_devices`: the APNs device tokens of [iOS app](../use/features/ios-app.md) installs, which render the human inbox as notifications. A token leaves the table when the app unregisters it or APNs reports it dead, so the table is exempt from retention.

Schema version 25 adds an internal `tracked_work.history_at` key and an index on source identity, that key and work ID for [recurring run history](../reference/http-api.md#recurring-job-run-history). The transactional migration derives calendar-run keys from their scheduled due time, or creation time when no usable due time exists, using the same UTC parser as new inserts. It does not change work IDs, states, attempts, requests or retention. Invalid timestamps remain unknown. Templates are retained configuration, including cancelled templates; terminal run records still expire under the existing records policy.

This is a rollout boundary even though the data addition is compatible: a schema-24 binary refuses a database stamped 25. The earlier same-schema binary-only rollback procedure does not apply. Before deploying a schema-25 candidate, approve a separate migration and rollback plan that accounts for intervening writes. No automatic downgrade or snapshot restoration is supplied by the history endpoint. Migration tests use disposable databases and verify the existing pre-migration copy and restart behavior; they do not authorize a live migration.

Schema version 26 adds `reply_attachments` to `remote_inbound` and `remote_outbound`: the attachment ids of a cross-machine ask's reply, in the asker machine's store ([a reply's attachments](../use/features/attachments.md#across-machines)). Existing rows keep `NULL`. A schema-25 binary refuses a database stamped 26, so rolling back restores the pre-migration copy.

## Attachments

Uploaded files are stored locally and expire with other content (below). Dashboard uploads can be tunneled through relay, but the final readable path is local to the daemon machine.

## Retention

One policy, `retention` in [configuration](../reference/configuration.md#retention), covers every store. It has two classes:

| Class | Default | What | At expiry |
| --- | --- | --- | --- |
| content | 7 days | text a peer or the human wrote: `peer_messages` bodies, ask text and replies in `delivery_traces`, message text in `events` (`notification`, `broadcast`, `ask`, `query`, `response`, `ask_delegated`), `chat_turn` transcripts, agy session transcripts, inbox item text, attachment files | removed in place (JSON gains `"content_expired": true`); rows and files that are only content are deleted |
| records | 180 days | `delivery_traces` and `events` rows, inbox items with their pushes and refs, terminal jobs, completed operations, expired runtime certificates (each peer keeps its newest) | deleted |

Not covered, because they bound live state rather than history: open jobs, schedules and calendar entries, peer mappings, session bindings, retirement records (72 hours), queued deliveries (`daemon.delivery_queue_ttl_seconds`), open asks (the `asks` table: a row goes when its ask closes, and `daemon.prune_max_age_hours` closes every ask), the 500-event dashboard window, and cross-machine records (7 days, above). Log files are written by the service manager and rotate separately.

Each table declares its retention, or why it is exempt, next to its own queries in `daemon-go/state`; a test fails for a table with no declaration. The state store runs the sweep when the daemon starts and then at most once an hour, after a journal write finds one due. Attachment files plug into the same sweep: a file is kept while a stored message still names it, and is removed once nothing names it and it is older than the content cutoff. agy session transcripts (`acp/`) do the same: a transcript is kept while its session can still be taken back (an active session binding names it), and goes once its last write is older than the content cutoff, whether the peer was killed or its session was lost. It writes in batches of 500 rows, records a `retention_swept` event with per-rule counts (shown in the conversation projection at `zoom=all`), and stops a sweep in flight when the daemon shuts down. Nothing younger than the ask lifetime (`daemon.prune_max_age_hours`) expires, whatever the policy. Ask history (routing's per-peer ask counts) reads peer ids, not text, so stripping leaves it intact; deleting records makes it cover the last `records_days`. SQLite reuses the freed pages but does not shrink the file; to shrink it, stop the daemon and run `sqlite3 ~/.repowire/state.db VACUUM`.

**Upgrading to a release with retention.** The first daemon start on it sweeps at once: message text older than 7 days and records older than 180 days are removed from `state.db`, including the oldest asks behind routing's per-peer ask counts.

Before that first sweep the daemon copies the whole database once, next to it, as `state.db.pre-retention-<UTC timestamp>`, and records the path in a `retention_backup` journal event. If the copy fails, nothing is swept (a `retention_backup_failed` event says why) and the daemon tries again at the next sweep. A copy taken before a schema migration (below) counts as this backup when no sweep has run yet, so an upgrade that both migrates and turns retention on makes one copy, not two.

**Copies before a schema migration.** When a new release opens a database at an older schema, it first copies the database as it was, next to it, as `state.db.pre-migration-v<from>-to-v<to>-<UTC timestamp>`, and journals a `state_snapshot` event. The copy keeps the old schema, so the previous release can be restored from it. If the copy cannot be taken, the daemon refuses to migrate and says why; set `REPOWIRE_SKIP_MIGRATION_COPY=1` to migrate without one. Copies are private (0600). The daemon records each copy it takes by its exact path, keeps the newest `retention.copies` of those (3 by default, `0` keeps all), and removes older ones when it takes a new one. It never removes the pre-retention backup (the only copy of history the first sweep removed), and never a file it did not create, whatever its name. To keep everything instead, set `retention.content_days: 0` and `retention.records_days: 0` in `config.yaml` before upgrading, and confirm with `repowire status --check`.

After the first sweep, the `retention_swept` event in the journal records what it removed.

## Related

- [Configuration](../reference/configuration.md)
- [Attachments](../use/features/attachments.md)
- [Lazy repair](../concepts/lazy-repair.md)
