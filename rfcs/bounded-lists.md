# Bounded lists: one paging convention for every list route

Status: design (issue #662). No code yet. Replaces the jobs-only draft, and
answers its review (four findings, folded in below).

## Problem

`GET /jobs` returned 24 MB on the author's daemon (2026-11-30, 1,625 items).
That exceeded the relay's 16 MiB frame limit and dropped the tunnel, which
took the phone app's replies with it. #661 now fails such a response alone
with 502, but the route is still unusable over the relay. An audit of every
list and history route (below) found one paged route (`/wire/threads`), one
with a `before` cursor (`/peers/{n}/transcript`), and the rest with either no
limit or a limit and no cursor. The routes use three cursor spellings.

Measured on the live daemon, 2026-11-30:

| Route | Bytes | Bound today |
|---|---|---|
| `/jobs` (full) | 24,360,215 | none |
| `/jobs?view=summary` | 1,953,521 | none |
| `/events` | 353,831 | 500-event ring, full chat text per event |
| `/peers/{n}/timeline` | 184,781 | tail 100 (max 500), no cursor |
| `/peers/{n}/transcript` | 94,685 | 50 (max 500), `before` cursor |
| `/inbox` | 43,742 | default 50, no max, no cursor |
| `/wire/threads` | 39,284 | 50 (max 100), `cursor` |
| `/peers` | 17,994 | none (the live registry) |
| `/schedules` | 4,831 | none |

## Convention

Every list route that can grow with history follows the same rules:

1. **`limit`**: a per-route default, clamped to `[1, 500]`. The clamp is
   silent, as `queryInt` already does for the history routes.
2. **`cursor`**: opaque base64url of the route's sort key plus a unique id as
   tie-break, for example `(updated_at, work_id)`. A malformed cursor is a
   400. Clients never parse it.
3. **Newest first.** The next page holds rows strictly older than the cursor.
4. **`next_cursor`**: in the response, `null` on the last page. The store
   reads `limit+1` rows with SQL `LIMIT`, so no count query and no
   load-everything-then-slice for a new page.
5. **The `next_cursor` key is the capability marker.** A client that gets a
   response without it is talking to an older daemon. It then treats the
   list as complete and filters locally, as it does today. This matters
   because the hosted dashboard, the iOS app and the local daemon ship
   separately (review finding 3).
6. **`view=summary`** where items are heavy, with the full item at the
   route's `/{id}`. Today that is `/jobs`.
7. **A page is not complete.** A row updated while a client pages moves to
   the top, and the client sees it on its next refresh. Tabs that filter
   (Active, Attention) ask the server for that filter and page it, rather
   than filtering one page locally (review findings 1 and 2).
8. **Row count is not a byte bound.** One record with a huge field can still
   exceed a relay frame; #661 answers that request 502 and the tunnel
   stays up. List views use `view=summary` where it exists (review finding 4).

Existing spellings stay and gain the common one: `/peers/{n}/transcript`
also accepts `cursor` and also returns `next_cursor` (next to `before` and
`next_before`), and `/wire/threads` also returns `next_cursor` (next to
`cursor`). Nothing is renamed.

A shared helper in `hub` parses `limit` and `cursor`, and encodes
`next_cursor`. The store gets page queries next to the unpaged ones.
Internal callers (job runner, completion, swarm restore, delegate lookup)
keep the unpaged calls, so paging stays a list-view concern.

## Slices

Each slice changes the daemon route, MCP tool, CLI, dashboard, iOS app and
docs together, gets its own Codex review, and merges on green.

### 1. `/jobs` and `/work` (the incident)

- `limit` default 100. `cursor` over `(updated_at, work_id)`. The stored
  strings are compared as stored: every writer uses the same fixed
  microsecond UTC format (`nowISO`), and `updated_at` is NOT NULL.
- `state` accepts a comma list and two groups: `open` (not terminal) and
  `attention` (`failed`, `unavailable`, which are terminal: the dashboard's
  Attention tab). The dashboard tabs map to server filters: All (no state),
  Active (`open`), Attention (`attention`), Closed (terminal). Each tab pages
  with Load older.
- `recurring` (calendar entries, few) is returned only on a page without a
  `cursor`, and only for a `state` that applies to calendar entries, as
  today. A client replaces it on refresh and keeps it on Load older.
- MCP `job_list`: gains `limit`, `cursor`, `view`, and its default view
  becomes `summary`, which keeps an agent's context small. `job_status` has
  the full item.
- CLI `repowire jobs list`: gains `--limit`, `--cursor` and `--view`. `--all`
  follows `next_cursor` and prints one merged JSON object, so the output
  stays machine-readable (it is JSON today).
- iOS: the Jobs tab uses the same calls. That code is in #607 (owned by the
  iOS peer), so the slice lands the daemon and dashboard first, and the
  app follows in #607 with the fallback in rule 5.
- No schema change. An index on `(updated_at, work_id)` waits for the next
  schema bump and a profile that needs it.

### 2. `/inbox` and `/messages` (the phone's other lists)

Both already have SQL `LIMIT` and are newest first. They gain the clamp
(max 500), `cursor` over `(created_at, id)` and `next_cursor`. The app and
dashboard keep their `limit=100` and `limit=50` and add Load older.
`/deliveries/pending` gets the clamp only: it is a drain queue, and its
callers (the hooks) take the head.

### 3. Asks

`/asks/pending` returns every open ask with full text, and
`/asks/history` everything since `since` (default: everything). Both gain
`limit` (default 100) and `cursor`. The hook callers keep working: the Stop
reminder needs the open asks for its own pane, which stay well under 100,
and `git_trailers` passes `since`. The relay MCP `list_requests` pages.

### 4. Detail and history views

- `/wire/threads/{id}` over HTTP gains a stage `limit` and a `cursor` by
  stage seq, as MCP `wire_show` already has.
- `/peers/{n}/timeline` gains `cursor` (it has none), and search accepts
  the `cursor` it already returns.

### Not paged, with the reason

- `/peers`, `/panes/orphans`, relay `/api/v1/daemons`: bounded by live
  state (registered peers, panes, connected daemons).
- `/schedules`, `/reviews`, `/shares`, `/ask-many/{id}`: bounded by what
  people and agents create; they are small (`/schedules` is 4.8 KB). They get
  the clamp only if one grows. Tracked in a follow-up issue with the
  growth paths the audit found: shares without a TTL never expire, and
  ask-many parents have no eviction.
- `/events`: a 500-event ring, so bounded by count; the per-event text is
  the content the dashboard renders.

### Out of scope

- **Request-direction frames** (relay to daemon, cross-machine): #663.
- **History parse cost**: timeline, search and transcript re-parse every
  transcript file in the project dir on each request. The response is
  capped, but the CPU cost grows with history. A separate issue, since
  paging the response does not fix it.

## Tests (per slice)

- Store: pages cover every row once with ties on the sort key; `limit+1`
  decides `next_cursor`; filters compose with the cursor; the state groups
  match their definitions; old failed rows behind 100 newer completed rows
  appear under `attention`.
- HTTP: default and clamped limit, malformed cursor 400, `next_cursor`
  present (`null` at the end), `recurring` only without a cursor, aliases.
- Clients: Load older appends; a response without `next_cursor` falls back
  to the legacy full list (test the new dashboard against the current
  daemon's response shape); CLI `--all` walks to the end; MCP passes the
  parameters through.
