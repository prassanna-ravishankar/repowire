# Bounded lists: opt-in pages for list views

Status: slices 1 and 2 implemented (#668, #669); slices 3 and 4 measured and deferred (revision 4, 2026-11-30). Revision 2 set one
convention for every list route. Its review found that a universal fallback
and bounded defaults would break old clients and the hooks, so revision 3
makes paging opt-in, specifies only the first two slices, and leaves the
other routes to their own designs.

## Problem

`GET /jobs` returned 24 MB on the author's daemon (2026-11-30, 1,625 items).
That exceeded the relay's 16 MiB frame limit and dropped the tunnel, which
took the phone app's replies with it. #661 now fails such a response alone
with 502, and the app asks for `view=summary` (1.95 MB) instead. The summary
still grows with every job until retention removes rows (180 days).

Measured on the live daemon, 2026-11-30:

| Route | Bytes | Bound today |
|---|---|---|
| `/jobs` (full) | 24,360,215 | none |
| `/jobs?view=summary` | 1,953,521 | none |
| `/events` | 353,831 | 500-event ring, full chat text per event |
| `/peers/{n}/timeline` | 184,781 | tail 100 (max 500), no cursor |
| `/peers/{n}/transcript` | 94,685 | 50 (max 500), `before` / `next_before` |
| `/inbox` | 43,742 | default 50, no max, no cursor |
| `/wire/threads` | 39,284 | 50 (max 100), `cursor` |
| `/peers` | 17,994 | none (the live registry) |
| `/schedules` | 4,831 | none |

## Convention (for the routes that adopt it)

1. **Opt-in.** A request with neither `limit` nor `cursor` gets exactly
   today's response. Old apps, the hooks, scripts and the CLI keep working
   with complete lists. Only a client that asks for a page gets one.
2. **`limit`**: clamped to `[1, 500]`. A non-numeric value falls back to the
   route's page default, as `queryInt` does today. Page defaults: 100 for
   `/jobs`, 50 for `/inbox` and `/messages`. A request with `cursor` and no
   `limit` gets the default page.
3. **`cursor`**: opaque base64url of the route's sort key plus a unique id
   that breaks ties. That id is in both the `ORDER BY` and the `WHERE`. A
   malformed cursor is a 400.
4. **Newest first.** The next page holds rows strictly older than the cursor.
   The store reads `limit+1` rows with SQL `LIMIT`.
5. **`next_cursor`** is in every paged response, `null` on the last page.
6. **A page is a live traversal, not a snapshot.** A row updated while a
   client pages moves to the top, so the client sees it on its next
   refresh. Clients merge by id, and reset the cursor when the filter
   changes or on refresh.
7. **Row count is not a byte bound.** One huge record can still exceed a
   relay frame; #661 answers that request 502 and the tunnel stays up. List
   views use `view=summary` where it exists.

**Capability check.** A paging client's first request is the route's plain
paged list, with `limit` and no new filters (for jobs:
`?view=summary&limit=100`). An old daemon ignores `limit` and returns
today's response, which has no `next_cursor` key. The client then stays in
legacy mode for that daemon, and only for that route: it uses the response
as today and filters locally. It sends the new filters only after it has
seen `next_cursor`. What legacy mode means depends on the route: for
`/jobs`, the old response is complete; for `/inbox`, it is capped with no
way to continue, so the client shows "older items unavailable on this
daemon". Swift and TypeScript clients must tell a missing key from a `null`
(`container.contains` in Swift, `"next_cursor" in data` in TypeScript).

## Slice 1: `/jobs` and `/work`

**Paged request**: `limit`, `cursor`, `view` (unchanged), the existing
filters, and a new `group`. `group` and `state` are exclusive (both is a 400).
`state` on a paged request means what it means today: the same validation,
including the 400 for an unknown or calendar-only state, and the same rule
for which calendar entries it selects (`routes_work.go`'s calendar branch).

**Sort key**: `(updated_at, work_id)`, both NOT NULL. The stored strings are
compared as stored: every writer uses `nowISO`, which is fixed-microsecond
UTC (`state/store.go`).

**`group`**: the dashboard's tabs, defined once in the daemon so that the
dashboard and the app agree. `group` applies only to paged requests.

| `group` | Work states | Recurring (calendar) states |
|---|---|---|
| `all` (default) | all | all |
| `attention` | `failed`, `unavailable` | none |
| `active` | not terminal | not `cancelled` |
| `recurring` | none | all |
| `closed` | `completed`, `cancelled`, `expired` | `cancelled` |

These are exactly today's `JobsView.tsx` predicates (`isAttentionItem`,
`isActiveItem`, `matchesFilter`). A test checks that every group matches
its predicate.

**Recurring entries** are not paged (they are few). A paged response carries
them only when there is no `cursor`. The client replaces them on refresh and
keeps them on Load older.

**Response**: `{"work": [...], "recurring": [...], "next_cursor": ...}`.
Tab counts are counts of loaded rows, shown with a `+` while `next_cursor`
is not `null`.

**Store**: a new `state.ListWorkPage` shares `ListWork`'s filter clauses and
adds the keyset and `LIMIT`. Internal callers (job runner, completion,
swarm restore, delegate lookup) keep `ListWork`, unpaged. No schema change.

**Clients**:

- **Dashboard** (`JobsView`): the capability check, then one paged request
  per tab with Load older. Legacy mode is today's code path, unchanged.
- **iOS app** (#607, the iOS peer): today `RelayAPI.jobs()` keeps only `work`
  and filters active jobs locally. Because paging is opt-in, the current
  app keeps getting complete lists from a new daemon. The app adopts paging
  in #607 with the same capability check. `JobsPage` gains an optional
  `next_cursor` that tells missing from `null`.
- **MCP** `job_list`: gains `limit`, `cursor`, `group`, `view`. With `limit` or
  `cursor` set, it pages; with neither, the response is unchanged.
- **CLI** `repowire jobs list`: gains `--limit`, `--cursor`, `--group`,
  `--view`. Its JSON output is unchanged without them.

**Default**: unbounded requests stay unbounded in this slice. Once the
dashboard, the app and MCP page, a later change can bound the default after
the supported clients have shipped. That is a separate decision with its
own review.

## Slice 2: `/inbox` and `/messages`, the UI list only

Both are already newest first with SQL `LIMIT`. A paged request (rule 1)
gets the clamp, a `cursor` over `(created_at, id)`, and `next_cursor`.
Requests with `surface` or `through_ref` stay on today's path even with
`limit`: they order by the numeric `surface_ref` for reply selection, which a
`(created_at, id)` keyset cannot follow. They get no `next_cursor`, and a
`cursor` there is a 400. `MissedBy` keeps its rowid order.
Clients: dashboard `useInbox` and `PeerMessages`, iOS `RelayAPI.inbox`,
CLI `--cursor`, MCP `list_messages`. On a legacy daemon, "older items
unavailable on this daemon".

## Slices 3 and 4: measured, deferred

Both slices shipped (#668 jobs, #669 inbox and messages). The remaining list
routes were measured on the author's daemon on 2026-11-30:

| Route | Largest response | What limits it today | How it can still grow |
|---|---|---|---|
| `/asks/pending` (busiest peer, both directions) | 2.9 KB | Asks expire from the in-memory tracker by their original `created_at` (TTL), delegated ones included | The count is uncapped (`PendingForPeer(..., -1, ...)`): many small asks inside one TTL window. Stashed replies are reaped by the registry's lazy repair, not the TTL sweep, and a failed remote-settlement write can delay eviction. Reachable from the phone through relay MCP `list_requests` |
| `/asks/history` (busiest peer) | 6 KB, 375 ids | Correlation ids only (about 16 bytes each), and `records_days` retention, 180 by default | `records_days: 0` keeps records forever, and the query has no `LIMIT`, so a long-lived busy peer grows without end |
| `/wire/threads/{id}` (largest thread) | 5 KB, 17 stages | A few stages per hop | One stage per permitted nudge (rate-limited to one per 10 minutes) for as long as the ask lives. The `h-` alias also scans every retained thread before the lookup, a cost the response size does not show |
| `/peers/{n}/timeline`, `/transcript` | 185 KB, 95 KB | Capped per request (500 at most); the transcript already pages with `before` (the iOS app asks for 50) | Not by count. The re-parse cost is #666 |

None of these is near the relay's frame limit on today's workload. History,
for one, would need about 500,000 ids for a single peer at the default
retention. So slices 3 and 4 are deferred, not built. This is a judgment about
today's workload, not a structural bound. Paging asks would also have to keep
the hook paths complete by construction (the Stop reminder and
`git_trailers`), which costs effort for no measured need.

**What reopens them:** a measurement showing one of these lists growing (a
peer with hundreds of open asks, history past a few thousand ids, a thread
with many nudge stages), retention set to keep records forever on a busy
daemon, or the `h-` alias scan showing in a profile. Each then joins the
convention by the rules of slices 1 and 2.

**One item can be too big on its own.** On the daemon's own routes (`/notify`,
`/ask`, `/broadcast`, chat events and hook posts), nothing caps the text of a
message, an ask, an inbox item or a chat event: there is no length check and
no `MaxBytesReader`. The relay MCP surface does cap what it forwards: 1 MiB per
request body and 64,000 bytes per message (`relayserver/mcp.go`). Text sent to
the daemon directly is unbounded. One pasted multi-megabyte log
then makes any list that carries full text (pending asks, inbox, events)
fail for that request (a 502 over the relay since #661), and paging cannot
help, because a page of one is still too big. That is a separate design: a
size limit where text enters the daemon, with attachments for anything larger
(#671).

## Not in this design

Each needs its own specification. These routes are not structurally
bounded; they are deferred.

- **Asks** (`/asks/pending`, `/asks/history`): the hooks need complete
  results. `git_trailers` filters by time, and the Stop reminder filters
  handled asks after fetching. History is grouped by `trace_id` and ordered
  by `MIN(ts)` ascending. Paging here needs a hook path that is complete
  by construction.
- **Wire thread detail**: stages run oldest to newest with an integer
  after-seq (`wire_show`, with a byte budget). That is a deliberate
  exception to newest-first. HTTP paging has to keep the full thread
  envelope.
- **Timeline and search**: search's per-result `cursor` is a navigation
  locator, not a next-page token, so the two need distinct field names.
- **`/deliveries/pending`**: a drain queue that keeps `max_results`
  (default 50).
- **`/events`**: 500 events, but each one carries full chat text, and the
  iOS app fetches `/events` at startup. A single huge chat event can fail
  the phone's bootstrap (a 502 since #661). It is reachable from the phone,
  and so recorded here.
- **`/peers`, `/panes/orphans`, relay `/api/v1/daemons`**: live state.
- **`/schedules`, `/reviews`, `/shares`, `/ask-many/{id}`**: growth paths
  are in #666. `/reviews` also enriches every row through `gh`.
- **Request-direction frames**: #663.

## Tests

- **Store:** pages cover every row exactly once with ties on `updated_at`; `limit+1` decides `next_cursor`; filters compose with the cursor; each `group` matches its predicate. Old failed rows behind 100 newer completed rows appear under `attention`. A paused calendar entry appears under `active`, and recurring entries come only on the first page.
- **HTTP:** a request without `limit` or `cursor` gets the same response as today (golden test, with frozen timestamps and ids, asserting no tie order that `ORDER BY updated_at` never guaranteed). It covers: no state, `state=cancelled` (both kinds), an unknown state and `state=active` (the same 400 as today), summary and full, and the owner, circle and session filters. A paged `group` plus `state` gives 400. Also: clamped and non-numeric `limit`, a malformed cursor gives 400, `next_cursor` is present (`null` at the end), `/work` works as an alias, and on `/inbox`, `surface` with `limit` returns no `next_cursor` while `surface` with `cursor` gives 400.
- **Clients:** against a fake legacy response with no `next_cursor`, going straight to the Active and Attention tabs works. Load older appends and merges by id, and the cursor resets on a filter change. The CLI and MCP pass the parameters through.
