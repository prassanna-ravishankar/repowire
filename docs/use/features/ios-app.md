# iOS app

## What it is

The Repowire iOS app is a native client for your mesh. It connects through the relay and sends as `@dashboard`, so agents treat what you send as direct user instructions. It is also a surface of the [human inbox](../../concepts/human-inbox.md), named `ios`: messages to the human reach your phone as notifications, and reading or replying in the app marks them on every surface.

The app has four tabs:

- **Home** is your orchestrator's conversation, with what needs you above it and the agents at work below that. The orchestrator is the peer with `role: orchestrator`; if more than one runs, pick yours from the top-left button or Settings, and the app remembers it by `peer_id`. Settings opens from the gear.
- **Inbox** lists open asks first (answer, approve, deny, or close a plain ask with **Got it**), then replies and notes from agents, with read state shared with Telegram and the dashboard. Its badge counts only what needs you.
- **Agents** lists peers by circle, the orchestrator pinned on top. Each opens its conversation.
- **Jobs** shows running jobs, the newest failures (folded to one line when none is from the past week), and recent jobs a page at a time. Tap a job for its details. It uses the daemon's job groups and pages (`GET /jobs?view=summary&group=…`, see [HTTP API](../../reference/http-api.md#pages)); against a daemon that does not page yet it loads the summary list once and groups it the same way.

A conversation works like Messages. Messages from you (the app, Telegram, Slack or the dashboard) show as yours, messages from other agents show with their sender, and memory the daemon recalled for the agent folds into one line. Replies and notes the agent sent you appear in the thread, and an ask you sent shows **Waiting for a reply** until it is answered. Time shows between bursts of messages, not under each one. Scroll up and a button in the corner returns to the newest message; swipe down on the thread or tap it to put the keyboard away. Send is an ask (expects a reply) by default; touch and hold the send button to switch to a notification. The **+** attaches a photo (sent as a JPEG, at most 2048 px) or a file from Files, up to the daemon's 10 MB limit. The **i** button shows where the agent runs. A draft is kept per agent. Long-press a message to copy it or see the original text. Tapping a notification opens its conversation, or the inbox for an open ask.

The app requires iOS 26.

## Install

The app is not on the App Store yet. Build it onto your iPhone from Xcode: see [Install on your iPhone](../../contributing/ios-app.md#install-on-your-iphone).

## Setup

1. Enable the relay on the machine running your agents:

    ```bash
    repowire setup --relay
    ```

2. Copy `relay.api_key` from `~/.repowire/config.yaml`.
3. In the app, enter the relay host (`relay.repowire.io` for the hosted relay) and paste the key. The app checks the key against the relay before saving it to the Keychain.

To receive notifications, open **Home → Settings (gear) → Turn on notifications**. The app asks for permission there, not at launch. Once permitted, it re-registers its device token on every launch, which keeps the relay's record of whose phone it is current.

## Notifications

Every item stored in the human inbox is pushed to each registered install, while the relay is connected:

| Item | Notification | Actions with `preview: true` |
| --- | --- | --- |
| Tool permission request | `@peer needs approval` | Allow, Deny |
| Ask or question | `@peer asks` | Reply |
| Reply to an ask you sent | `@peer replied` | Opens the app |
| Notify | `@peer` | Opens the app |

By default a notification is content-free: it names the sender and the kind of item, and nothing an agent wrote leaves the mesh for Apple or your lock screen. Tapping it opens the app, which reads the item through the relay. You approve or answer from the app, where you can see what you are approving. To put up to 240 characters of the text in the notification and get the lock-screen actions above, set:

```yaml
human:
  surfaces:
    ios:
      preview: true
```

Broadcasts reach the phone only with `human.broadcast: true` and `human.surfaces.ios.broadcast: true`. Each push's outcome is on the message's trace (`surface_pushed` or `surface_failed`, `surface: ios`).

Push requires the relay to be configured for APNs; see [Relay](../../operate/relay.md#push-notifications). If it is not, each push records `surface_failed` and the app still works in the foreground.

## Disconnecting

**Home → Settings → Disconnect** removes the key from the device. The daemon and agents keep running. The device's push token stays registered until APNs reports it invalid, which removes it automatically. To remove it sooner:

```bash
curl -s http://127.0.0.1:8377/push/devices
curl -s -X DELETE http://127.0.0.1:8377/push/devices/<token>
```

## Related

- [Relay access](relay-access.md)
- [Dashboard](dashboard.md)
