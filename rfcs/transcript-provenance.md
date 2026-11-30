# Transcript provenance: the daemon says who wrote each turn

Status: draft, revision 3 (#667).

History:
- **Revision 1** trusted Claude Code's inbox marker and matched records by text
  and time.
- **Revision 2** bound turns to receipts by a digest of public text, in read
  order.

A Codex design review found neither proves that the daemon delivered a given
turn. Revision 3 rests on an id no one else can produce.

## Problem

`GET /peers/{peer}/transcript` and `GET /peers/{peer}/timeline` return user turns
as raw text. When the daemon delivered a message, that text is the daemon's own
envelope (`<peer-message from=… type=… message-id=…>`, or
`@telegram → @backend: …` for the human), inside the runtime's inbox preamble.
Clients guess who wrote a turn:
- the iOS app parses the envelope (`MessageEnvelope`);
- the dashboard (`PeerView.tsx`) treats every user turn as the human's.

The daemon writes these envelopes, so it should say who wrote each turn, and
nothing a peer, the human or another session writes should be able to make a
turn look as if someone else sent it.

## Threat boundary

**Trusted:**
- the local host;
- the runtime's own append-only transcript files (Claude Code JSONL, Codex
  rollouts);
- callers of the authenticated daemon API.

**Not trusted:**
- what messages say, whether from peers, the human or pasted text;
- any other producer that can inject into a runtime's inbox. Claude Code's
  native session-to-session messages arrive with the same
  `origin.kind = "peer"` as the daemon's.

## Design

### 1. Each delivery attempt has an unguessable id, rendered in the envelope

The daemon mints a delivery id for every attempt: a first send, a retry, a
replay on reconnect, each recipient of a broadcast. It is 128 random bits, for
example `dlv-3f9c…`.

The shared renderer (`formatInboundMessage`, moved to `proto`) puts it in every
envelope, beside the message id:
- `<peer-message … message-id="msg-…" delivery="dlv-…">`;
- `@telegram → @backend [msg-… dlv-…]: ship it`.

The hooks, the codex bridge, ACP and the channel server (mirrored, with a test
pinning it) render through it.

No one can write a valid delivery id before the daemon sends it. So a turn that
carries one either is that delivery or repeats text that came from it.

### 2. A receipt needs explicit native acceptance

`message_deliveries` (schema 21) has one row per attempt:

| column | |
|---|---|
| `delivery_id` | primary key |
| `message_id` | the record delivered |
| `peer_id`, `backend`, `runtime_session_id` | the recipient, and the runtime session it was bound to at send time |
| `form` | `push` (the body) or `nudge` (the pull pointer) |
| `sent_at` | when the frame was written |
| `accepted_at` | set only on explicit acceptance |

**What counts as acceptance:**
- a WebSocket `delivery_ack` with status `accepted`, which is what the hook
  sends after the runtime's inbox takes the message;
- for the codex bridge, success of `turn/start` or `turn/steer` carrying the
  envelope;
- for ACP, an accepted prompt.

**What does not count:**
- an ack timeout (older hooks never ack) leaves the attempt unaccepted;
- a write alone, including a replay, is not acceptance.

**Changes this requires:**
- Acks are handled by delivery id for every frame type. Today only the waiting
  sender sees one. Replays and broadcasts get receipts once the hook acks them.
- The hook already acks notifies and asks. It also acks broadcasts.

**Retries.** A retried delivery is a new attempt with a new id. Two genuine
deliveries are two receipts, never "a copy".

### 3. The sender is snapshotted when the message is recorded

`peer_messages` gains `from_role` (`human`, `agent`, `orchestrator`, `service`)
and `from_surface`. The surface is the human's channel for a surface peer such
as `telegram` or `dashboard`. Both are taken from the registry when the message
is recorded, so a later rename or eviction cannot change who sent it, and no
name heuristic is involved. Rows from before schema 21 have neither, and report
role `unknown`.

### 4. Reading a turn

Provenance is recomputed whenever a response is built, from:
- the session's own transcript, which `loadHistory` already reads in full;
- the receipts.

A read writes nothing, and the result does not depend on which page or search
is read first. Each user turn goes through these steps in order.

1. **Runtime structure, from structured fields only.** Message content is never
   used.

   | runtime fields | result |
   |---|---|
   | `isCompactSummary` | `system/compaction` |
   | `origin.kind` other than `peer`: `task-notification`, auto-continuation, … | `system/<origin.kind>` |
   | `origin.kind = "peer"` | an inbox delivery, which goes on to step 2 |
   | no `origin`, `isMeta` (skill bodies, local-command caveats) | `system/meta` |
   | no `origin`, no `isMeta` | `terminal` |

   The same rules apply to Codex rollouts' item types. Where neither runtime
   gives a structured field, the result is `unknown`, never `terminal`. Stop-hook
   reminders and local command output get a row only once a structured field is
   confirmed in fixtures.
2. **Anchored envelope extraction (inbox deliveries only).**
   - The text must be the runtime's known inbox preamble, exactly one envelope,
     and optionally the daemon's recall block after it (#678). The preamble is
     versioned, so an unknown wrapper is a mismatch.
   - Anything else around the envelope makes the turn `claimed`: nothing is
     silently discarded.
