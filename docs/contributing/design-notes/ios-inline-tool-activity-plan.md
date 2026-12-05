# Inline command activity: native first slice

Plan only, 2026-12-05. Native baseline `072b24fbd752f00d7a7f6aa8e7779e31a252646e`; future assembly must preserve reviewed recall `8654d318` and recovery `f7c013ee` (610 owns combined integration). Daemon wire source is exactly `14651c8eb8f916a4c5941e9e41fb0bc0fc4fb930`, not an installed-runtime certification. No code, native dispatch, provider execution or release change is authorized by this document.

## Small useful native behavior

Within the existing pushed peer conversation, render retained **Observed commands** rows even when no assistant prose has arrived. A collapsed row shows a bounded command preview plus independently named lifecycle/outcome, e.g. “Last observed running · outcome unknown”, “Ended · succeeded”, “Ended · failed”, “Ended · declined”, or “Ended · outcome unknown”. It is not a work/job status, approval or proof the requested task succeeded.

Expand the same stable row to read the complete **provided preview**: command, optional output, optional numeric exit, command/output truncation flags, source profile/authority and last server observation date. Plain selectable text, normal wrapping/current theme; no HTML, automatic links/path fetching, shell actions or copy-on-arrival. “Complete preview” does not mean untruncated original command/output. A nil output is “Output not provided”; nil exit is “Exit not provided”, never empty success. Empty-string output stays distinct from absent output.

Show a quiet “Retained observations · partial coverage” label. No elapsed duration, percentage, spinner claiming ongoing execution, fabricated start time, refresh timer or live-connected badge implying freshness. Running is explicitly last observed. Timestamps are recorded observations, not provider start/end times. Conflict marks outcome unknown, keeps known ended lifecycle, and exposes the conflict reason without inventing missing command text.

No new tab, destination or composer control. Native child relationships, mesh delegation, approval and artifacts remain separate families/owners; do not render them as commands or infer them from command text. Recall and recovery remain their reviewed slices. Files/results may later consume structured references, never arbitrary output paths.

## Exact wire / capability boundary

Source anchors at daemon14651:

- `proto/activity.go`: `runtime_activity`, version 1 envelope family `tool`, kind `command`; only profile `codex-command-0.172.0-v1`; canonical `MergeCommandState`.
- `hub/activity.go`: immutable start/completion observations, server-owned durable-session admission, references-only conflict marker (no observation), partial/last_observed metadata.
- `peer/events.go:97`: journal payload is flattened into root `{id,type,timestamp,peer_id,session_id,...payload}`.
- Existing authenticated `GET /events` and `/events/stream`; retained window is at most 500 events, with content-retention filtering. Missing cursor returns a window without a gap bit. No new timeline or transcript field or activity endpoint exists.
- `docs/reference/websocket-events.md:28` and `/tmp/repowire-activity-source/client-handoff-14651.md`: exact fixture/provenance and exclusions.

There is **no capability bit**. No typed events means unknown/legacy-only, not “no commands” or universally unsupported. Old/unknown provider versions retain legacy summaries. Keep existing transcript `toolCalls`/FlowTools as a separate legacy summary; never suppress or deduplicate them by text, time or tool name. Typed capture is partial, so even one exact typed turn does not prove complete legacy coverage.

Only version 1/tool/command/profile 0.172 observations get the command renderer. Unknown version/family/kind/profile must safely skip typed rendering without breaking unrelated events, granting actions or inventing equivalent states. The broad envelope keeps family/kind/version and opaque references extensible; it does not flatten future child/delegation families into one command enum.

Command <=4 KiB UTF-8, output <=16 KiB, whole source frame <=24 KiB, with exact truncation flags. Bounds are not redaction. Never persist another client history/index, log bodies, send analytics previews, auto-copy, export, share or forward these events. Existing authenticated controller reads alone supply them; anonymous shares and push exclude this type. No hidden reasoning, environment, cwd or arbitrary raw provider object is added.

## Identity and reducer

Read scope is **authenticated connection generation + explicit owning machine + canonical peer ID**. Root `machine` is only an observed label, never routing authority. Home is an explicit selection, not missing-remote fallback. Use existing canonical peer/remote resolution, not alias splitting or names. A replacement connection invalidates activity feed and expanded/selected references even with identical IDs; preserve recall's connection generation fence.

Inside that scope, retain opaque `subject_id`, root event.id, durable/runtime session IDs, native turn/item IDs and source profile. Root event IDs deduplicate observations; subject IDs update one command row. Neither is a recall item ID or global navigation capability. Same subject/event strings on another account/machine/peer must not merge. Validate envelope/session consistency and supported string/bounds shapes before reduction. A malformed typed event cannot discard surrounding legacy events.

The pure reducer follows `proto.MergeCommandState`, not UI guesses: terminal followed by late start never reopens; completed without exit remains ended/unknown; nonzero exit is failed even if provider status says completed; declined stays declined; conflict remains sticky across replay and later updates and preserves ended when known. A conflict marker must decode without observation. Keep first admitted preview/reference facts; marker-only retained data cannot reconstruct expired text. Any inconsistent repeated event ID is treated conservatively, never overwrites content silently.

Replay yields one row per scoped subject. Ordering uses first retained observation order with stable ID tie-breaks; last-observed date can update without replacing row identity or resetting expansion. Missing prefix does not synthesize a start. Reducer state is a bounded read projection of the current retained window, not an unbounded durable cache. Completion evicted from a later window cannot be claimed known forever; partial coverage remains visible.

## Thread seam and exact-turn attachment

