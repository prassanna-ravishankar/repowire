# Orchestrator recall: relevant, unrepeated, and out of the human's view

Status: accepted, implemented with this note.

## Problem

For every ask or notify to a peer with `role=orchestrator`, the daemon scans the
orchestrator workspace (`comms.md`, `projects.md`, `memory/*.md`) and puts a
`[repowire recall]` block at the head of the message text. Measured on the live
mesh (484 messages to the orchestrator, 2026-11-25 to 2026-11-30):

- Every message got a block. 484 of 484 carried 1 to 3 hits.
- 110 of them were the orchestrator's own hourly heartbeat schedule, which got the
  same 3 hits each time.
- All 166 asks from the human got 3 hits each. They are short ("Hey", "Sure",
  "Are we using the right frameworks"), and none of the hits was relevant.
- `projects.md` was a hit 346 times, and `memory/mesh-health-self-check-loop.md` 308 times.

There are three causes:

1. **The query includes the target's own name, id and circle.** These words appear
   all over the orchestrator's own notes.
2. **A file's score counts any word of three or more letters.** That includes
   "the" and "and", matched anywhere in a file body of up to 12,000 characters.
   There is no floor, so any file with any matching word is a hit.
3. **The block is part of the message text.** It is recorded in `peer_messages`.
   It is the first line of a pull nudge's preview. And it is the body of the
   envelope the transcript shows, so the human sees it in the app and the
   dashboard.

## Design

**What is searched.** The search covers each memory file's key: its filename plus
the `name` and `description` from its frontmatter. In `comms.md` and `projects.md`,
it covers the heading of each section. The body is not searched. The key is the
curated summary of what the entry is about. The snippet shown is the description,
or the heading for a section.

**The query** is the message text only. Words are split on non-alphanumerics,
including `_` and `-`, so a filename splits into its words. A word must have at
least 3 characters and must not be all digits. A short list of stopwords is dropped.

**Score.** A word is informative if it appears in at most 15% of entry bodies, so
common words ("still", "across", "time") drop out without a growing stoplist. An
entry is a hit only when all three of these hold:

- At least 2 informative words of its key match the query.
- The sum of their IDF (over keys) is at least `min_score` (default 10).
- That sum is at least 30% of the key's total IDF. This keeps a long report from
  matching by sheer volume.

Hits are ranked by score, and at most `max_hits` are shown.

| Measured on the same 484 messages | before | after |
|---|---|---|
| Asks from the human with any hit | 166 of 166 | 0 of 166 |
| Peer messages with no hit | 0% | about 90% (329 of 374) |
| Messages with 3 hits | all | 3 of 374 |

The hits that remain are on topic. For example, TestFlight reports hit
`reference_ios_testflight_signing`, Himalaya plans hit `himalaya_hermes_passwords`,
and the cache investigation hits `feedback_no_cache_busting_heavy_prod_endpoints`.

**Who gets no recall.** There is none for:

- a message the orchestrator sent itself;
- a delivery fired by a schedule (the heartbeat) or a job (`OpenScheduledAsk`);
- the daemon's job completion reports (sender `jobs`);
- the daemon's own `repowire:*` senders.

**No repeats.** The daemon keeps an in-memory list of which entries it has shown
to each target peer, with the time. An entry shown to a peer within
`repeat_window_seconds` (default 21600, 6 hours) is not shown to it again.

- A hit counts as shown only once a transport accepts the delivery: an ACP prompt
  is accepted, or a ws send succeeds without a failed or rejected receipt. A queued, deferred (busy) or failed delivery
  shows nothing, so it uses up nothing.
- Two deliveries racing to the same peer may both show an entry. Both did show it,
  so this is harmless.
- Old records are pruned when the list is next read, with no timer.
- A daemon restart forgets the list, which only means one extra repeat.

**Recall is not message text.** The block is delivery context, so it is never part
of the message:

- The message record, the inbox, `read_message` and a nudge's preview all carry
  only the sender's text.
- The frame carries the hits in a separate `recall` field. The renderers put it
  after the envelope as `<repowire-recall>…</repowire-recall>`, with its content
  escaped. They are the hooks' ws-hook, the codex bridge, the channel server, and
  an ACP prompt.
- Every human-facing view of a runtime transcript strips that block from user turns:
  - the daemon's transcript and timeline (`GET /peers/{peer}/transcript`);
  - the user chat turn that the Stop hook posts to the dashboard;
  - the handoff summary.

The strip function sits next to the renderer in `proto`, so both sides use the same tag.

No sender can forge the block to hide text from the human:

- A peer's body is HTML-escaped inside `<peer-message>`, by the hooks, the codex
  bridge and the channel.
- Text that is not otherwise escaped has its literal recall tags escaped
  (`proto.EscapeRecallTags`). That covers an ACP prompt, which has no envelope,
  and a human's message.

So a literal `<repowire-recall>` in any message arrives as `&lt;repowire-recall&gt;`
and is not stripped.

**Not covered.** A notify that was queued and replayed later, and an ask surfaced by
the Stop hook from `/asks/pending`, are delivered without recall. Recall is a hint
at delivery time, not part of the message, so losing it there is acceptable.

## Relation to #667

#667 will give each transcript turn structured provenance (`sender`, `message_kind`,
`body`). Stripping here is the minimal step that keeps recall out of the human's
view now. When #667 lands, recall can become a field on the turn rather than text
that is dropped.

## Config

`daemon.orchestrator_recall` gains two settings:

- `min_score` (default 10);
- `repeat_window_seconds` (default 21600; 0 means repeats are allowed).

The existing settings keep their meaning: `max_file_chars` bounds what is read
from each file, and `max_chars` bounds the rendered hits.