3. **The receipt.**
   - Look up the envelope's delivery id. It must exist, be accepted, and name
     this transcript's runtime session.
   - The envelope must equal the shared renderer's output for that receipt, re-
     rendered from the record and the receipt's form, compared exactly with no
     whitespace normalization. History reads raw text, so this is exact.
   - If both hold, the turn is **delivered**.
   - If an earlier turn in the same transcript already carried that delivery id,
     the turn is a **copy**. The transcript's own order decides, so pages and
     reads cannot change it.
   - Otherwise the turn is **claimed**: unknown or unaccepted id, another
     session's id, an edited body, an expired receipt, or no delivery id (legacy).

Codex: a bridge-delivered item carries the same envelope and delivery id. Typed
text without one is `terminal`. Typed text with a copied one is a `copy`, or
`claimed` if its session or body does not match.

Cost: only returned items are enriched. The delivery ids on a page go to one
`WHERE delivery_id IN (…)` query, and the records to one id-keyed query.

### 5. The fields

Each user turn keeps `text`, with the recall stripped. It gains a nested
object; absent means an older daemon.

```json
"provenance": {
  "evidence": "delivered",
  "sender": {"kind": "peer", "name": "orchestrator-claude-code", "peer_id": "repow-1-1915fb4c", "role": "orchestrator"},
  "message_kind": "ask",
  "message_id": "msg-53b7d6a1",
  "correlation_id": "ask-703aac08",
  "delivered_as": "push",
  "body": "Run the gates & push",
  "attachments": [{"id": "att-1", "filename": "plan.pdf", "mime_type": "application/pdf", "size": 1234}]
}
```

**`evidence`, and what clients show for each:**

| evidence | sender | client shows |
|---|---|---|
| `delivered` | from the record's snapshot | the sender, by name |
| `copy` | from the record's snapshot | the sender, marked as a repeat; not deduped as the original |
| `claimed` | `unknown`, plus `claimed_sender` and `claim_reason` | the text as unverified, with any claimed name styled as a claim |
| `runtime` | `terminal` or `system` (with `system_kind`) | the session's own input, or a system row |
| `unknown` | `unknown` | the raw `text` |

Clients fall back to parsing text only when the whole `provenance` field is
absent (an older daemon), never for `claimed` or `unknown`. Doing so would
restore the forgery this design removes.

**Ids on a claim.** A `claimed` turn keeps the envelope's `message_id`,
`message_kind` and `correlation_id` when present. They are claims, never deduped
on.

**`claim_reason`:** `no_delivery_id` (legacy), `unknown_delivery`, `unaccepted`,
`other_session`, `body_mismatch`, `expired` or `unanchored`.

**`body`:**
- For `delivered` or `copy` pushes, it is the record's text.
- For `delivered_as: nudge`, it is the pointer line received. The full message
  is `message_id`, which the app already fetches.
- For `claimed`, it is the envelope's inner text, unescaped.
- Otherwise it is the turn's text.

**Evidence is current, not frozen.** Receipts follow the records' 180-day
retention. After that, an old delivered turn becomes `claimed` with
`claim_reason: expired`, consistently in every view, because every view
recomputes.

## Not in this design

- **Live `chat_turn` events** get no provenance yet. The dashboard's live chat
  keeps today's rendering, and a refresh reads `/transcript`. Binding a live
  post to a transcript entry and its order is a follow-up, built on this one
  function. The Stop hook must first stop collapsing whitespace in the evidence
  it posts.
- **Recall as a field.** It is stripped. A legacy turn whose only content was an
  in-body recall block is `system/recall` by the anchored parse.

## Slices

1. **Wire and records** (schema 21):
   - the shared renderer with message and delivery ids;
   - attempts and acceptance in `message_deliveries`, acks handled by delivery
     id for every frame type (replay and broadcast included);
   - the `from_role` and `from_surface` snapshot.
2. **Read:** provenance on `/transcript` and `/timeline` and its search. There
   are fixtures for every runtime-field combination seen in live transcripts:
   compaction with `turnOrigin: peer`, task notifications without `turnOrigin`,
   auto-continuation, local-command caveats, and skill bodies.
3. **Clients:**
   - the dashboard renders by `evidence`;
   - the app switches, keeping the parser only for a missing `provenance` field.

## Tests

- **Delivered:** a push delivery and a nudge delivery are each `delivered`, with
  the two bodies as specified.
- **Retries:** a retried delivery gives two `delivered` turns, with two receipts.
- **Copy:** a later turn with the same delivery id is `copy`, whichever page or
  search is read first, and in either read order.
- **Claimed**, with these reasons:
  - an edited body (`body_mismatch`), including a whitespace-only edit;
  - an envelope with no delivery id (`no_delivery_id`);
  - an invented delivery id (`unknown_delivery`);
  - an ack timeout (`unaccepted`);
  - another session's delivery id (`other_session`);
  - extra text around the envelope (`unanchored`);
  - an expired receipt (`expired`).
- **Forgery:** a native inbox message imitating the daemon is never `delivered`.
- **Terminal:** an envelope typed in the terminal is `terminal` by its runtime
  fields, whatever its content.
- **Replay and broadcast:** each gets a receipt once the hook acks it.
- **Cost:** a 500-turn page makes one receipt query and one record query.
