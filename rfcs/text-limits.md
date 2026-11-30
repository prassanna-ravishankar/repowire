# Text limits: refuse long messages, keep long chat turns whole

Status: design (issue #671), revision 2. No code yet. Revision 1's review
found that a single check in delivery runs too late (after a record or a
claim, or never), that a cap on rendered envelopes rejects valid input, that
its list arithmetic was wrong, and that it had no policy for rows stored
before the limit. Revision 2 answers each of those.

## Problem

Nothing limits the text entering the daemon on its own routes. `/notify`,
`/ask`, `/ack`, `/answer`, `/broadcast`, `/asks/{cid}/delegate`, `ask_many`,
inbox replies, schedules, jobs, spawns, `/remote/*` and the chat event routes
decode a body of any size. `/mcp` takes up to 4 MiB, the SDK default. Only the
relay MCP surface has a limit: 1 MiB per body and 64,000 bytes per message
(`relayserver/mcp.go`).

One long text causes two failures:

- **Delivery.** A frame over a receiver's read limit used to close that
  receiver's socket (#673). Since #674 every daemon client reads frames up to
  16 MiB.
- **Lists.** A list that carries full text carries the long text too: pending
  asks, the inbox, events. Over the relay, a response body past about 12 MiB
  (16 MiB frames, base64) becomes a 502 (#661). Paging alone does not prevent
  this.

Measured on the author's daemon, 2026-11-30:

| Text | Count | Largest | Average |
|---|---|---|---|
| Peer messages | 937 | 6,092 B | 964 B |
| Inbox items | 868 | 3,943 B | 213 B |
| Chat turn events (payload) | 2,290 | 63,361 B | 2,108 B |
| Job requests | 1,625 | 2,809 B | 1,711 B |
| Schedules | 8 | 575 B | |
| Queued deliveries | | 1,766 B | |

## Decision

Three rules, one per concern.

### 1. Messages: each field someone writes is at most 64,000 bytes

**What the limit applies to.** The limit applies to the text a peer or the
human writes, field by field. It does not apply to the envelope the daemon
renders around that text.

- An ack is the ack text, not its reply frame.
- A delegation is its note, not the forwarded ask plus note plus header.
- A job is its prompt (inline, or `prompt_file` after it is read, or the title
  when there is no body), not the job contract built around it.

Rendered envelopes grow by a bounded amount, at most a few fields plus fixed
headers: a delegation is under 200 KB, and every envelope is far under the
16 MiB receivers read (#674). So nothing is refused at dispatch for its
envelope.

**The fields:**

- the text of a notify, an ask and a broadcast
- an ask's structured question: its prompt, option titles and default answer
- an ack's text and an answer's `text` and `message`
- a decline's or cancel's reason, which becomes a reply
- a delegation's note
- each of `ask_many`'s texts
- an inbox reply
- a schedule's text
- a job's resolved prompt and its title
- a spawn's opening message

Each is limited to **64,000 bytes** of UTF-8, counted in bytes, so a
multi-byte character at the boundary counts in full.

**Where it is checked.** One validator, `service.CheckText(field, text)`, is
called at each place a message is accepted, before anything is recorded,
claimed or sent:

- `answerDirect`, before `AnswerClaimed`
- pull acks, before they resolve
- `ask_many`, for every child before the parent is created
- schedule create and update, before the row is written
- job create and update, after `prompt_file` is resolved and before an
  executor is acquired
- `remoteCreate`, before the inbound row is persisted. It answers 413, which
  the sending daemon turns into a `send_failed` for its caller.

HTTP and MCP share these helpers. There are several call sites and one rule.

**The refusal:** HTTP **413** with
`{"detail": "<field> is N bytes; the limit is 64000. Split it, or attach the rest as a file.", "field": "...", "limit": 64000, "size": N}`.
MCP tools return the same detail as a tool error.

**The body:** these routes read their body through `http.MaxBytesReader` at
1 MiB and answer an `*http.MaxBytesError` with 413. Today any decode error,
including an oversized body, is a 400.

**Why 64,000:** it is the limit relay MCP already enforces for the phone and
connected apps, so every path shares one number. It is also ten times the
largest message sent so far. It is a product limit on messages; it does not
make lists safe by itself (rule 3 does).

**What each sender does with a 413** (audited 2026-11-30):

| Sender | Reaction |
|---|---|
| Agents through MCP | A tool error with the detail; the agent can split or attach |
| opencode and pi plugins | The tool throws `Daemon error 413: <detail>`; the agent sees it |
| Telegram | 4,096 characters per message, at most 16,384 bytes: always under |
| Slack | Up to about 40k characters, which can exceed 64,000 bytes in multi-byte scripts (30k CJK characters are 90k bytes). The refusal is posted as `:x: <detail>` |
| Dashboard and iOS app | Show the detail and keep the draft |
| CLI | Prints the detail and exits non-zero |
| Relay MCP | Already refuses at 64,000; unchanged |
| Cross-machine | The target's 413 closes the ask as `send_failed`, and the caller gets the detail |

**Rows stored before the limit.** These keep working; the limit applies only
where text is accepted. A queued delivery replays as stored (receivers read
16 MiB). A schedule fires, and an existing job dispatches, without a re-check.
Nothing old is clipped or deleted. At startup the daemon logs one line per
stored row over the limit: queued deliveries, schedules, open jobs and
pending pull replies. None exists on the author's daemon (largest: 1,766,
575 and 2,809 bytes). A row larger than 16 MiB cannot be delivered and stays
queued. The startup line names it, so an operator can remove it.

### 2. Chat turns: never refused, sent within 1 MiB

A chat turn is a session's transcript turn. The Stop hook, the streaming
poster and the Codex bridge post it to `/events/chat` and `/events/chat_delta`.
A refusal there is silent, because `daemonPost` drops non-2xx without a log.
It would also stall jobs, because job completion advances on these events
(`JobCompletion.OnChatTurn`, which reads the posted text directly).

- **The sender bounds what it posts.** The hook and the Codex bridge send at
  most 1 MiB of turn text, cut on a UTF-8 boundary, with `text_truncated: true`
  and `text_bytes: N` when they cut. Job completion therefore always
  advances. Its `final_message` already keeps 65,536 bytes. The transcript
  file keeps the full turn.
- **The daemon** reads these bodies up to 16 MiB, which bounds memory, and
  never refuses a turn for text length.
- **`daemonPost`** gains one log line for any non-2xx, so a failure is visible.

### 3. Lists: a byte budget per response

A per-field limit bounds one item, not a list. JSON escaping alone can
multiply text by six (`<` becomes `<`), and a list mixes item kinds. So
every list route that carries text stops adding items at **8 MiB of encoded
JSON**, which stays under the relay's roughly 12 MiB response body after
base64. The routes are `/events`, `/inbox`, `/messages`, `/asks/pending` and
`/jobs`.

- **A paged route** (`/jobs`, `/inbox`, `/messages`; `rfcs/bounded-lists.md`)
  ends the page at the last item that fits and sets `next_cursor` from it. A
  client pages on as usual.
- **An unpaged route** (`/events`, `/asks/pending`) returns the newest items
  that fit and adds `"omitted": N`. Clients show that some items were left out.
- **One item over the budget** alone is replaced by a stub (id, kind,
  `text_bytes`, `omitted_text: true`) so that the list still moves on. That
  item is read by id: `/inbox/{id}`, `/messages/{id}`, `/jobs/{id}/status`, or
  the transcript for a chat turn.

The budget is measured on the encoded response as it is built, item by item.
It is not estimated from text lengths.

**Chat excerpts in the dashboard.** `GET /events` serves chat text as
stored, up to the budget. Any excerpt made from a turn is a copy in the
response only; the stored event and the SSE stream are unchanged. The
dashboard's timeline merge prefers full transcript history over an event
with the same `session_id` and `turn_id` whenever the event is marked
`text_truncated` (`PeerView.tsx`, `replacedHistoryKeys`). The iOS app's
`MeshEvent` gains the optional `text_truncated` and `text_bytes`.

## Not in this design

- **Attachments** already exist, capped at 10 MiB. A refused message's detail
  points at them.
- **The request direction over the relay** is #663.

## Tests

- **Validator:** 64,000 bytes is accepted and 64,001 refused, with a
  multi-byte character at the boundary. Every listed field is checked at its
  acceptance site before any record, claim or send. Tests cover an answer
  that is refused leaving no `AnswerClaimed`, `ask_many` creating no parent,
  and `/remote/*` returning 413 with nothing persisted and the sender closing
  `send_failed`.
- **Envelopes:** an ack at the limit and a delegation of a full-length ask
  plus a full-length note both deliver. A job whose prompt is at the limit
  dispatches.
- **Old rows:** a queued delivery, schedule and job stored over the limit
  still replay, fire and dispatch, and the startup log names them.
- **Chat:** a 2 MiB turn is posted cut to 1 MiB with the marks, and job
  completion still runs. A non-2xx is logged by `daemonPost`.
- **Lists:**
  - The budget holds with worst-case escaping (64,000 `<` per item) and with
    mixed event kinds.
  - A paged route's `next_cursor` continues after the last item that fit.
  - `/events` reports `omitted`, and a single oversized item becomes a stub.
- **Dashboard:** with history loaded, after a reconnect backfill, and with
  deltas and the final turn, the full transcript wins over a truncated event.
