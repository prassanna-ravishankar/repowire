# Jobs pagination: a bounded list with a cursor

Status: design (issue #662). No code yet.

## Problem

`GET /jobs` (and its alias `/work`) returns every tracked work item in one
response. On the author's daemon (2026-11-30) that is 1,625 items: 24 MB in
the full view, mostly provenance and runner records, and 1.95 MB in
`view=summary`. The full view exceeded the relay's 16 MiB frame limit and
dropped the tunnel (#661 now fails such a response alone with 502). The iOS
app switched to `view=summary` (#607), but the summary still grows with every
job until retention (`records_days`, 180 by default) removes rows. The MCP
`job_list` tool has the same unbounded answer, which costs an agent context.

## Decision

One page, newest first, with an opaque cursor. Same parameters on every
surface.

| Parameter | Meaning |
|---|---|
| `limit` | Items per page, 1 to 500. Default **100**. |
| `cursor` | The `next_cursor` from the previous page. |
| `state` | Existing filter, plus a new value `open` for every non-terminal state. |

The order is `updated_at DESC, work_id DESC`, so ties are stable. The cursor
encodes the last item's `(updated_at, work_id)`, and the next page is the
rows strictly after it in that order:

```sql
WHERE (updated_at, work_id) < (?, ?) ORDER BY updated_at DESC, work_id DESC LIMIT ?+1
```

The response gains one field and keeps its shape:

```json
{"work": [...], "recurring": [...], "next_cursor": "..." }
```

- `next_cursor` is `null` on the last page. Reading `limit+1` rows tells
  whether there is a next page without a count query.
- `recurring` (calendar entries) is not paged. There are few, and they are
  returned only on the first page (no `cursor`), so a client that pages does
  not get duplicates.
- The cursor is base64url of `updated_at|work_id`. It is opaque to clients.
  A malformed cursor is a 400.
- A job updated while a client pages moves to the top. The client may miss
  it on later pages and sees it again on its next refresh. That is the usual
  keyset trade-off, and it is fine for a list view. A client that must not
  miss an open job asks for `state=open`.

### `state=open`

The dashboard's Attention and Active tabs, and the app's equivalent, show
jobs that are not finished. Those must stay complete however old the job's
last update is, so they ask the server for `state=open` (state not in
`state.IsTerminalState`) instead of filtering one page on the client. Open
jobs are few: anything active is bounded by the runner, and overdue open jobs
expire on start (#563).

### Surfaces

- **HTTP** `GET /jobs|/work`: the parameters above. `view` is unchanged.
- **MCP** `job_list`: gains `limit`, `cursor` and `state=open` and returns the
  same object. Its default becomes 100, like HTTP.
- **CLI** `repowire jobs list`: gains `--limit` and `--cursor`, and `--all`,
  which follows `next_cursor` to the end (today's behaviour). The table output
  says "more: --cursor X" when there is a next page.
- **Dashboard** `JobsView`: the first page plus a `state=open` request, merged
  by `work_id`. "Load older" fetches the next page.
- **iOS app**: the same two requests. Owned by the iOS peer (#607).

### What it does not change

- Internal callers of `state.ListWork` (job runner, completion, swarm
  restore, delegate lookup) keep the unpaged store call. Paging is a list-view
  concern, so it lives in a new `state.ListWorkPage`, which shares
  `ListWork`'s filter clauses. It is not an option on `ListWork`.
- No schema change. The page query sorts at most the matching rows, which
  retention bounds (1.6k rows sort in well under a millisecond). An index on
  `(updated_at, work_id)` can come with the next schema bump if a profile
  shows a need.

## Compatibility

The default page of 100 is a behaviour change for a client that expects
everything: the CLI (which pages through with `--all`), the dashboard and the
app (both updated here), and MCP callers, who see `next_cursor` and can ask
for more. A full-view page of 100 is about 1.5 MB on the author's daemon, well
inside a relay frame.

The daemon and its clients ship separately: an old dashboard on a new
daemon would show only the newest 100 jobs. The dashboard is embedded in the
daemon binary, so the two always match locally. The hosted web dashboard
(relay) is deployed from the same main, and an older app build sees only the
newest 100, which is the intended bound.

## Tests

- Store: pages cover every row exactly once with ties on `updated_at`, `limit+1`
  decides `next_cursor`, filters compose with the cursor, `open` excludes every
  terminal state.
- HTTP: default limit, `limit` bounds (0 and 501 are 400), malformed cursor
  400, `recurring` only on the first page, `/work` alias.
- MCP and CLI: the parameters pass through, and `--all` walks to the end.
- Web: Load older appends, the Open tabs come from `state=open`.
