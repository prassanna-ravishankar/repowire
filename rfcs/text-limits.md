# Text limits: refuse long messages, keep long chat turns whole

Status: design (issue #671). No code yet.

## Problem

Nothing limits the text entering the daemon on its own routes. `/notify`,
`/ask`, `/ack`, `/answer`, `/broadcast`, `/asks/{cid}/delegate`, inbox
replies, schedules, job prompts, `/events/chat` and `/events/chat_delta`
decode a body of any size; `/mcp` takes up to 4 MiB (the SDK default). The
relay MCP surface is the only one with a limit: 1 MiB per body and 64,000
bytes per message (`relayserver/mcp.go`).

One long message causes two failures:

- **Delivery.** A frame over a receiver's WebSocket read limit closes that
  receiver's socket instead of being delivered. Until #674 that limit was
  32 KiB on every daemon client (#673).
- **Lists.** Every list that carries full text (`/asks/pending`, `/inbox`,
  `/events`, queued deliveries replayed on connect) carries the long text
  too. Over the relay, a response past the 16 MiB frame is a 502 (#661), and
  paging does not help: a page of one is still too big (`rfcs/bounded-lists.md`).

Measured on the author's daemon, 2026-11-30:

| Text | Count | Largest | Average |
|---|---|---|---|
| Peer messages | 937 | 6,092 B | 964 B |
| Inbox items | 868 | 3,943 B | 213 B |
| Chat turn events (payload) | 2,290 | 63,361 B | 2,108 B |
| Job requests | 1,625 | 2,809 B | 1,711 B |
| Schedules | 8 | 575 B | |

Six of 33,148 events are over 32 KB.

## Decision

The two kinds of text get different treatment, because their senders
react differently to a refusal.

### Messages: refused loudly over 64,000 bytes

A message is text a peer or the human sends to someone: a notify, an ask,
an ack or answer, a broadcast, a delegation note, an inbox reply, a schedule's
text, a job prompt (inline, or read from `prompt_file`), and a spawn's opening
message. Its text is limited to **64,000 bytes** of UTF-8.

- **Over the limit:** HTTP **413** with
  `{"detail": "text is N bytes; the limit is 64000. Split it, or attach the rest as a file.", "limit": 64000, "size": N}`.
  An MCP tool returns the same text as a tool error. Nothing is recorded,
  delivered or queued.
- **The body:** each of these routes reads it through `http.MaxBytesReader`
  at 1 MiB, and answers an `*http.MaxBytesError` with 413. Today any decode
  error, including an oversized body, comes back as 400.
- **One check, in one place:** `service` validates the text where a message is
  accepted (`PeerDelivery` and the inbox reply path), so HTTP, MCP, the
  bridges and cross-machine `/remote/*` inbound all hit the same rule.

**Why 64,000:**

- It is the limit the relay MCP already enforces for the phone and connected
  apps, so one number describes every path.
- It is ten times the largest message sent so far (6,092 bytes).
- A frame carrying one message stays well under the 16 MiB receiver limit
  (#674) even at JSON's worst escaping, 6 bytes per character, about 384 KB.
- A list that carries full text stays inside a relay frame at the pages the
  clients use: 100 inbox items at the limit is 6.4 MB.

**What each sender does with a 413** (audited 2026-11-30):

| Sender | Reaction |
|---|---|
| Agents through MCP (`notify_peer`, `ask`, `ack`, ...) | A tool error with the detail; the agent can split or attach |
| opencode and pi plugins | The tool throws `Daemon error 413: <detail>`; the agent sees it |
| Telegram | Cannot reach the limit: Telegram caps one message at 4,096 characters |
| Slack | About 40k characters at most, under the limit. A refusal is posted to the thread as `:x: <detail>` |
| Dashboard composer, broadcast and inbox reply | Shows the detail and keeps the draft |
| iOS app | Shows the detail and keeps the draft |
| CLI | Prints the detail and exits non-zero |
| Relay MCP | Already refuses at 64,000; unchanged |
| Cross-machine | A 4xx from the target closes the ask as `send_failed` with the detail to the caller, as today |
| Job prompts | `job_create` and scheduled job fires refuse at create time, never at dispatch |

No sender drops a refusal silently except the opencode permission relay. It
posts a short fixed notice, far under any limit.

### Chat turns: never refused, kept whole, listed short

A chat turn is a session's transcript turn that the Stop hook, the
streaming poster or the Codex bridge posts to `/events/chat` and
`/events/chat_delta`. Refusing it would be silent: `daemonPost` drops
non-2xx without a log, and the hook never blocks its agent. It would also
stall jobs, because job completion moves on these events
(`JobCompletion.OnChatTurn`). So chat turns are never refused for length.

- **Stored whole.** The event keeps its full text. The transcript file is
  the source of truth anyway.
- **Streamed whole.** `/events/stream` sends each event as its own SSE
  message, so one long turn never shares a frame with others.
- **Listed short.** `GET /events` (the dashboard's backfill and the app's
  bootstrap) returns at most 16 KiB of each chat event's text, cut on a
  UTF-8 boundary, with `text_truncated: true` and `text_bytes: N`. The 500-event
  ring is then at most about 8 MB. The dashboard shows a marked excerpt
  ("…, N bytes; full text in the transcript") that links to the peer's
  transcript view, which pages turns from the JSONL.
- **A body limit still applies:** 16 MiB through `MaxBytesReader`, to bound
  memory, not text. A turn past it is refused with 413, and that is logged by
  the hook (today `daemonPost` logs nothing; it gains one log line for any
  non-2xx).

### Not in this design

- **Attachments** already exist, capped at 10 MiB. A refused message's detail
  points at them; sending the rest as a file is up to the sender.
- **Lists that carry other long fields** (job provenance, runner records) are
  covered by `view=summary` (`rfcs/bounded-lists.md`).
- **The request direction over the relay** is #663.

## Tests

- **Store and service:** text at 64,000 bytes is accepted and at 64,001
  refused, measured in bytes (a multi-byte character at the boundary counts
  in full). Each message kind hits the one check: notify, ask, ack, answer,
  broadcast, delegate, inbox reply, schedule, job prompt and spawn message.
- **HTTP:** 413 with `limit` and `size`, and a body over 1 MiB is 413, not 400.
- **MCP:** the tool error carries the detail.
- **Cross-machine:** inbound `/remote/*` refuses with 413, and the sender closes
  the ask as `send_failed`.
- **Chat:** a 100 KB turn is stored and streamed whole. `/events` lists it at
  16 KiB with `text_truncated` and `text_bytes`, and job completion still
  sees the full final message.
- **Clients:** the dashboard keeps the draft and shows the detail on 413, and
  the chat excerpt links to the transcript.
