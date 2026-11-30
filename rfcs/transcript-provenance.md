# Transcript provenance: the daemon says who wrote each turn

Status: accepted, revision 5, the minimal version (#667).

Revision 4 is kept below as a future option. The orchestrator chose the minimal
version for simplicity: the user problem is small, the views are the owner's
own, and revision 4's extra guarantees only change what a deliberate local
forger would see.

## Problem

In the app and the dashboard, show who sent each turn of an agent's
conversation: Prass, another agent, the agent's own terminal, or the runtime.
Hide what is not conversation, and never show Prass's text as missing.

Today `GET /peers/{peer}/transcript` and `GET /peers/{peer}/timeline` return user
turns as raw text. A delivered message is the daemon's own envelope inside the
runtime's inbox preamble:

```
Another Claude session sent a message:
<peer-message from="@orchestrator-claude-code" to="@backend" type="ask" correlation-id="ask-1" message-id="msg-1">
Run the gates &amp; push
</peer-message>
```

A message from the human uses another form: `@telegram → @backend: ship it`.

Clients guess:
- the app parses the envelope (`MessageEnvelope`);
- the dashboard treats every user turn as the human's.

The daemon wrote these envelopes, so it should read them back.

## Design

One function in `hub` computes a `provenance` for each user item that
`/transcript`, `/timeline` and timeline search return. Nothing is stored and
there is no schema change.

### 1. Classify from the runtime's structured fields

Message content is never used to classify a turn.

**Claude Code** (each JSONL user entry):

| fields | result |
|---|---|
| `isCompactSummary` | `system`, `system_kind: compaction` |
| `origin.kind = "task-notification"` | `system`, `system_kind: task_notification` |
| `origin.kind = "peer"` | an inbox delivery, which goes on to step 2 |
| `origin.kind = "human"`, or no `origin` and no `isMeta` | `terminal` |
| no `origin`, `isMeta` (skill bodies, local-command caveats) | `system`, `system_kind: meta` |
| any other origin kind | `unknown`, until fixtures confirm a mapping |

A terminal entry is never parsed, so an envelope typed or pasted into the
terminal stays `terminal`.

**Codex** (rollout user messages): there is no origin field, and the bridge
wraps every delivery in an envelope. So a user item with an envelope goes on to
step 2, and one without is `terminal`.

### 2. Read the envelope and look up its record

- Strip the runtime's preamble and parse the daemon's own envelope:
  - the peer form, whose body is HTML-escaped;
  - the human form, `@x → @y [msg-…]: …`.
- Take its `message-id` and look up that row in `peer_messages`. A page makes
  one `WHERE id IN (…)` query.
- **The one wire change:** the human form gains the message id, as
  `@telegram → @backend [msg-…]: ship it`. The renderer moves to `proto`, so the
  hooks, the codex bridge and ACP use one copy, and the channel server mirrors
  it, with a test pinning the two together.

### 3. Verified when the record matches

A delivery is **verified** when its record exists and the envelope's body is
exactly what the daemon composes for that record. The shared wire-body function
is the same one the router and hooks use, not a loose suffix strip:
- **push:** the record's text, then the router's full hint (all the ack or
  decline alternatives, or the answer alternatives for a structured question),
  then the attachment lines the hooks append (`FormatAttachments`);
- **pull:** the two-line `Nudge(msg)`, the preview line and the `read_message`
  line, then the hint, with no attachment lines (pull clears them).

Each form uses its own escaping: HTML escaping inside `<peer-message>`, and only
`EscapeRecallTags` in the human form. The parser undoes exactly that.
Round-trip fixtures pin each composition:
- push ask with attachments;
- a structured-question answer hint;
- notify with attachments;
- pull ask;
- human text containing a literal `&amp;` and recall tags.

When verified:
- **Sender** comes from the record's `from_peer_id`, resolved in the registry:
  - Prass is the human peer's id;
  - a human surface peer, such as `telegram` or `dashboard`, is
    `kind: human`, with that `surface` (`proto.IsInboxSurface`);
  - anyone else is `kind: peer`.
  - `surface` is optional. The registry maps a surface sender to the canonical
    human before the message is recorded, so a human message usually records
    the human peer and its surface cannot be recovered. It is then omitted.
  - A sender no longer in the registry keeps the record's `from_name`, with
    `kind: peer`.
- **Message fields:** `message_kind`, `correlation_id` and `attachments` come
  from the record.
- **Body:** for a push, the record's text. For a nudge, the nudge line, with
  `delivered_as: nudge`. The app fetches the full message by `message_id`.

**An inbox entry with no Repowire envelope**, such as Claude Code's own
session-to-session messages, gets:
- `sender.kind: unknown`;
- `verified: false`;
- the whole original text as `body`.

It is never dropped and never given an empty parsed body.

Anything else, meaning no message id (older history), no record (retention
passed), or a body that does not match, is **unverified**:
- the sender is the envelope's own claim;
- the body is the envelope's inner text, unescaped. For a peer-form ask, a
  last line that is exactly the router's hint for that envelope's correlation
  id is removed. Nothing else is: the same syntax in a notify is text, and the
  human form carries no type or correlation id to prove an ask;
- `verified: false`.

Clients style an unverified sender as a claim.

### 4. Recall

The daemon's recall block follows the envelope, and #678 already strips it from
`text`. A legacy turn whose whole content was an old in-body recall block is
`system`, `system_kind: recall`.

It is classified from the raw entry, before recall stripping. Today's parsers
drop a turn left empty by stripping, so the classification has to happen first
or the row would never be returned.

### 5. The fields

Each user item keeps `text` and gains one nested object:

```json
"provenance": {
  "sender": {"kind": "peer", "name": "orchestrator-claude-code", "peer_id": "repow-1-1915fb4c"},
  "verified": true,
  "message_kind": "ask",
  "message_id": "msg-53b7d6a1",
  "correlation_id": "ask-703aac08",
  "delivered_as": "push",
  "body": "Run the gates & push",
  "attachments": [{"id": "att-1", "filename": "plan.pdf", "mime_type": "application/pdf", "size": 1234}]
}
```

- **`sender.kind`:** `peer`, `human`, `terminal`, `system` or `unknown`.
- **`system_kind`:** `compaction`, `task_notification`, `meta` or `recall`.
- **Coverage:** every user item that a new daemon returns from `/transcript`,
  `/timeline` or timeline search carries `provenance`.
  - `/timeline` selects the history entry for a user turn over the live event,
    even though their ids differ today:
    - the Stop hook's user event has no `turn_id`;
    - Codex posts its `turnId`, while history uses the entry offset.

    A live user event matched to a history entry is replaced by it, so it gets
    computed provenance.
  - A timeline user item that exists only as a live event, with no history entry
    to read, carries `sender.kind: unknown` and `verified: false`.
  - So an absent `provenance` always means an older daemon, which is the only
    case where the app may fall back to its own parser.
- **Live `chat_turn` events** are unchanged; a refresh reads `/transcript`.
- **ACP and channel (#692, after the first implementation):** ACP prompts render
  through `proto.FormatInbound`, and the channel server renders the same bytes,
  pinned by `proto/testdata/inbound_parity.json` (Go and bun tests read it).
  Claude Code records a channel turn as `origin.kind: channel` inside a
  `<channel>` element, and marks a bare-envelope prompt `peer`; both are read
  back like inbox deliveries.

## Tests

- **Verified pushes:**
  - a delivered peer ask and a delivered human message (with the new id) are
    verified from their records;
  - a message with attachments, and an ask with its hint line, still verify.
- **Verified nudge:** a pull nudge is verified with `delivered_as: nudge`.
- **Unverified:**
  - an edited body;
  - an unknown message id;
  - legacy history without ids.

  Each is `verified: false`, with the claimed sender.
- **Terminal:**
  - an envelope typed in a Claude session's terminal (`origin.kind = "human"`,
    or no origin) is `terminal`, whatever its content;
  - a Codex user item without an envelope is `terminal`.
- **System:** a compaction (including one with `turnOrigin: peer`), a task
  notification and a skill body are `system`, with their kinds.
- **Real-runtime fixtures:** the Claude Code and Codex fixtures are taken from
  real transcripts.
- **Senders:** a human surface's message is `human` with its surface, and Prass's
  own is `human` by the human peer's id.
- **Timeline:**
  - a live-only user item carries `unknown`, never no field;
  - a user turn present in both live events and history is returned from
    history, with computed provenance.
- **Edge rows:**
  - an `origin.kind = "peer"` entry without a Repowire envelope is `unknown`,
    with its full text;
  - a legacy recall-only entry is `system/recall`, not dropped.
- **Cost:** a 500-turn page makes one message query.

## Appendix: revision 4, if a real forgery threat appears

The minimal version trusts that a delivered envelope whose message id and body
match a record came from that record's sender. A local session that deliberately
copies a real message's id and exact body through Claude Code's native
session-to-session channel would show as that sender, with that sender's real
words.

If that, or another untrusted inbox producer, ever becomes a real threat,
revision 4 (in this file's history, at `1da8596d`) closes it:
- an unguessable delivery id per attempt, rendered in the envelope;
- a `message_deliveries` receipt table (schema 21), storing the exact rendered
  envelope and the runtime session, written on transport submission;
- `delivered`, `copy` and `claimed` evidence, decided by the earliest valid
  occurrence in the session's own transcript.

It was reviewed sound under its trust assumptions, at the cost of a migration,
an ack-handling refactor and three slices.
