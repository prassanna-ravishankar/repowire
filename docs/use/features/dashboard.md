# Dashboard

## What it is

The dashboard is a browser control surface served by the daemon at `http://localhost:8377/dashboard` or remotely through `https://repowire.io/dashboard`. It is an HTTP and server-sent-events client of the daemon, not a mesh peer: it reads and acts through the same routes agents and bots use, and is a surface of the human inbox over its event stream (`/events/stream?surface=dashboard`).

## When to use it

Use the dashboard to talk with your agents and watch their work on a wide screen. It is the iOS app's layout on a wide screen.

Use Telegram or Slack when you primarily want phone or team-chat access. Use CLI/MCP when you need scriptable commands.

## Setup

Start the daemon:

```bash
repowire daemon run
```

Open:

```text
http://localhost:8377/dashboard
```

For remote access without inbound ports, enable [Relay access](relay-access.md) and open `https://repowire.io/dashboard`.

## Layout

The dashboard has two places: **Chat** and **Agents**. It opens on Chat. A dot at the right of the top bar shows the connection to the daemon (hover for its state). On a phone the places are tabs at the bottom.

- **Chat**: one agent at a time, the orchestrator by default. Its badge is the number of open asks waiting on you across every agent, the same count as the app's badge.
- **Agents**: every agent, and each agent's work. Its header holds **Machines** (when there is more than one), **Settings** (configuration, theme, integrations) and a **⋯** menu with **Spawn an agent** and **Broadcast to the mesh**.

Everything else is in **Cmd-K**. Jobs, recall, files and share links keep their daemon routes and CLI/MCP tools, but have no place in the dashboard for now.

Agents are named by their label, the name the daemon gives for people to read ("Orchestrator", "Repowire 3"), in lists, titles and item headers, as the app does. An agent on another machine reads "Bob on desk". Without a label the dashboard shows the display name as the daemon gives it (`bob@desk` for one on another machine), and with no name at all, "an agent" or "an agent on desk".

## Chat

