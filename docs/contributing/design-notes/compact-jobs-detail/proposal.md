# Compact Jobs detail: keep the result ahead of record explanation

Status: **plan and static study only**. Base `a8bc47c98e7ce255cb0c2105c5585fe9a799ce08`, after the row hierarchy slice. No app, transport, fixture, workflow or theme changes in this branch. [Visual study](study.html) · [desktop preview](previews/desktop.png) · [mobile preview](previews/mobile.png).

## The decision Repowire should help with

On a recurring responsibility, the user needs to identify the job, understand its next scheduled run, and inspect what actually happened on its latest recorded run. Schedule state is not run state: an active schedule can have a failed, running, completed or absent latest run. A report is recorded evidence, not a verified quality score.

The current model is already right: primary Jobs destination, one recurring responsibility with exact recorded occurrences and attempts, latest-run result, retained history, and existing controls. Run detail already starts with its title, status and report. Cron and IDs are already in Technical details below the content. **Do not present those shipped improvements as missing or redesign the run screen.**

The remaining local friction is structural: the recurring title, schedule status and next time occupy three separately divided list rows plus a time-zone footer before the latest result. The history strip then repeats a paragraph of record-system explanation even though About run history already exists. Reduce this repeated structure, not the factual context.

## Reference behavior and transfer limits

Authenticated Mobbin inspection covered returned previews from [Asana — Changing task status](https://mobbin.com/flows/b07ff09e-de2e-4535-8b5c-bbe82dbd341c?tab=screens):

- [Initial task](https://mobbin.com/screens/9db5a65b-ee62-4f03-9299-6112c5faa82c): incomplete/unassigned, creation event and update composer.
- [Assigned To Do](https://mobbin.com/screens/b60f9fab-8f6f-44da-9059-69a741d39d6e): owner, due date and project section.
- [In Progress](https://mobbin.com/screens/42e571d1-a6f6-45b8-8cb1-dfdf43aad2d0): same detail context, changed section, creation event still present.

Observed behavior: a responsibility keeps its stable detail destination while state changes; current context and attributable history coexist. Exact intermediate taps, full activity history, recurrence, completion reports and outcome verification were not inspected.

Transferable pattern: supporting context should orient the user without becoming the main content. Repowire differs because schedule state, individual-run state, attempts and reports are separate facts. Do not copy Asana’s project-status controls, task-completion action, assignments, empty sections or metadata ordering; do not infer a progress model from its section changes. The Repowire solution comes from the user’s result-inspection decision and existing daemon-owned identity.

## Small proposed slice

1. **One compact schedule-context row in `RecurringJobDetail`.** Keep a leading vertical stack inside the existing native List section: existing title, existing textual schedule status, then the existing valid next-run date and “Your local time.” qualifier. Use current semantic type/spacing tokens. Remove separators between these facts by composing one row; do not add outer padding, a new card treatment, fixed heights, side-by-side title/status compression or a collapsed state. Title stays selectable and wraps naturally; status remains its own accessible text node using `JobStatusLine`.
2. **Keep Latest recorded run immediately next and unchanged.** Reuse `JobOutcome`, existing no-run/report/error wording and the exact `jobs.latest` link. Do not merge schedule and execution status, promote a summary into a verified result, or change loading/read-generation/cancellation logic.
3. **Short history qualifier, full explanation in the existing disclosure.** Proposed always-visible footer: “Newest first · retained runs only. Spacing does not represent time.” Move only “Each item is one run, including its attempts” into About run history, alongside the existing warning that absent/removed records do not imply missed or failed runs. Keep the history strip/vertical accessibility rows, mark state/date/basis, exact IDs, server order, opaque cursor, retry and Load older runs untouched.

Expected implementation ownership: presentation only in `ios/Repowire/Features/JobDetailView.swift` and the footer copy in `JobRunHistoryView.swift`, plus a short guide update. No shared component framework, new model, API/schema, analytics, chart, cache or control. `JobRunDetail` and `JobOutcome` remain untouched.

## State boundaries

| Existing state | Proposed presentation | Preserve |
| --- | --- | --- |
| Active schedule + valid next time | Title, Schedule active and local next run in one native row | Existing device-local formatter and active/valid-date condition |
| Paused/cancelled/unknown schedule | Existing precise state text; next time remains omitted by existing condition | No invented next date, new controls or inference from old timestamps |
| Latest run has a report | Same existing report/status/link, reached with less preceding structure | Report provenance and existing state/error precedence |
| Running / report not ready | Existing “No final report yet.” | No progress percentage or inferred success |
| Report unavailable / read failure | Existing unavailable/error/retry states | Do not replace with an empty or successful result |
| No latest occurrence | Existing “No run recorded yet.”, separately from “No retained runs recorded.” | No inferred missed run or schedule failure |
| History unavailable / older daemon | Existing error/retry; latest detail remains usable | No hiding latest result, invented records or silent fallback list |
| Created/unknown history time | Existing basis or “Time unknown” text | No guessed scheduled time or elapsed-distance chart |

Section order stays schedule context → latest recorded run → recorded runs → active occurrences → existing errors/loading/instructions/disclosures. Run ordering and record identity do not change. Concurrent loaded active occurrences remain reachable.

## Evidence and proportional validation after alignment

Before references are actual fixture captures from native run `47346111897`, source `94537623`; the Jobs presentation files are unchanged in this plan’s base. They are source-equivalent view references, not an exact current-device or build-29 app-wide tour. After panels are static layout studies using the same recorded fixture facts. Completion-report reference is explicitly unchanged.

After alignment, compile the app/UI targets and run changed Swift style/design checks. Review one bounded affected native capture gate in normal light, dark and AX-largest: active schedule/latest result, first-run empty state and unchanged access to exact run detail. Use existing fixtures and controls; verify no missing status text, new truncation, hidden history limits, lost links or excessive spacing. Reuse existing history identity/paging/state tests without a broad rerun solely for layout. No new unfiltered audit pass, VoiceOver, full-scroll reading or TestFlight claim from static art or compilation. No runtime dispatch is part of this plan.

Acceptance: less divided schedule context before the latest result; no loss of state or local-time truth; a short visible retained/ordinal-history qualifier plus full details on disclosure; native accessibility scaling and existing tap targets preserved. If the title/metadata stack grows at AX sizes, let it grow naturally rather than compressing type.