Native currently decodes generic MeshEvent and uses transcript tool chips. `AppModel.follow` on a remote machine only bumps transcript reload activity; it does not retain typed observations. `merge` also bumps each peer for generic events. Do not attach typed observations to that reload/mark-read path: 16 command observations/s must not mean 16 transcript/inbox reads.

Propose a narrow **scoped activity window** (bounded to the existing 500-event budget across stored activity observations), fed from already existing home GET/SSE and remote `follow` reads. Capture connection/machine scope at read/stream start; reject publication after generation replacement. No new polling or second stream per peer. Typed updates publish the read projection in memory; other existing event behavior remains unchanged. Root `runtime_activity` does not trigger transcript reload, inbox reload, mark-read, send reconciliation or notifications.

Refresh/reconnect feeds need the same authenticated outer scope. Do not interpret a home-relayed `remote:` identifier or payload machine label as proof of owning-machine activity. If a source cannot be associated with its authenticated read scope, retain no typed row for it rather than guess. Check all home refresh/run and remote follow callsites; adding a decoder alone is insufficient.

For the first slice, use distinct inline retained-activity rows within the thread's existing chronological presentation, keyed by scoped subject. Do **not** attach to an assistant transcript bubble unless runtime session + durable session + native turn identity are all proved equal. Current native TranscriptPage drops some top-level metadata and rollout turn IDs may differ. Thus independent retained tool-only rows are the deliberate minimum; they do not claim native turn equivalence. Never fabricate an assistant transcript turn or assistant body to force grouping. A later exact join may be enabled separately once actual metadata supports it.

The narrow thread edit is a typed entry/row case and view dispatch; all live following, jump-to-latest, keyboard/inset, question IDs, draft/recipient and reply behavior stay with existing owners. Tool rows reuse existing scroll layout naturally. No offset repair, timer landing, new state machine or giant replacement thread renderer. Distinguish retained-command ordering from provider execution chronology.

## Files and coordinated ownership

- New Kit `RuntimeActivity.swift`: envelope/command value types, scoped keys, bounded pure reducer. Family/kind/version safe discrimination; no universal task/session model.
- `Models.swift` MeshEvent seam: narrow optional flat activity fields or a dedicated root-decoding hook, selected during source review. Prefer no parallel duplicate legacy event schema. Existing lossy array/SSE behavior must preserve good legacy events around unknown/malformed activity. New focused decoder tests establish this before AppModel integration.
- New native `ToolActivityView.swift`: collapsed/expanded row, plain preview text/status/coverage/date/truncation; no navigation or controls.
- `AppModel.swift`: scoped, bounded read feed + generation validation at actual home/remote ingestion; exclude only typed events from transcript activity bumps. No generic event transport redesign.
- `ConversationView.swift`: one typed row/entry rendering seam only, preserving AgentInfo recall and failed-send Review changes. No Composer, MessageField, MainView/Peers/Jobs edits.
- `FixtureMesh.swift`: additive default-off command activity cases, never actual command execution. Preserve all existing fixture options. Dedicated tests/docs.

610 confirmed frozen combined recall/recovery owns AppModel attach/signOut generation and its existing sections, AgentInfo About and EntryView failed Review. Coordinate exact base/whole diff before code. No activity gets folded into a still-failing recall/recovery gate. Daemon18 owns wire/source adapters and native-child relation work; web renders the same source contract independently. Build31/status delivery does not wait on this future renderer.

## Offline proof and proposed bounded native evidence

Pure decode/reducer tests use source-derived synthetic frames, explicitly not recorded provider traffic: start/end, completion-only, nil exit/output, nonzero exit, declined, late start, duplicate/reversed replay, references-only conflict before/after results, sticky unknown, same IDs in different machine/account scopes, reconnect/window eviction and unsupported version/family/profile. Verify byte bounds/truncation/malformed-event isolation and no state fabricated from SSE-connected/assistant-completed facts. Reuse exact wire fixtures and canonical semantics rather than inventing a second lifecycle contract.

Transport/ingestion tests must verify exact source scope, account generation rejection with a held completion, bounded eviction, and that tool updates do not cause transcript/mark-read/inbox calls. A generic token test alone is not source-to-native integration proof.

After exact source+package/style/design+generic app/UI compile and independent review, return a small serial fixture gate (not yet authorized): one tool-only thread before final prose, with start/end represented by actual synthetic event updates; expand command/output/exit/truncation and preserve expanded identity through an update; separate declined/unknown/conflict rows; named dark Accessibility-size long output; same IDs on remote machine remain scoped; legacy/no-typed-event fixture remains unchanged. Dynamic transition order can be tested with deterministic event-sequence control, not sleeps/timers/providers or simulated text parsing. Static fixtures alone cannot claim intermediate update pixels.

Keep counts and strict physical readable control/text checks proportionate: long output is user-scrollable, not required to fit a viewport. Capture raw synthetic event references/reducer facts and screenshots before failure; do not log real command strings. Actual native UI remains unproven until this gate. No workflow dispatch, broad suite, live human/provider sends, merge or upload before a frozen reviewed plan.

## Critique questions before implementation

1. Is a scoped projection from existing home/remote reads sufficient without duplicating stream ownership or weakening generation fences?
2. Which smallest MeshEvent root decode seam preserves legacy compatibility and unknown families without a parallel generic event schema?
3. Are independent retained tool rows the honest first slice while exact native-turn metadata is incomplete?
4. Are bounded memory/replay/conflict semantics and UI labels faithful to daemon14651, including marker-only data and partial coverage?
5. Does the proposed native proof exercise actual update identity without adding production hooks, timers or provider execution?
