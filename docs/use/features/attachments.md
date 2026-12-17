# Attachments

## What it is

Attachments let dashboard and Telegram users send files or images through the daemon. The receiving message includes structured attachment metadata plus a local file path fallback the target agent can read with its normal tools.

## When to use it

Use attachments when a human wants an agent to inspect a screenshot, image, document, log bundle, or other short-lived file without manually copying it into the target workspace.

Use normal text asks when the context is small enough to paste directly. Slack currently routes text control messages only; it does not relay files.

## Setup

No separate attachment service is required. Start the daemon and use a surface that supports uploads:

- Dashboard compose bar.
- Telegram photos and documents.
- Relay-hosted dashboard uploads, tunneled back to the local daemon.

Files are stored under `~/.repowire/attachments/`.

## Common workflows

1. Pick several files through the dashboard compose bar, paste or drop more, or send a Telegram photo/document. Remove individual dashboard files before sending.
2. Repowire stores the attachment in the local attachment directory.
3. The outgoing ask or notify carries attachment metadata and a text fallback with the local path.
4. Ask the target agent to inspect that path with its normal file-reading or image-reading tool.

When Repowire sends a message with attachment metadata back to Telegram, the bot sends local image files as photos and other local files as documents when it can access the daemon-local path. If the file is not local to the bot, it falls back to a download link.

## Commands and API

- `POST /attachments` uploads a file to the daemon.
- `GET /attachments/{id}` downloads a retained attachment.
- Dashboard and Telegram call those routes for you.

Attachment metadata is carried with asks, notifications, and dashboard events; agents usually interact with the local path in the message body.

## Limits

- The dashboard and iOS allow up to 10 files per message, each up to 10 MB (10 × 1024 × 1024 bytes, or 10 MiB). There is no total-size cap or file-type restriction. The dashboard sends files as picked, without image resizing.
- If a dashboard selection would exceed either limit, the whole incoming batch is rejected with a reason and the prior selection stays. Scheduled sends and inbox replies still carry text only.
- The dashboard and the iOS app upload a message's files one at a time and show which one is going up ("Uploading 2 of 3…"). An upload that fails names the file and why, for example "Attachment 1 of 1 didn't upload (timed out)"; an upload gives up after 60 seconds. A retry, whether the upload or the send failed, reuses what already uploaded and uploads only the rest.
- An attachment is kept while a stored message still names it (an agent's message, the human's inbox item, or a queued delivery), and that message's content lasts `retention.content_days` (7 days by default). A file uploaded long ago and attached to a new ask therefore lasts as long as the new ask. A file no message names is removed `content_days` after its upload. Dashboard events keep an attachment's metadata after its file goes, so an old event's preview can 404.
- Repowire passes paths to agents; it does not force a runtime to inspect the file.
- Slack file relay is not part of the current Slack surface.
- Through the hosted relay, upload payloads tunnel back to the local daemon before the target agent sees the path.

## Across machines

An ask or notify to a peer on another machine (`name@machine`) carries attachments the way a local one does. Before the send, the sending daemon uploads each file to the other machine's own attachment store through the relay, and the message names those copies, so the recipient reads a path on its own machine. The other machine names only files in its own store, and the sender ships only files from its own store (an upload's `id` or `binding`), never an arbitrary path.

