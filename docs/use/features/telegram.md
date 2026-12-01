# Telegram

## What it is

The Telegram bot is a surface of your [human inbox](../../concepts/human-inbox.md). Anything an agent sends you (a notify, an ask, a reply to your ask) is stored in the inbox and pushed to your Telegram chat. Messages you send route back into the mesh as tracked asks by default.

## When to use it

Use Telegram when you want phone-side mesh control, agent status updates, sticky routing to one peer, or image/document uploads from your phone.

Use the dashboard when you need a richer timeline or Jobs view. Use Slack when a team channel should drive the mesh.

## Setup

Create a Telegram bot token with `@BotFather`, identify the chat id Repowire should accept, then add both values to `~/.repowire/config.yaml`:

```yaml
telegram:
  bot_token: "..."
  chat_id: "..."
```

`repowire setup` writes those keys after the interactive prompt for Telegram credentials. When both are configured, setup installs the bot as an OS-managed user service alongside the daemon. There is no hosted Telegram bot; you bring your own bot. Use `repowire telegram start` only when intentionally running the bot separately on a machine that can reach the daemon.

## Common workflows

List and select peers:

```text
/peers
/select repowire
```

After `/select repowire`, every normal message opens a tracked ask to `repowire` until you `/clear` or select another peer. The reply keyboard shows display names for current and recent peers while routing internally by canonical `peer_id`.

Open an ask to a specific peer:

```text
@repowire status?
```

Send a fire-and-forget nudge:

```text
/notify @repowire deploy finished
/fyi logs are uploaded
```

Reply to an agent's message with Telegram's **Reply**: on an ask it acks the ask with your text; on anything else it opens a new ask to that agent. A reply to any part of a long, split message works. Plain text typed straight under an open ask (nothing else in the chat between them) answers that ask too, whichever agent sent it; a choice question still needs its buttons. Text right under an agent's note about its own open ask (a note whose reply link or thread names that ask) answers the ask as well. Anything else you type goes to the current conversation as a new message; use `@name message` to send something new even right under an ask. An ask that arrives just as you send counts as the message above yours. An agent's answer to your ask arrives as a Telegram reply under your original message.

Messages carry buttons only where a bot would offer a choice: a choice question shows its options (plus **✕ Deny** for a tool permission), and an acknowledge question shows **✓ Ack**. A plain message or a free-text ask has no buttons; Reply, or plain text right under it, is the answer. When an agent closes an ask or notice it sent (by acking its own message), its buttons go and a reply under it says who withdrew it; there is nothing left to answer.

Telegram gives bots no read receipts, so read state is implicit: whenever you send a message or tap a button in the chat, every unread item already in the chat is marked read on every surface. A message reads everything Telegram showed before it; a tap, even on an older message's button, reads everything the bot had sent by the time the tap arrived. An item that arrives afterwards, such as an agent's answer to your tap, stays unread. A message replayed after an outage reads only what preceded it; a replayed tap (Telegram expires them quickly) can also read items sent between the tap and its handling. Items stored while the bot was offline are not sent when it reconnects ([#480](https://github.com/prassanna-ravishankar/repowire/issues/480)); read them on the dashboard or with `repowire inbox`. Buttons on older messages (**✓ Seen**, **✓ Ack**) keep working.

Send a photo when the target agent should inspect it. The bot uploads it to the daemon and includes it in the outgoing ask. Attachments sent by agents are uploaded back to Telegram as photos or documents.

## Commands and API

| Command | What it does |
| --- | --- |
| `/peers` (or `/start`, `/list`) | Show peers as inline buttons |
| `/select <peer>` | Sticky-route subsequent messages to that peer |
| `/switch <peer>` | Alias for `/select` |
| `/clear` | Clear the sticky target |
| `/keyboard on` / `/keyboard off` | Show or hide the persistent peer keyboard |
| `@peer message` | Open an ask to a specific peer and update sticky routing |
| `/notify [@peer] message` | Fire-and-forget notification; uses sticky target if omitted |
| `/fyi [@peer] message` | Alias for `/notify` |

Agents can reach your phone with:

```text
notify_peer("telegram", "deploy finished, green across CI")
# notif-delivery-1a2b3c4d inbox_item=inb-5e6f7a8b surfaces=telegram
```

`telegram` resolves to the human peer, so the message lands in your inbox even when the bot is down, and the sender gets a receipt. `repowire trace <delivery id>` shows whether the push reached Telegram (`surface_pushed`) or failed (`surface_failed` with `network`, `rate_limited`, `rejected`, `too_long`, `overloaded` or `no_receipt`). A unique service/human display name resolves across circles, so agents do not need to discover or pass the bot's configured service circle. Ordinary agent names remain circle-scoped.

## Limits

- Telegram traffic is not proxied by the relay; the bot talks directly to Telegram's API and to your daemon.
- Telegram updates are acknowledged only after Repowire handles them successfully. A transient daemon or Telegram API failure is retried instead of silently consuming the command.
- Attachments live in `~/.repowire/attachments/` with a 24-hour TTL and 10 MB upload limit.
- Messages sent from Telegram are the human's: agents see them as `@human`, framed as human instructions. The bridge is not listed as a peer. An answer to an ask you sent from Telegram is pushed back only to Telegram while the bridge is connected.
- Mesh broadcasts reach Telegram only with `human.broadcast: true` and `human.surfaces.telegram.broadcast: true`.
- The bot retries network failures and rate limits up to three times per message. A retry after a lost response can deliver the same message twice.
- Long messages are split into chunks of about 3900 characters. A reply to any chunk acts on the item; later replies on the thread anchor to the first chunk.
- Bot API errors are logged with the bot token redacted.

## Troubleshooting

- Bot does not respond to `/peers`: confirm `TELEGRAM_BOT_TOKEN` is set and the bot is registered with `@BotFather`.
- Messages route to the wrong peer: check the sticky target with `/peers`; `/clear` resets it.
- Photos do not reach the agent: confirm the daemon is reachable from the bot host and `/attachments` is not blocked by a proxy.

## See also

- [Attachments](attachments.md)
- [Control surfaces](../../concepts/control-surfaces.md)
- [Mobile mesh management](../workflows/mobile-mesh.md)
- [Diagnostic commands](../../troubleshooting/diagnostics.md)
