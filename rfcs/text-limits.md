# Text limits: refuse long messages, bound what chat posts carry

Status: design (issue #671), revision 3. No code yet.

Revisions 1 and 2 tried to bound everything at once: messages, chat turns,
every list, and rows already stored. Each review found that the parts
depended on each other in ways the text did not cover. Revision 3 bounds
what can enter, so the size of every frame built from it is bounded too. Lists
get their own design (#676), with the failures that remain until then named
below.

## Problem

Nothing limits the text entering the daemon on its own routes. They decode a
body of any size, `/mcp` up to its SDK default of 4 MiB. Only relay MCP caps
it: 1 MiB per body and 64,000 bytes per message (`relayserver/mcp.go`).

A long text then fails in two places:

- **Delivery.** Since #674, daemon clients read frames up to 16 MiB.
  A larger frame closes the receiver's socket. A queued delivery is kept
  after a failed write and replayed on every reconnect, so one such row
  breaks every reconnect.
- **Lists.** Over the relay, a list response past about 12 MiB becomes a
  502 (#661).

Measured on the author's daemon, 2026-11-30:

| Text | Count | Largest | Average |
|---|---|---|---|
| Peer messages | 937 | 6,092 B | 964 B |
| Inbox items | 868 | 3,943 B | 213 B |
| Chat turn events | 2,290 | 63,361 B | 2,108 B |
| Job requests | 1,625 | 2,809 B | 1,711 B |
| Schedules | 8 | 575 B | |
| Queued deliveries | | 1,766 B | |

## Decision

### 1. A message is at most 64,000 bytes of text, all its fields together

A message is what a peer or the human sends to someone. The limit counts
every text field the sender wrote, together, in UTF-8 bytes:

- a notify, an ask or a broadcast, including an ask's structured question
  (prompt, option titles, default answer)
- an ack, or an answer's `text` and `message`
- a decline's or cancel's reason
- a delegation's note
- each child of `ask_many`
- an inbox reply
- a schedule's text
- a job's resolved prompt (inline, from `prompt_file`, or its title) and its
  title
- a spawn's opening message

A message over the limit is refused with HTTP **413**:
`{"detail": "message text is N bytes; the limit is 64000. Split it, or attach the rest as a file.", "limit": 64000, "size": N}`.
MCP tools return the same detail as a tool error.

**What the frames can then be.** A frame the daemon builds carries at most
two messages' text: a delegation carries the ask and its note, and every
other frame carries one. Two messages are at most 128,000 bytes of text.
JSON encoding can turn each byte into 6 (`<` becomes the six characters
`\u003c`), so the text in a frame is at most 768,000 bytes. With its envelope,
the frame stays far under the 16 MiB receivers read. Nothing is refused at
dispatch.

**Where it is checked.** One function, `service.CheckMessage(fields...)`, is
called before anything is recorded, claimed or sent:

- `answerDirect`, before `AnswerClaimed`
- a pull ack, before it resolves
- `ask_many`, for every child before the parent exists
- schedule create and update, before the row is written
- job create and update, after `prompt_file` is read and before an executor
  is acquired
- `remoteCreate`, before the inbound row is persisted. The sending daemon
  turns the 413 into `send_failed`, with the detail, for its caller.
- the notify, ask, broadcast, delegate and inbox reply paths

HTTP and MCP call the same helpers.

**The body:** the message routes read their body through
`http.MaxBytesReader` at 1 MiB, and `/mcp` sets `MaxRequestBodyBytes` to
1 MiB. An oversized body is a 413, never the 400 a decode error gives today.

**Why 64,000:** it is the limit relay MCP already enforces for the phone and
connected apps, so every path shares one number. It is also ten times the
largest message sent so far.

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

### 2. A chat post is at most 1 MiB, bounded by its sender

The Stop hook, the streaming poster and the Codex bridge post transcript
turns to `/events/chat` and `/events/chat_delta`. The daemon cannot refuse
these well. `daemonPost` drops a non-2xx without a log. Job completion also
advances on them (`JobCompletion.OnChatTurn`, which reads the posted text for
the job's markers).

- **The sender bounds the whole serialized post to 1 MiB.** Tool calls are
  already short: each one's input is cut to 80 bytes in the hooks and 120 in
  the Codex bridge. The sender keeps the head of the text and as many tool
  calls as fit, and marks what it cut: `text_truncated`, `text_bytes`, and
  `tool_calls_omitted`. The transcript file keeps the full turn.
- **Job markers survive the cut.** A job's turn is its prompt (at most 64,000
  bytes by rule 1) plus the job contract, far under 1 MiB, so it is never
  cut. Job completion therefore always sees its markers.
- **The daemon** reads chat bodies up to 16 MiB, which bounds memory, and never
  refuses a turn for text length.
- **`daemonPost`** logs every non-2xx.

### 3. A queued delivery too big to deliver is parked, not replayed forever

Rows stored before rule 1 keep working. Nothing old is clipped or deleted,
and rule 1 applies only where text is accepted. One guard covers the rows
that cannot be delivered. Before writing a queued delivery on connect, and
before firing a schedule or dispatching a job, the daemon encodes the frame.
A frame over `proto.FrameReadLimit`:

- is not sent;
- is kept, marked `parked`;
- is logged and journaled once (`delivery_parked`, with its id and size);
- does not stop later deliveries, which proceed.

A parked job or schedule fails visibly with the same reason. No such row
exists on the author's daemon: the largest queued delivery is 1,766 bytes.

**Where the guard sits** (implemented in revision 3's rule 3 PR):

- **Live sends.** `Notify` and `DeliverAsk` check the frame's size before
  recording, queueing for an offline peer, or deferring for a busy one. The
  daemon's WebSocket transport also encodes every frame once
  (`proto.EncodeFrame`) before it reaches a socket. Together they cover every
  live notify and ask, a schedule's fire and a job's dispatch, whatever the
  recipient's state. An oversized frame is a `*proto.FrameTooLargeError`, not a
  transport failure. The peer is not marked offline, and a notify is not
  queued for a retry that cannot succeed:
  - a schedule's fire is logged and reported to its sender, as any failed send;
  - a job's attempt fails with reason `frame_too_large`.
- **Replay on connect.** The replay encodes each row the same way and parks
  one it cannot send. `metadata.parked` is set by a conditional update, so
  the `delivery_parked` event is journaled once even across restarts. The
  rows after it are still delivered.
- **The Stop hook's drain.** `/deliveries/pending` checks each row it would
  hand out, and parks any too large for the hook to read. Otherwise one such
  row would make the whole response unreadable, and lose every row drained
  with it. The check, the park and the delete are one transaction
  (`DrainReadable`) over every eligible row, so no row leaves unchecked, and
  a failed park drains nothing.
- **Legacy metadata.** A row with empty or malformed `metadata_json` reads as
  `{}`, so one bad row never fails a peer's queue.
- **Parked rows** are left out of listing and draining, and leave the queue
  at their TTL.

## Lists: deferred to #676, with the failures that remain

Rule 1 makes each message small, but a list can still carry many of them.
JSON escaping of up to six times, item kinds mixed in one response, and
rows from before the limit can each push one response past what the relay
carries. A per-response byte budget is its own design (#676). It has to
respect these consumers:

- `/asks/pending` feeds the Stop hook's reminder, the only path that brings
  back an unacked ask. It needs every pending ask: compact entries, not
  omissions.
- `/events` is a bare JSON array, read by the dashboard's bootstrap, its gap
  recovery and the iOS app. Adding metadata needs a wire change in all three.
- A stub for an oversized item must keep that consumer's schema: an ask's
  `correlation_id` and peers, or an event's type, peer, session and turn.
- The lists in scope also include `/schedules`, `/asks/history` and
  `/deliveries/pending`.

**What can still fail until #676:** a list response over the relay becomes a
502 when it carries roughly a hundred maximal messages of worst-case text.
That is a list of many 64,000-byte messages full of `<`, or a mix with
older, larger rows. Locally, over HTTP without the relay, nothing fails. On
today's data (largest item 6,092 bytes) no list comes near.

## Tests

- **Rule 1:** a message whose fields sum to 64,000 bytes is accepted, and one
  at 64,001 (including a multi-byte character at the boundary) is refused.
  - Each acceptance site refuses before any record, claim or send: no
    `AnswerClaimed`, no `ask_many` parent, no schedule or job row, nothing
    persisted on `/remote/*`.
  - Many individually small question options that together exceed the
    limit are refused over HTTP and over MCP.
  - A 1 MiB-plus body gives 413 on HTTP and on `/mcp`.
  - A delegation of a full-length ask with a full-length note delivers.
- **Rule 2:** posts with a 2 MiB assistant turn, a 2 MiB user turn, and
  20,000 tool calls are each cut to 1 MiB with the marks. A job prompt turn is
  never cut, and job completion arms and completes. `daemonPost` logs a
  non-2xx.
- **Rule 3:** a queued delivery whose encoded frame exceeds 16 MiB (a 3 MiB text
  of `<`) is parked and journaled once. The rows queued after it are
  delivered on the same reconnect, and the next reconnect does not try it
  again. An old schedule and job in the same state fail visibly.
