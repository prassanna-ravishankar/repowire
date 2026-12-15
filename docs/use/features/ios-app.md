# iOS app

## What it is

The Repowire iOS app is a native client for your mesh. It connects through the relay and sends as you, the human, through the daemon's `POST /conversation` with `surface: ios`, so agents treat what you send as direct user instructions. A daemon older than that route gets the send on `/ask` instead. Who wrote each prompt in an agent's work comes from the daemon's transcript provenance, v0.13.35 or later; with an older daemon, prompts show as plain text with no sender. It is also a surface of the [human inbox](../../concepts/human-inbox.md), named `ios`: messages to the human reach your phone as notifications, and reading or replying in the app marks them on every surface.

The app has two tabs, **Chat** and **Agents**, and opens on Chat. Settings opens from the gear in either.

### Chat

Chat is one agent at a time, your orchestrator by default. It is the agent's **Simplified** view: the **Simplified** | **Expanded** switch under the title (beside it, in the navigation bar, with the phone on its side) opens its work, the **Expanded** view, on the Agents tab, as on the [dashboard](dashboard.md). It reads that agent's Direct conversation from the daemon (`GET /conversation?peer=…&zoom=direct`, see the [HTTP API](../../reference/http-api.md)) and refreshes on the event stream. The orchestrator is the peer with `role: orchestrator`; if more than one runs, pick yours in Settings, and the app remembers it by `peer_id`. A daemon without the projection shows **Needs a laptop update**.

The title names the agent and its state, and opens the switcher. The switcher lists every agent you can talk to, those with open questions for you first, each with two counts from the daemon's `GET /conversations`: a filled badge for what needs you (`open_asks_count`) and an outlined one for unread (`unread_count`). The title shows the same counts for the agents you are not looking at, and the Chat tab's badge counts everything that needs you. These are the numbers the dashboard shows.

An agent's question shows in the thread where it was asked, marked **Question**, with its answers as chips under it; an approval (a tool permission) shows **Approval needed** with **Deny** and **Allow**, or, when the agent's hook knows its session, **Deny**, **Allow once** and **Allow <Tool> for this session**. The last lets that session run the tool without asking again until it ends (at the accessibility text sizes it sits under **More**, so the chips stay on one row); only your answer can grant it, never an agent's (see [tool approval](../../concepts/message-types.md#pretooluse-tool-approval-claude-code)). An agent's **About** lists what its session may run under **Allowed this session**, each with **Revoke** (`GET` and `DELETE /peers/{id}/approval-grants`). At the accessibility text sizes a card takes at most a third of the screen: its text stops growing at the first of those sizes, its body gives way at the lines that fit (a tap on it reads it all), and its chips stay on one row, scrolling sideways if they don't fit. Questions pinned above the composer follow one rule at every size and either way up: each card shows the lines of its body that fit in a third of the thread, at least one, so its chips stay in view. When a card resting at the thread's end would sit under the top bar with its answers in view (a phone on its side), Chat pins the agent's open questions above the composer under **Needs you**, as Expanded does, so you never see an answer without what it answers; it puts them back in the thread when there is room again, such as the phone upright. On a phone on its side the **Needs you** title is left out, since each card already says **Question** or **Approval needed**, and the composer's **+** and send buttons stop growing at the first accessibility size, so the composer stays above the tab bar. The composer never answers a question by itself: what you type is a new message unless you chose otherwise. A question without options takes a written answer through its **Reply** chip, which attaches it to the composer as a **Replying to** chip, and what you send answers it (`in_reply_to`, daemons with #734); its ✕ makes the next send a new message again. Expanded lists every question and approval waiting on you above its composer, each with its own chips and **Reply**. While anything waits on you in a thread, a pill under **Simplified**/**Expanded** says how many (**2 open**); each tap goes to the next, oldest first, and round again. A question without options also has **Done**, which closes it without a reply: an empty reply to its inbox item (`POST /inbox/{id}/reply`; daemons with the `mail` capability; an older daemon gets **Got it**, which replies "Got it."). A chip that fails says "Couldn't send your answer. Try again." A settled question stays in place, marked **Answered**, **Withdrawn by** its sender, **Expired**, **Lost** or **Closed**, with your answer under it. Your own message reads quietly under it how it stands: **Sent**, then **Read** once its agent has it (a receipt: it stops growing at the first accessibility text size) (`outbound_state` and `read_at`, daemons with `mail`), or **Not delivered**. A send to an agent on another machine, or through a daemon before `mail`, reads **Waiting for a reply** until the agent answers.

A message from an agent counts as unread until at least half of it has been on screen with the app in front, the dashboard's rule (a message taller than two screens counts once it fills the screen); then the app marks it read (`POST /inbox/{id}/read`) and every surface's count drops.

The thread follows new messages while you are at the newest one, and stays at its end when a message there grows (**Show all**, a reply that settles taller), as the dashboard does. Scrolled up, it keeps your place (older messages load above as you reach the top, and the one you were reading stays where it is on screen), and a button above the composer jumps back to the newest message, counting what arrived meanwhile (**3 new**). It never moves the thread while your finger is on it or while it is still coasting, and a thread shorter than the screen does not move at all: it sits at the bottom, its newest message by the composer. New work arriving does not throw the thread past its end, however different its messages' heights, and what you opened in the Expanded view (a prompt read in full, a run's earlier calls, a subagent's work, a tool call's sheet) stays open as more work arrives.