- **All or nothing.** If any file cannot be read here, or does not reach the other machine, no ask or notify goes out, and the sender gets one error naming the file and why (for example "attachment second.txt (2 bytes) did not reach beta: … HTTP 504 … Nothing was sent"). Files that did arrive before the failure are unreferenced there and expire under its retention.
- **Older machines.** The other machine must advertise `remote_attachments` in its machine descriptor (releases after v0.23.10). An older one is refused with 422 ("beta runs a version that cannot receive attachments") before anything is uploaded: it would otherwise deliver the text and drop the files.
- **Limits.** The per-file limit is the local one, 10 MiB, and the files count against the other machine's store like its own uploads. The other machine stores a file only for a peer the sender could message.
- **A note to the human** from a machine that is not home goes home with its attachments. If home can't take them (an older version), or a file isn't an upload in this machine's store, the note stays in this machine's inbox and the sender gets a `warning` that the human may not see it ([Machines](../../concepts/machines.md)).
- **The human's sends** (`POST /conversation`) to an agent on another machine carry attachments the same way: the dashboard composer and the iOS composer offer them. The iOS app offers Attach only when both home's and the other machine's descriptors carry `remote_attachments`; for an older machine the composer stays text only.
- **A reply's attachments** reach an asker on another machine the same way. A reply to an ask (or to one delegated there) uploads its files to the asker's machine before it closes the ask, all or nothing (an ask delegated on to a third machine takes two hops, each under its own ask): if one does not arrive, the reply is refused naming the file, nothing is sent, and the ask stays open. The asker's machine must advertise `remote_reply_attachments` (releases after v0.23.12); to an older one the reply is refused with 422 ("alpha runs a version that cannot receive a reply's attachments") before anything is uploaded. The upload is allowed by the ask itself, not by circles: an open ask the asker's machine sent to the replier's machine, for its asker. The result names the files on both machines, so a reply read back after a lost push keeps them. If the asker's machine no longer holds a file when the answer is delivered (it expired), the answer still arrives, saying "1 attachment of this reply could not be found on this machine".

### Known limit: about 450 KB/s per file

Each file crosses the relay as one request, base64-encoded (a 10 MiB file is about 13.3 MB on the wire). Once the file has reached the relay, the other machine has 30 seconds to take it and answer. A 10 MiB file therefore needs about 450 KB/s (roughly 3.6 Mbit/s) from the relay to the other machine. On a slower link a large file fails with 504 ("machine did not respond in time") and, by the rule above, nothing is sent. It is not retried automatically. Send smaller files, or put the file somewhere both machines can read and send its location as text.

### Known limit: two large files in flight per account

The hosted relay carries at most 32 MiB of request bodies in flight for one account, which is two 10 MiB files at once. Past that, a file is refused at once with 429 ("The relay is carrying too much for this account right now; try again shortly"), and by the rule above nothing is sent. It is not retried automatically: send it again shortly.

To keep within that limit, each daemon sends large files (over 1 MiB) to other machines one at a time: a large file waits for the previous one's answer before it leaves. The relay's 30 seconds start only once it has left; the wait itself lasts as long as the send's request does (a caller that gives up first gets 504, and nothing is sent). Smaller files and messages never wait. Two machines of one account sending large files at the same moment can still meet the relay's 429.

## Troubleshooting

- Uploads fail from the remote dashboard: confirm relay access is connected and the local daemon is reachable.
- Telegram photos do not reach the agent: confirm the Telegram bot can reach the daemon and `/attachments` is not blocked by a proxy.
- The target agent cannot read the path: confirm the agent runs on the same machine or filesystem where the daemon stored the attachment.

## See also

- [Dashboard](dashboard.md)
- [Telegram](telegram.md)
- [HTTP API](../../reference/http-api.md)

## Saving a bound upload

For new uploads on a daemon that returns a binding descriptor, the web Files
inspection can offer **Save a copy**. It reads only the current authenticated
connection and verifies the exact upload/store/instance and byte count before
preparing a download. It refuses old-server responses without positive proof,
foreign store descriptors, redirects, missing bytes, and modified file contents;
it never falls back to an arbitrary path or another machine. Older attachments
remain metadata/source links in this index; their existing legacy chips still
work under their original rules.

Saving is explicit, with no automatic image or active-content preview. A saved
browser/OS copy may outlive server retention. Temporary browser blobs are revoked
when the inspection closes or its source/connection changes. Native download
helpers are available for coordinated app integration; this does not claim a
native export UI or device runtime gate has passed.

The private binding association is retained only with its bytes. An ordinary
daemon restart or machine-label rename does not change its store identity; a
reinstall without the private store cannot verify old descriptors. Copying a
whole store does not attest to the original physical machine. Forwarding files
and remote file discovery are outside this slice.
