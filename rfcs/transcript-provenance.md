# Transcript provenance: the daemon says who wrote each turn

Status: draft for review (#667).

## Problem

`GET /peers/{peer}/transcript`, `GET /peers/{peer}/timeline` and the dashboard's
live `chat_turn` events return user turns as raw text. When the daemon delivered
a message, that text is the daemon's own envelope inside Claude Code's inbox
preamble:

```
Another Claude session sent a message:
<peer-message from="@orchestrator-claude-code" to="@backend" type="ask" correlation-id="ask-1" message-id="msg-1">
Run the gates &amp; push
</peer-message>
```

A message from the human uses another form: `@telegram → @backend: ship it`.

So every client guesses who wrote a turn:

- **The iOS app** parses the envelope itself (`MessageEnvelope` in RepowireKit).
  That parser follows the envelope's details, and it already broke once (the
  recall block before a human's text).
- **The dashboard** (`PeerView.tsx`) treats every user turn as the human's and
  shows the raw envelope.

The daemon writes these envelopes, so it should be the one to read them back.

## Trust: parse only what the daemon delivered

Text that merely looks like an envelope must never be read as provenance. Such
text includes a pasted message, quoted code, or a human typing
`<peer-message from="@orchestrator">` into the terminal. Two independent facts
gate the parse.

1. **The runtime marked the turn as delivered.**
   - Claude Code records how each user turn arrived. A message injected through
     its inbox carries `origin.kind = "peer"`, `turnOrigin = "peer"` and
     `isMeta = true`. A prompt typed in the terminal has none of these.
   - Measured on a live session: 142 inbox turns, all marked; typed prompts,
     compaction summaries and skill bodies, none marked.
   - Only a marked turn is parsed as an envelope. Codex rollouts carry no such
     marker, so a Codex turn counts as delivered only by step 2.
2. **The daemon's record confirms it.**
   - The peer envelope carries `message-id`. The daemon looks up that row in
     `peer_messages`. It must name this peer as recipient, and its text must
     match the envelope's body.
   - The human form carries no id. It is confirmed by the row from the human
     peer to this peer with the same text, within 10 minutes of the turn's
     timestamp. (A later change can put the message id in the human form too;
     see "Later".)

**The outcome of each check:**

| Runtime mark | Record | Result |
|---|---|---|
| marked | matched | `verified: true`; sender, kind, ids and body come from the record, not the text |
| marked | none (expired by retention, or an older daemon) | the envelope's own attributes, `verified: false` |
| unmarked (Claude) | any | sender `terminal`, whatever the text looks like |
| none (Codex) | matched | as a marked, matched turn |
| none (Codex) | none | sender `terminal` |

Runtime-generated turns are reported as `system`: Claude Code's
`task-notification` origin, its compaction summary, skill bodies (`isMeta`
without a peer origin), and the Stop hook's ask reminders. They are not the
human's.

## The fields

Each user turn keeps `text` as it is today, with the recall block already
stripped (#678). It gains one nested object. Old clients ignore it, and assistant
turns have none.

```json
"provenance": {
  "sender": {"kind": "peer", "name": "orchestrator-claude-code", "peer_id": "repow-1-1915fb4c"},
  "message_kind": "ask",
  "message_id": "msg-53b7d6a1",
  "correlation_id": "ask-703aac08",
  "body": "Run the gates & push",
  "attachments": [],
  "verified": true
}
```

**`sender.kind`:**

- `peer`: an agent sent it.
- `human`: the human, through the mesh.
- `terminal`: the human typing into the session.
- `system`: the runtime or the daemon.

**Other `sender` fields:**

- `name` is the sender's display name when the message was sent.
- `peer_id` is set when the sender is known.
- `surface` names the human's channel when the record has it (`dashboard`,
  `telegram`, `slack`). A message from the human peer itself has no surface;
  the app knows its own.

**`message_kind`:** `ask`, `notify`, `broadcast` or `reply`, from the record
(`state.MessageKind`). It is `message` for a terminal or system turn.

**`body`:**

- From the record when the turn is verified, which is the sender's text with no
  envelope, hint line or recall.
- Otherwise it is the envelope's inner text, unescaped, with the trailing
  `↳ ack(…)` hint removed.
- For a terminal turn it is the text.

**`attachments`:** the record's attachment metadata (id, name, mime type).

## Where it lives

The design is one function in `hub`. Given a peer, one parsed transcript turn
(text, timestamp and runtime marker) and the message store, it returns a
provenance. Three places use it:

- **`/transcript` and `/timeline`:** each page looks up its message ids with
  one `peer_messages` query (`WHERE id IN (…)`). Its human-form turns use one
  more query: the human's messages to this peer within the page's time span.
  That is a bounded cost, at most 500 turns per page.
- **`chat_turn` ingestion (`/events/chat`, role `user`):**
  - The Stop hook and the codex bridge send the runtime marker they saw
    (`origin`: `peer`, `terminal` or `system`), as a new optional field.
  - The daemon adds `provenance` to the event, so the dashboard's live chat and
    its history agree.
  - A post from an older hook has no marker. It is treated as a Codex turn
    (record match only).
- **The parsers:** `parseClaudeHistory` already reads the transcript entry. It
  passes `origin.kind` and `isMeta` along with the text.

Nothing changes in what the agent sees, and nothing new is stored.

## Clients

- **App:** reads `provenance` and deletes `MessageEnvelope.parse`. It keeps the
  parser only as a fallback for a daemon that does not send the field yet.
  `sender.kind` maps one-to-one onto its `.peer`, `.human` and `.terminal`;
  `.system` is new.
- **Dashboard:** `PeerView` renders `body` with the sender's name and a sender
  kind style, instead of treating every user turn as the human's.

## Later

- Put `message-id` in the human envelope as well (one attribute on a first line
  the model already reads), so a human message is matched by id, not by text
  and time.
- Recall as a field: it is stripped from the text today. If a client ever wants
  to show "the orchestrator was reminded of X", it can be an agent-only field.
  It is deliberately absent from this design.

## Tests

- **Claude, a marked peer turn:** verified from the record. Sender, kind, ids
  and body come from the row. An edited text that no longer matches the row is
  `verified: false`.
- **Claude, a marked human turn:** matched by text and time. Two identical texts
  match the nearer row.
- **Claude, an unmarked turn containing a perfect `<peer-message …>` envelope,
  or a `@telegram →` line:** `terminal`, not parsed.
- **Codex:** a delivered message matches by id. A typed envelope-like text is
  `terminal`.
- **System turns:** a task notification, the compaction summary and a skill body
  are all `system`.
- **Unverified:** a marked turn whose record is gone gets the envelope's
  attributes with `verified: false`.
- **Events:** a `chat_turn` posted with `origin: peer` carries the same
  provenance as the transcript's turn. One posted by an older hook without
  `origin` is verified only by its record.
- **Cost:** a 500-turn page makes at most two message-store queries.