Your messages are bubbles on the right; an agent's read as plain text across the width of the thread. Its questions and approvals keep their cards. Message bodies render GitHub-flavoured markdown, as the web does. Images show as links and are never loaded, raw HTML shows as its source, and only http, https and mailto links open. A link to a file on the agent's machine (`file://`, as agents link the files they read or edit) shows its path as code, with a line link as `:42`, so you can select and copy it; it can't open on the phone. A word in code wider than the line, at the largest text sizes, breaks between characters and never gains a hyphen, so an identifier or path reads as it is. A message longer than the daemon sends, or one from an older daemon that sends only an excerpt, offers **Show all**, which loads the rest in place. Under the last message an agent sent in a turn, one muted line says what the turn did, in the dashboard's words: **Worked 3m · 6 tools · 1 subagent · 14:32** (the time in your phone's format, with the date when not today), or **Working 1m · 3 tools** while it runs, counting up. It counts the turn's own tool calls and the subagents they started. Under a finished turn that changed, tested or opened something, a quiet card says what it did. **+120 −34 in 5 files** counts the lines its edits changed, its subagents' included. **Tests passed:** or **Tests failed:** gives its last test run with the command, which wraps only at its spaces. **Tests ran:** means the run's result isn't the command's own, as with `go test | tail`; the card never guesses. A **Pull request #1072** chip opens the PR the turn created, in the GitHub app when it's installed. The line above it opens the turn in Expanded. It comes from the turn's own tool calls ([`turn.result`](../../reference/http-api.md)), not git. Tap it to open the agent's work, its **Expanded** view, at that turn, marked for a moment (`GET /peers/{id}/timeline?around=<session_id>:<turn_id>`); a turn older than the newest 500 items opens at the newest. The daemon reads turns from the agent's transcript, which Claude Code and Codex agents have. Otherwise time shows between bursts of messages, not under each one; a burst whose turn line carries the time has no separate time line. Long-press a message to copy it, select its text, reply to it (your message is linked by `in_reply_to`) or share its text.

Everything you send goes through `POST /conversation` as mail: it opens nothing for the agent to ack, and reads sent, then read. You can message an offline agent: the daemon holds it until the agent is back, and the composer says **Waits until** the agent **is back**. The **+** attaches photos or files, up to the daemon's 10 MB limit each and 10 in one message; you can also paste or drop them. An agent on another machine takes text only, so its composer has no **+**. The composer grows to six lines as you type, two with the phone on its side, then scrolls; its placeholder stays on one line, shrinking to fit rather than wrapping. The **+** and send buttons grow with the text size, so at the accessibility sizes each still holds its icon above the keyboard. A photo is sent as a JPEG at most 2048 pixels on its long edge, upright, without its EXIF (location included): a few hundred KB. An upload is given 60 seconds plus about 1 second per 8 KB, up to 5 minutes, so a slow connection finishes it rather than timing out, and a send keeps going for a short while if the phone locks. A draft is kept per agent, across launches. Swipe down on the thread or tap it to put the keyboard away. Tapping a notification opens the sending agent's Chat.

### Agents

Agents lists peers by circle, the orchestrator pinned on top, the rest by activity: working, then waiting for input, online, busy, offline. Each row shows the agent's monogram with its state on the corner, one line of what it is doing, and a muted line with its state, the machine it runs on when you have more than one, and its runtime by name (**Working · studio · Claude Code**), or **Needs you** when it has an open question for you. Once a live Claude Code or Codex agent has edited files this session, the line ends with what it changed, **+120 −34**, from the daemon's [`GET /peers/changes`](../../reference/http-api.md#lines-each-agent-changed). The count comes from the agent's edit tools (its subagents' included), not git, so changes made through a shell command don't count. Runtimes read by name wherever the app shows one (About, the spawn sheet's picker, Settings → Machines): Claude Code, Codex, OpenCode, Pi, Antigravity; one the app does not know shows as the daemon names it. Tap one for its work, its **Expanded** view: each prompt it was given (who sent it and the start of it, your own as **You**, with **typed in terminal** when you typed it there; tap for all of it), then what it did, under a header counting its tool calls and the subagents they started (**6 tools · 1 subagent**, as Chat's turn line counts), tool call by tool call, each by its name in words beside a spanner, with a spinner while it runs, a check when done, or a cross and the first line of its error when it failed, and how long it took; a running call counts its time up live. A built-in tool's spanner is plain; an MCP tool's is tinted by its server, which is named beside it (**Notify peer** `repowire`), never the raw `mcp__server__tool`. Names and colours follow the [shared rules](../../reference/server-colours.md), so a server has the same colour here and on the dashboard. Tap a call to see what it did, read from the agent's transcript when you open it ([`GET /peers/{id}/tool-calls/{call_id}`](../../reference/http-api.md#one-tool-call-read-whole)): an edit as a coloured diff for each file it changed, with lines added and removed; a command with its output and exit status (**Exit 0** green, a failure red, **Running** while it runs); a search with its pattern and each hit's file and line; any other tool's result text. A failed call shows its whole error. **Input** shows what the call was given. Code reads as a terminal shows it: paths, commands, output and diff lines are never hyphenated, diff and output lines keep each line whole and scroll sideways in their block (at the accessibility text sizes they wrap instead, breaking between characters), and a path breaks only after a `/`; when one of its parts is wider than the line, the whole path is one line that scrolls sideways, so the file name is never cut. A faint fade at a block's right edge marks more to scroll. At the accessibility text sizes the sheet opens full height. A part the daemon cut to its limit says so. For a call whose result isn't recorded where Repowire can read it (an older daemon, or an OpenCode or Pi agent), the sheet shows its input and error. A call that started a subagent shows the subagent's role and task, and opens to its own calls and its answer; one still running starts open. A long run folds its earlier calls. The view follows the agent live: each of its chat turns reads the timeline again (`GET /peers/{id}/timeline`, the tree the daemon groups, see the [HTTP API](../../reference/http-api.md#tool-calls-in-a-transcript-turn)), including the calls of a turn still running. It opens on the newest 100 items; **Load older** at the top adds the 100 before them, and the row you are on stays where it is. A re-read asks for as many items as are loaded, up to 500, so older work you paged in stays as new work arrives. The composer at the bottom is Chat's: it sends to this agent, with attachments, and your send lands as its next prompt. As in Chat, while the agent has a question that takes a written answer, what you send answers its newest one; dismiss the **Replying to** chip to send a new message instead. Above the composer, under **Needs you**, is each choice or approval the agent is waiting on, as the same card Chat shows, answered by its chips (**Deny** on an approval); it leaves once answered. A card's chips always show: its text gives way at three lines, and a tap on it reads it all. At the accessibility text sizes the strip takes at most a third of the screen, its text stops growing at the first of those sizes, and a long card body scrolls inside it, so the work keeps room. A question with options is a choice, so the composer does not reply to it unless you tap its **Reply**. Choice questions and approvals are answered in Chat. The work stays at its newest item while you type, as Chat does. **About** shows where it runs (machine, folder, circle, runtime, model, address), and **Simplified** opens its Chat. A circle named by a tmux session number reads **Session 1**, and one that never leaves its machine is marked **local only**.

With more than one machine on a relay that names your home machine (see `rfcs/machines.md`), Agents lists every online machine's agents from one read of home (`GET /peers?machines=all`), each row naming its machine. Sends to an agent on another machine go to the address the daemon gives for it (`peer_id@machine`); an agent there with no recorded name shows as **an agent on <machine>**. If home is offline, the banner says so.

**New agent** (the **+** in Agents, shown when a machine allows spawning) starts an agent: pick a machine, one of its runtimes (and a profile, if it has any), a folder it allows, and a circle. That machine's own `POST /spawn` does it, through the relay with `X-Repowire-Machine`.

Agents go by the friendly name the daemon gives them (`label`), the same on the web, Telegram and Slack.

The app rides through a short drop in the connection, such as a relay restart. It reconnects on its own and the open thread catches up, without repeating or losing messages; only a drop longer than about five seconds shows a quiet **Reconnecting…** line. Coming back to the app after a while reconnects and refreshes the same way. A message you send appears at once marked **Sending…**, and is retried for about 15 seconds while the relay or the daemon is away; the idempotency key keeps a retry from arriving twice. If it still cannot get through, it says **Not sent** with **Try again** and **Discard**.

The app requires iOS 26.

## Install

The app is not on the App Store yet. Build it onto your iPhone from Xcode: see [Install on your iPhone](../../contributing/ios-app.md#install-on-your-iphone).

## Setup

1. Enable the relay on the machine running your agents:

    ```bash
    repowire setup --relay
    ```

2. Pair the phone. Run this on the same machine:

    ```bash
    repowire advanced relay pair
    ```

    In the app, tap **Pair with your computer** and scan the QR code it shows, or type its code (`XXXXX-XXXXX`; case, dashes and spaces don't matter). The computer then shows where the claim came from and asks you to approve the phone. Once you approve, the relay mints a key for this phone alone. The app checks it against the relay, then saves it to the Keychain. The code works once and ends after 5 minutes. To type the code, enter the relay host first; a scanned code names its relay.
3. Or paste the key: copy `relay.api_key` from `~/.repowire/config.yaml`, enter the relay host in the app (`relay.repowire.io` for the hosted relay), and paste it. The app checks it the same way.

An app that offers **Pair with your computer** can pair without the key instead. Run `repowire advanced relay pair` on the computer, scan the code it shows (or type it), then approve the phone in the terminal. The phone gets a key of its own, which survives `rotate-key` and which `repowire advanced relay devices revoke` signs out ([CLI](../../reference/cli.md#advanced-relay)).

To receive notifications, open **Settings (the gear in Chat or Agents) → Turn on notifications**. The app asks for permission there, not at launch. Once permitted, it re-registers its device token on every launch, which keeps the relay's record of whose phone it is current.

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

## Crash reports

If the app crashes, iOS hands its MetricKit crash report to the app on the next launch. Once connected, the app sends it to the orchestrator as a notification beginning `[crash report]`, with the build, the exception and the signal, and Apple's JSON attached (saved under `~/.repowire/attachments/`). Symbolicate the call stack with that build's dSYM. A report that cannot be sent stays on the phone until the next connect. No third-party SDK is involved.

## Replacing the key

After you [rotate the relay key](../../troubleshooting/relay-keys.md), the phone needs the new one. **Settings → Replace key** takes it: paste `relay.api_key` from `~/.repowire/config.yaml`. The app checks it with the same relay first, then replaces the old key in the Keychain. The relay stays, and so do your conversations and notifications, since the app registers for push again with the new key. If the relay stops accepting the key the app holds, a banner says so ("It may have been rotated") and offers **Enter a new key**, which opens the same sheet. A key the relay refuses there is not saved, and the old one stays.

## Disconnecting

**Settings → Disconnect** removes the key from the device. A paired phone first revokes its own key on the relay, which also unbinds its push token; `repowire advanced relay devices` lists paired phones, and revokes one from the computer. The daemon and agents keep running. The device's push token stays registered until APNs reports it invalid, which removes it automatically. To remove it sooner:

```bash
curl -s http://127.0.0.1:8377/push/devices
curl -s -X DELETE http://127.0.0.1:8377/push/devices/<token>
```

## Related

- [Relay access](relay-access.md)
- [Dashboard](dashboard.md)

