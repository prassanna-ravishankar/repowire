# Transcript provenance: the daemon says who wrote each turn

Status: draft, revision 2 (#667).

- **Revision 1** matched records by text and time and trusted Claude Code's inbox
  marker. A Codex design review showed that neither proves the daemon delivered a
  given turn.
- **Revision 2** binds each verified turn to a delivery receipt.

## Problem

`GET /peers/{peer}/transcript`, `GET /peers/{peer}/timeline` and the dashboard's
live `chat_turn` events return user turns as raw text. When the daemon delivered a
message, that text is its own envelope inside Claude Code's inbox preamble:

```
Another Claude session sent a message:
<peer-message from="@orchestrator-claude-code" to="@backend" type="ask" correlation-id="ask-1" message-id="msg-1">
Run the gates &amp; push
</peer-message>
```

A message from the human uses another form: `@telegram → @backend: ship it`.

Clients therefore guess who wrote a turn:
- The iOS app parses the envelope (`MessageEnvelope` in RepowireKit).
- The dashboard (`PeerView.tsx`) treats every user turn as the human's.

The daemon writes these envelopes, so it should say who wrote each turn.

## Threat boundary

Trusted:
- the local host;
- the runtime's transcript files;
- callers of the authenticated daemon API.

Not trusted:
- what messages say, whether from peers, the human or pasted text;
- other producers that can inject into a runtime's inbox. Claude Code's native
  session-to-session messages arrive through the same inbox, with the same
  `origin.kind = "peer"` marker as the daemon's deliveries.

The goal: no text a peer, the human or another session writes can make a turn
appear to come from someone who did not send it.

## Design

### 1. Every envelope carries the message id, from one renderer

`formatInboundMessage` moves to `proto` as the one renderer. The hooks, the
codex bridge, ACP prompts and the daemon itself all use it, and the channel
server mirrors it, with a test pinning the two together.

- The peer form already carries `message-id`.
- The human form gains it: `@telegram → @backend [msg-…]: ship it`.

Every delivered message is then named by id, with no text matching.

### 2. Delivery receipts

When a transport accepts a frame, the daemon records a receipt:
- the hook acks `accepted`;
- the codex bridge starts or steers the turn;
- ACP accepts the prompt;
- a replayed queued frame is written.

It records the receipt in a new table, `message_deliveries` (schema 21):

| column | |
|---|---|
| `message_id` | the record delivered (`peer_messages.id`) |
| `peer_id` | the recipient |
| `form` | `push` (the body) or `nudge` (the pull pointer) |
| `digest` | sha256 of the rendered text the runtime received, whitespace collapsed |
| `delivered_at` | when the transport accepted it |
| `bound_turn` | the transcript item first matched to it (see 4), empty until then |

**Why whitespace is collapsed.** The digest covers the rendered envelope with its
whitespace runs collapsed. The live path (the Stop hook's `cleanText`) and the
history path then hash the same turn alike.

**Retention.** Receipts follow the records' retention: records are kept 180
days, and a receipt goes with its record.

**Rollback.** Schema 21 means a rollback restores the pre-switch backup, as
schema 20 did.

### 3. Sender identity is snapshotted when the message is recorded

`peer_messages` gains `from_role` (`human`, `agent`, `orchestrator`, `service`)
and `from_surface`. The surface is the human's channel when the sender is a
surface peer such as `telegram` or `dashboard`.

Both are taken from the registry when the message is recorded. A later rename or
eviction cannot change who sent it, and no name heuristic is involved. Rows from
before schema 21 have neither, so their sender role is `unknown`.

### 4. Reading a turn

Provenance is computed only for the turns a response returns: one page of the
transcript or timeline, or one live `chat_turn`. Each turn goes through these
steps in order.

1. **Runtime structure decides first, from structured fields only:**
   - a compaction summary (`isCompactSummary`) → `system/compaction`;
   - `origin.kind = "task-notification"` → `system/task_notification`;
   - a local command's output (`<local-command-stdout>`, `<command-name>`) →
     `system/command`;
   - a skill body (`isMeta` without a peer origin) → `system/skill`;
   - the Stop hook's ask reminder → `system/stop_reminder`.

   Codex has its own equivalents where they exist.
2. **An explicit id and a receipt.**
   - The turn's text is parsed for the envelope's message id. This is the one
     place text is read, and only to find the id.
   - Look up that id's receipts for this peer. The runtime session's recipients
     come from `session_bindings`, so a resumed session under a new peer_id
     still finds its own.
   - If a receipt's digest equals the turn's digest, the turn is **delivered**:
     - `sender` comes from the record's snapshot (3);
     - `message_kind`, `correlation_id` and `attachments` come from the record;
     - `delivered_as` is the receipt's form.
   - A receipt binds to the first turn that matches it, in transcript order.
     Any later turn with the same text, such as a pasted copy, is a **copy**: it
     says what that sender said, but it is not the delivery.
3. **An envelope without a match is a claim.** A turn that has an envelope shape
   but no matching receipt keeps `sender.kind = unknown`, with the parsed
   attributes in `claimed_sender`. This covers:
   - a native session-to-session message that imitates the daemon;
   - an edited text;
   - a message from before schema 21.

   It is never reported as an authoritative identity.
4. **Anything else is the session's own input.**
   - For Claude Code, a turn with no structured origin is `terminal`.
   - For Codex, a user item the bridge did not deliver (no receipt) is
     `terminal`.
   - When the runtime gives nothing to go on, the turn is `unknown`.

Every lookup is by message id, scoped to the recipient. A page needs at most one
query for its ids, with no time-window scans. Only returned items are enriched.
`timeline`, and the search over it, use the same function on the items they
return.

### 5. The fields

Each user turn keeps `text`, with the recall stripped (#678). It gains a nested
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

| evidence | sender | show |
|---|---|---|
| `delivered` | from the record | the sender, by name |
| `copy` | from the record | the sender, marked as a repeat; never deduped as the original |
| `claimed` | `unknown`; `claimed_sender` holds the envelope's claim | unverified, with the claimed name styled as a claim |
| `runtime` | `terminal` or `system` (with `system_kind`) | the session's own input, or a system row |
| `none` | `unknown` | the raw `text` |

**`sender`:**

- `kind` is `peer`, `human`, `terminal`, `system` or `unknown`.
- `name` is the display name when sent. A message from the human peer itself
  has `name: "human"`.
- `role` and `surface` come from the snapshot (3).

**`message_id` on a claim:** a `claimed` turn keeps the envelope's
`message_id` when it names one. It is the envelope's claim, never deduped on.
The same goes for its `message_kind` and `correlation_id`.

**`body`:**

- For `delivered` or `copy` with `delivered_as: push`, it is the record's text.
  The digest proves the runtime received exactly that.
- For `delivered_as: nudge`, it is the pointer line the runtime received. The
  full message is `message_id`, fetched only if the agent read it.
- For `claimed`, it is the envelope's inner text, unescaped.
- For `runtime` and `none`, it is the turn's text.

**`system_kind`:** `compaction`, `task_notification`, `command`, `skill`,
`stop_reminder` or `recall`. `recall` covers a legacy turn whose only content is
an old in-body recall block.

**`attachments`:** the record's stored metadata, with its own field names
(`filename`, not `name`).

## Live events

`chat_turn` user events get the same provenance.

**Hooks.** The Stop hook already reads the transcript entry. It adds the
entry's `uuid` and its structured origin (`origin.kind`, `isMeta`,
`isCompactSummary`) to the post. The daemon classifies from those fields, and
binds receipts by the entry `uuid`, which is the same key the history parser
uses.

**Codex bridge.** The bridge posts each user item separately, with its item id.
A steer that adds several items gives several posts. Its "origin" is simply
whether that item was one it delivered, which it records as the receipt.

**Trust.** Supplied fields are trusted only as far as the API caller is: they
come from authenticated local processes. A receipt match is still required for
`delivered`.

## Slices

1. **Wire and records:**
   - the shared renderer, with `message-id` in every envelope;
   - `message_deliveries` receipts;
   - the `from_role` and `from_surface` snapshot.

   This is schema 21. Nothing reads them yet.
2. **Read:** provenance on `/transcript`, `/timeline` and its search, and live
   `chat_turn`, with the hook and bridge fields from "Live events". There are
   fixtures for every classification row, including the combinations found in
   live transcripts:
   - compaction with `turnOrigin: peer` but no origin;
   - task notifications without `turnOrigin`;
   - local command output;
   - auto-continuation.
3. **Clients:**
   - The dashboard renders by `evidence`.
   - The app switches and drops `MessageEnvelope.parse`. It keeps the parser as
     the fallback for a daemon without `provenance` and for legacy history.

## Tests

- **Delivered:** a push delivery and a nudge delivery each verify against their
  receipts, and the two `body` values differ as specified.
- **Copy:** a second byte-identical turn is `copy`.
- **Edited:** a turn whose text differs from the receipt is `claimed`.
- **Forgery attempts:**
  - an envelope typed in the terminal is `terminal`;
  - an envelope with a real message id but a different body is `claimed`;
  - a native inbox message imitating the daemon (`origin.kind = peer`, no
    receipt) is `claimed`;
  - none of these may ever be `delivered`.
- **Legacy:** a row from before schema 21 is `claimed` with `unknown` role, and
  a legacy recall-only turn is `system/recall`.
- **Live and history:** the live `chat_turn` and the transcript give the same
  provenance for the same entry, despite whitespace collapsing.
- **Codex:** a bridge-delivered item is `delivered`; a typed item is `terminal`;
  two items from one steer are each matched.
- **Cost:** a 500-turn page makes one id-keyed receipt query.