Chat opens on the orchestrator (else the first agent in the Agents list's order) once agents and conversations are read, and stays on it until you switch: counts that change never move Chat to another agent.

Chat is your conversation with one agent, read from the daemon's [conversation projection](../../reference/http-api.md) at the Direct zoom (`GET /conversation?peer=<id>&zoom=direct`): your asks, answers and messages with that agent, and its asks, approvals and notes to you. The agent's turns and tool calls are in its work, not here. Chat is an agent's **Simplified** view; **Expanded** in the header switches to its work, and **Simplified** there comes back.

- **The switcher** (the agent's name in the header) lists every agent you have a conversation with and every live agent, each with its open asks and unread count as bare badges, as on the app. Agents that need you come first, then those with unread items, then the orchestrator, then the rest in the Agents list's order. Type to filter; the arrow keys and Enter pick one.
- **N need you elsewhere** beside the name counts the open asks waiting on you from the other agents. When none do, **N unread elsewhere** counts their unread items.
- **Questions and approvals are answered in place.** An agent's open question (marked **question**, or **approval**) is a card marked **Needs you** with its quick answers as chips: an approval offers **Deny** and its options, a choice its options, and any other question **Done**, which closes it with an empty reply, without words. Deny goes through `POST /answer`; the other chips through `POST /inbox/{id}/reply`. An answer that fails reads "Couldn't send your answer. Try again." under the card, as on the app; the daemon's reason goes to the browser console. A choice or approval is answered only by its chips. An open ask older than the loaded page is read whole (`GET /conversation?around=<id>`) and shown above the composer under **Earlier question** (or **N earlier questions**), answerable there; it leaves once the page holds it or it closes.
- **Sending a message** clears the composer immediately. The outgoing bubble shows upload progress or **Sending…** while you type your next draft. Pending and failed sends stay with the original agent as you switch conversations or views in this tab. Reloading the page clears them. A failed send offers **Retry** with the same message, attachments and reply target. If delivery is uncertain, check the conversation before sending again.
- **The composer** reads **Message <name>**. While the agent has an open ask that takes a written answer, it reads **Reply to <name>** and **Replying to** shows the question your next message answers (`POST /inbox/{id}/reply`); dismiss it to send a new message instead. **Reply** on a message (shown on hover or focus) answers that message. Other sends go through `POST /conversation` with `surface: "dashboard"` and an idempotency key, so a retry after a dropped connection sends once. Attach files with the paperclip, or paste or drop them (up to 10 files of 10 MB each).
- Answers fold under their ask (a Deny reads **Denied**). An item the agent or the daemon closed is labelled (withdrawn, expired, closed, lost). Your own messages say where they stand, quietly under each one: **sent**, then **read** once the agent has it (hover for when), or **not delivered**. An ask you sent to an agent on another machine reads **waiting for a reply**, **answered**, **declined** and so on.
- A run of plain messages from the same sender within five minutes shares one header. An unread message carries an accent bar until it is read.
- **The agent's turn, in one line.** Under the last message an agent sent in a turn, one muted line says what the turn did: "Worked 3m · 6 tools · 1 subagent · 14:32" (the time in your locale's format, with the date when not today), or "Working 1m · 3 tools" while it runs, counting up. It takes the place of that message's time. Under a finished turn that changed, tested or opened something, a quiet card says what it did, in the iOS app's words: **+120 −34 in 5 files** for the lines its edits changed (its subagents' included); **Tests passed:**, **Tests failed:** or, when the run's result isn't the command's own (as with `go test | tail`), **Tests ran:**, then its last test command, which wraps only at its spaces; and a **Pull request #1072** link that opens the PR the turn created, in a new tab. The card only reads; it comes from the turn's own tool calls ([`turn.result`](../../reference/http-api.md)), not git. Click the turn line to open the agent's work (**Expanded**) at that turn, marked for a moment (`GET /peers/{id}/timeline?around=<session_id>:<turn_id>`); a turn older than the newest 500 items opens at the newest. The daemon reads it from the agent's transcript, which Claude Code and Codex agents have; OpenCode and Pi agents, and agents on another machine, show their messages' times as before.

Every message body renders as on the app: GitHub-flavoured markdown with line breaks kept as written. An image shows as a link to it and is never loaded, raw HTML shows as its text, and only `http`, `https` and `mailto` links open. A body the daemon cut (`text_cut`) has **Show all**.

When the agent is offline, a line under the header says messages wait until it is back.

### Staying at the newest message

A thread opens at its newest item and follows new ones while you are at the end. Rows that grow after they first show keep you at the end. Scroll up and the thread stays where you are; new items that arrive meanwhile are counted on a **N new** button at the bottom, which takes you back to the end and follows again. Your own messages are never counted: sending one takes you to the end. **Load older** keeps the row you were reading where it was, and older items are not counted. The same holds in an agent's work.

### Counts and read state

The counts are the daemon's, from `GET /conversations`, as on the app: open asks are `open_asks_count` and unread is `unread_count` per agent, with the totals from the every-agent row (`peer: "*"`). An item is marked read on every surface once at least half of it (or, for one taller than the window, most of the window) has been on screen while the tab is in front (`POST /inbox/{id}/read`, per item). The counts are read again on inbox and conversation events, and after the dashboard reconnects to the daemon, so reads and answers made on Telegram, Slack, the app or the CLI show up here. A read that fails is read again until it lands: after a short backoff (2s, doubling, at most 30s), and at once when the browser is back online or the tab comes to the front.

## Agents

The **Agents** list matches the app's. The orchestrator is pinned on top, then one section per circle (a bare-number circle reads "Session N"; with only one circle the section reads "All agents" and does not collapse). Within a section, agents that are working come first, then those awaiting input, online, busy and offline.

Until the daemon first answers, the list reads **reading agents**, not "no agents yet". A read that fails (the relay refusing a burst, a machine timing out) keeps the agents already shown. A status event (an agent going busy, idle, online or offline) is applied to its row from the event, without reading the list again. A change in who is listed (an agent joining, renamed, removed or updated), or a status event for an agent not listed yet, reads the list once the burst settles, one read at a time. The iOS app follows the same rule.

When the list spans more than one machine, an agent on another machine says where by its own name ("Bob on desk", `bob@desk`) and this machine's agents add nothing; **By circle** / **By machine** above the list regroups the sections by machine; the choice is remembered in this browser. A circle is the team and a machine is where an agent runs (see `rfcs/machines.md`). With one machine the list looks as above. Machines are named by their ids from `GET /machines`: home's agents by the machine answering, the others by the machine they were read from. A row's host name is never shown, and without `GET /machines` no machine is named.

A section that names a reserved circle (a bare-number tmux session, `default` and the other reserved names) carries a **local only** badge: its agents don't share that circle with your other machines. Name the tmux session to share it. The badge comes from each agent's `circle_shared`; a daemon that does not send it shows no badge.

The **Machines** button in the Agents header (and **Go to machines** in the command palette) opens the owner's online machines, from `GET /machines`, home first. Each shows its id, whether it is home and whether it is the machine you are on, its kind, version and schema, the backends it can spawn and its capabilities, and since when it is connected. Home holds your inbox, and agents on every machine reach you there. It never moves by itself: **Make home…** on another machine asks first, then moves it (`PUT /machines/home`). A machine without an inbox can't be home. When the relay is configured but not answering, the page lists this machine alone and says "The relay isn't answering, so only this machine is listed.", with the relay's error under **Details**. A daemon without `GET /machines` shows no Machines button.

Through the relay, the Agents list also shows the agents on your other online machines: each machine's `/peers`, read through the tunnel with the `X-Repowire-Machine` header (the event stream uses `?machine=`, since EventSource can't send a header), with every peers read. An agent is on another machine because its row was read from that machine, never because of the host name in its row's `machine` (every row names its host, and a container names its own). Nothing polls them, so another machine's agent's status can lag until the next read. Opening one shows its usual agent view:
- **Read on its machine:** its work (the timeline). While its view is open, its turns stream live from that machine's event stream (`/events/stream?machine=`).
- **On home:** what you send and your inbox. A send goes to the address the agent's daemon gives: the `/peers` row's `address`, else the record's `remote.address` (`peer_id@machine`, so agents sharing a name stay distinct). The dashboard never builds one. When an agent on another machine has none (its machine runs a Repowire from before addresses), the send doesn't go, and the composer says "Can't send to @name: its machine didn't say where. Update Repowire there." Every sender and party is named by one rule, as on the app: a loaded agent's name, else the name its record carries, else "an agent on <machine>" for an agent on another machine with no recorded name (the daemon leaves the name empty), never an id. That holds for the Chat header, switcher, composer and messages, the Agents list, an agent's work and the no-address sentence. Home's records carry such an agent in parts (`remote`, `from_remote`, `to_remote`: machine, peer_id and address) beside an opaque id. The dashboard matches on those parts, so its asks to you show in its thread and on its row, and take the composer's answer. A send that fails shows the daemon's own words, for example "Unknown peer: x on desk"; a send to an agent that is offline is held until it is back, as locally.
- **Not offered from here:** what acts on its own machine (restart, unregister).
- **Machine gone:** if that machine goes offline, its rows drop at the next read, and its views say "<machine> is offline".

If home is offline, a banner says so in the same sentence every surface uses, with when it was last seen, and nothing more; the Machines page shows what is online. Chat adds nothing under it: the relay's own detail (for agents and logs) is not shown, and any other failed read still shows the daemon's words. Their agents still load. If a machine is still online but its agents can't be read (an auth, server or network error), its agents stay as last read and a notice names the machine. A machine that goes offline takes its agents off the list.

Each row shows:
- the agent's initials, with a pulsing dot while it works, **?** when it needs you, and a green dot when it is online;
- its name, status line (what it is doing and its description, else when it was last seen) and runtime, by name ("Claude Code", "Codex", "OpenCode", "Pi"; another runtime's id as the daemon sends it), as muted text, as the iOS app shows it;
- once a live Claude Code or Codex agent has edited files this session, what it changed at the end of its status line, **+120 −34** (only the numbers tinted; the pair wraps as one), from the daemon's [`GET /peers/changes`](../../reference/http-api.md#lines-each-agent-changed), read after each read of the agents, each machine's from that machine. It counts the agent's edit tools (its subagents' included), not git, so a shell command's changes don't count. A machine that can't answer keeps what it said last;
- its open asks (**N needs you**) and unread count, the same numbers as the Chat switcher.

Search filters by name, description, circle and machine. `j`/`k` or the arrow keys move between rows.

### An agent's work

Opening an agent shows its work as a tree, newest at the bottom, read from `GET /peers/{id}/timeline` and read again on its `chat_turn` and `chat_turn_delta` events. Claude Code streams a delta per text or tool block, so these reads are throttled: at most about one a second per agent, and always one after the last event, so the tree ends on the turn's final state:

- **Turns.** A message to the agent shows who sent it (you, another agent, or the system). Each of the agent's turns lists its tool calls, with a header counting its own tool calls and the subagents they started ("6 tools · 1 subagent", the same as Chat's turn line; a subagent's calls are counted inside it), running and failed ones, and how long the turn ran (seconds under a minute, then "3m", "1h 02m"; each call keeps its precise time). A long turn shows its first and last calls and folds the middle.
- **Tool calls.** Each call shows its state (running, done or failed), its tool in words with a spanner (an MCP tool shows its server beside it, and its spanner takes the server's colour, the same on the app; see [Tool names and colours](../../reference/server-colours.md)), what it acted on (the command, file, pattern or description from its input), how long it ran (still counting while it runs), and the first line of its error when it failed.
- **Subagents.** A call that started a subagent (Claude's Agent tool, Codex's spawn_agent) carries it beneath: its type and task, its state, its own tool calls and its reply. A running subagent is open; a finished one folds to its line.
- The agent's reply ends the turn.
- **Older work.** The tree opens on the newest 100 items. **Load older** above them reads the 100 before (`before`/`next_before` on the timeline), keeps the row you were reading in place, and stays loaded while new work arrives.

Opening an agent from the Agents list shows this, its **Expanded** view. The header shows the agent's status, runtime (by name, as in the list) and folder, and the **Simplified** | **Expanded** switch: **Simplified** (or `m`) opens it in Chat. For an agent on this machine it also has **Restart** (`POST /peers/{id}/restart`, with its progress) and **Unregister** (`DELETE /peers/{id}`). Esc goes back to the list.

Under the work is Chat's composer, sending to this agent: the same **Message <name>**, attachments and send as in Chat. While the agent has an open ask that takes a written answer, it reads **Reply to <name>** and your message answers it, as in Chat; dismiss **Replying to** to send a new message instead. It reads only the agent's open asks (`GET /conversation?peer=<id>&zoom=direct&limit=1`, each card by `around=<id>`), again on each conversation event and after you send or answer. A choice or approval waiting on you shows above the composer under **Needs you**, as the same card Chat shows, answered by its chips there (Deny on an approval); it leaves once answered. It does not take the keys when the view opens, so `m` and Esc still work; `/` focuses it.

See [Tool calls in a transcript turn](../../reference/http-api.md#tool-calls-in-a-transcript-turn) for the shape.

**Broadcast** (in the Agents **⋯** menu) sends one message to every online agent in every circle. It is mesh-wide, so it is not part of a peer's composer: the dialog lists the agents on this machine it will reach and asks for that count before sending. Agents on your other machines in a shared cross-machine circle are reached too; the dialog says so, and the result names them (sent, queued, failed, or unconfirmed) beside the local ones the daemon reached. It uses `POST /broadcast` from the dashboard.

## Keyboard

| Key | Action |
| --- | --- |
| `c` | Chat |
| `a` | Agents |
| `t` | Switch agent (in Chat) |
| Cmd-. (Mac) / Ctrl-. | Switch agent, from anywhere, the composer included |
| `/` | Write (focus the composer, in Chat or under an agent's work) |
| Esc | In the composer: clear the reply target, then leave the composer |
| `m` | In an agent's work: message it in Chat |
| `j` / `k` | Move in the Agents list |
| Cmd-K / Ctrl-K | Command palette |

One-key shortcuts work outside text fields. Cmd-K (Ctrl-K elsewhere; on macOS Ctrl-K stays the text fields' delete-to-end-of-line) opens the command palette from anywhere but another open dialog. It lists the places, switch agent, machines, settings, spawn, broadcast and refresh, and for each agent **Talk to** and its work. Type any words to filter; use the arrow keys and Enter to run one, and Escape to close.

## Commands and API

The dashboard uses daemon HTTP and SSE routes directly:

- `GET /peers` and the event stream for the Agents list. The dashboard opens `GET /events/stream?surface=dashboard`, which makes it a live inbox surface.
- `GET /conversations` for the switcher and counts, `GET /conversation` and `POST /conversation` (with `surface: "dashboard"`) for Chat. It rereads on the `conversation_item` and `activity_item` events.
- `POST /inbox/{id}/read` and `POST /inbox/{id}/reply` (with `surface: "dashboard"`), and `POST /answer` for Deny.
- `GET /peers/{id}/timeline` for an agent's work.
- `POST /attachments` for uploads.

Dashboard spawn and backend controls use the same allowed paths, backend commands, and profile configuration as CLI and MCP surfaces.

With more than one machine that can spawn (or only another machine), **Spawn an agent** asks for the machine first. A machine can spawn when `GET /machines` says so (`capabilities.spawn`). A machine that reports no capabilities at all (a daemon from before them) is offered too, and its own `GET /spawn/config` decides: if spawn is off there, the sheet says "Spawn is disabled on <machine>." with the config to set. That sentence always names the machine, the one requests land on included ("this machine" when the dashboard doesn't know its id). The rest of the sheet is that machine's: its backends, profiles and allowed paths come from its `GET /spawn/config`, read through the relay with the `X-Repowire-Machine` header. The spawn itself is that machine's `POST /spawn`. Only the relay acts on that header: a dashboard talking to a daemon directly first asks who answers there, and when it is not the chosen machine, it says it can only spawn on its own and doesn't spawn. The circle is prefilled with the machine's `default_circle`: its live orchestrator's circle, else the circle most of its live agents share. When the machine suggests none, the sheet asks, and won't spawn without a circle. A daemon from before `default_circle` gets no circle named: the field is left empty, and an empty field sends none, so that daemon applies its own default. Unlinked panes are listed only for the machine you are on. Another machine's agents don't stream to the dashboard, so it reads them again just after the spawn and 2 seconds later, by when the new agent has usually registered.

## Limits

- The dashboard does not poll. It streams daemon events and receives chat turns from runtime hooks or plugin bridges.
- An agent's work comes from the backend's local history: Claude Code and Codex. OpenCode and Pi expose realtime events but no supported local history source.
- The dashboard already sees turns automatically, so agents rarely need to explicitly notify `dashboard`.

## Troubleshooting

- Dashboard cannot connect: check [Daemon unreachable](../../troubleshooting/daemon.md).
- Expected peers are missing: run `repowire peers list` and compare the daemon view.
- An agent's work is empty or degraded: confirm the backend supports persisted local history and hooks are firing.
- Remote dashboard is offline: check [Relay key rotation](../../troubleshooting/relay-keys.md) and [Relay access](relay-access.md).

## See also

- [Control surfaces](../../concepts/control-surfaces.md)
- [Attachments](attachments.md)
- [Spawning](spawning.md)
- [Relay access](relay-access.md)
- [HTTP API](../../reference/http-api.md)
