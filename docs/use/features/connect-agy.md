# Antigravity (agy)

!!! warning "Experimental"
    agy support is new. Its behavior may change between patch releases.

Repowire runs agy itself, over the Agent Client Protocol (ACP). **An agy peer has no tmux pane for delivery.** The daemon starts `agy acp` as its own child process, and every message, permission request and turn travels over that process's stdio. tmux plays no part: not for delivery, and not for placement.

## Enable it

1. Install agy and sign in once in a terminal. The daemon never starts a sign-in. A spawn that needs one fails with `sign_in_required` (HTTP 409); sign in, then spawn again.
2. Run `repowire setup`. When agy is on your PATH and `daemon.spawn.commands` has no `antigravity` entry, setup writes the default:

    ```yaml
    daemon:
      spawn:
        allowed_paths:
          - ~/projects
        commands:
          antigravity: agy --dangerously-skip-permissions
    ```

    Repowire inserts `acp` after the program, so this runs `agy acp --dangerously-skip-permissions`. Profile args are appended the same way.

    **Bypass is the default**, as it is for Claude Code (`--dangerously-skip-permissions`) and Codex (`--dangerously-bypass-approvals-and-sandbox`): agy approves every tool call itself and sends Repowire no permission requests. For a stricter peer, set the command to plain `agy`: every tool call agy wants to make then becomes a question for the human (see Permissions below). A command you configure is used exactly as written, and setup never replaces it; a plain `agy` stays plain.

3. Spawn it like any backend: the MCP `spawn` tool, the dashboard, or `POST /spawn` with `"backend": "antigravity"`. The opening message is its first prompt: queued in its inbox (`seed_state` `queued`).

## How it works

- **Spawn.** The daemon starts `agy acp` in the project directory, then opens a session whose MCP server is `repowire mcp` with `REPOWIRE_BACKEND=antigravity`. It registers the peer at once, so the spawn answers `registered` rather than waiting for a hook. The allowed paths, circle and spawn environment apply as for any spawn.
- **Identity.** The daemon issues the peer's birth certificate, bound to the agy process id. The MCP shim is a child of that process and finds the certificate by its parent pid. At the start of a turn, the daemon issues a fresh certificate once the current one is past half its 24-hour life.
- **Delivery.** The peer's inbox is the daemon's durable delivery queue, one order for everything: messages sent while it runs and while it was down alike. A message is accepted once it is stored there: its receipt is `queued` ("queued in the agent's inbox"), the send reports `delivery_state` `queued`, not `delivered` (an ask answers `deferred`, and an `ask_many` child `delivered: false, deferred: true`), and its trace shows `acp_queued`. It runs as a prompt when the turns before it end, and never interrupts a turn. It leaves the inbox only into the agent: the daemon marks it taken, writes its prompt, and only then removes it, traces `thread_input_accepted` (when it counts as delivered) and marks its message read. A prompt that cannot be written gives the message back in its place and stops that agy process, so it never retries a broken pipe. The peer ends as if its agent had exited (`acp_transport_broken`, traced on that message); its messages stay queued until they expire, each one traced, so a sender sees it. Resuming a broken peer is not built yet ([#1449](https://github.com/prassanna-ravishankar/repowire/issues/1449)). Only one start or restart of a peer runs at a time; another answers `busy`. A message is recorded as a chat turn only once its prompt is written. A message taken by a process that ended before writing it also runs first in the next one. One whose prompt was written but whose removal never landed is dropped as a repeat by the daemon's delivery ledger, as the ws-hook and the Codex bridge drop theirs; the ledger lives with the daemon, so only a daemon that dies in the instant between the write and the removal can run that message twice. The worker is the inbox's only reader: `GET /deliveries/pending` returns nothing for an agy peer. Before each take the daemon checks that the peer can still take input; if it cannot, its waiting messages are dropped and journaled (`peer_not_addressable`), as for any peer. An ask that was answered, withdrawn or moved while it waited is dropped when its turn comes, never raised. A message that outlives `daemon.delivery_queue_ttl_seconds` while it waits is reported `expired`, as any queued delivery is. The inbox holds `daemon.delivery_queue_max_per_peer` messages (100 by default), whether or not the agent is running; past that, a delivery is refused with "the agent's inbox is full" and the sender is told (`POST /notify` answers `429`, `inbox_full`: retry later). Nothing already accepted is dropped to make room. In pull mode the prompt is the nudge, and the message stays unread until the agent reads it.
- **Status and chat.** The peer is busy while a prompt runs and online when it ends. The prompt and the reply, with the names of the tools it called, appear on the dashboard as chat turns.
- **History.** agy keeps its history to itself, so the daemon writes a transcript per session: `acp/<session id>.jsonl` beside the daemon's config (`~/.repowire/acp/` by default), mode 0600. It records each prompt with the delivered message's `message_id`, and every update agy sends: its text, and each tool call with its id, kind, status, input, output and diffs. The peer's session binding points at it (`runtime_source_uri` `acp-jsonl:///<file>`), and it is read like Claude Code's and Codex's own transcripts. So the timeline has older pages and search, `/peers/{name}/tool-calls/{id}` shows a call's diff, command output or result, each prompt's sender is verified against its message, and the peer's edits count in `GET /peers/changes`. A session taken back after a restart appends to the same file. A transcript is kept while its session can still be taken back; once the peer is killed or its session is lost, it is deleted after `retention.content_days` (7 by default) from its last write, in the daemon's retention sweep.
- **Permissions.** With a plain `agy` command (no `--dangerously-skip-permissions`), agy asks before every tool call, including Repowire's own tools. Each request becomes a blocking `tool_permission` question for the human (dashboard, Telegram or Slack). The question says what the call does: the verb for agy's tool kind, then the absolute path or the command, for example `Read /path/to/note.txt?`, `Edit /path/to/main.go?` or `Run: go test ./...?`. agy's own title (a path relative to its working directory, with no verb) is used only when neither is there. It is shaped like a Claude Code approval: **Allow once** first (an Allow from a lock-screen notification takes the first option), then **Allow for this session**. Both allow the call once on agy's side; agy's own "always" options are never offered or sent. The session choice also records an approval grant for that exact action, so the same request later in the session is allowed without asking; a grant to read a file never allows editing it, and a grant for one command never allows another. Only the human can grant a session; from anyone else it allows once. Grants are listed and revoked through `/peers/{name}/approval-grants`. A denial, or no answer within 45 seconds, sends agy its reject-once option. A request with nothing to allow is refused without asking. If agy cancels the turn, the question is withdrawn.
- **Open asks.** A turn that ends with asks still open gets one reminder prompt, as Claude's Stop hook gives, once the inbox has nothing waiting.

## Lifecycle

- **Kill** stops the process group: SIGTERM, then SIGKILL after 5 seconds. A kill or `DELETE /peers/{name}` that lands while the peer is starting, restarting or being marked exited answers 409 `busy` with `retry_after_seconds`, and leaves the peer alone; a start gives up within 60 seconds, so busy never lasts. A close that finished before a start held its new peer stands: that start is not published. A close archives the peer's conversation before it removes the peer; if that write fails, the close answers 500 `kill_failed` and the peer stays registered (offline, its agy stopped), so the close can be retried. Closing a peer of another backend never touches agy conversations. A spawn the daemon's shutdown refuses is not brought back by the next start.
- **An agy process that exits on its own** takes the peer offline (`acp_exited`). It is not taken back at the next daemon start; spawn it again.
- **Stopping the daemon** stops every agy peer and takes it offline. If the daemon dies without stopping, agy exits too, because its stdin closes. Either way, when the daemon starts again it takes each one back: a new `agy acp` with the command the peer ran, `session/load` of its session, and the same peer_id. The conversation goes on, and its inbox goes on where it stopped: a message still waiting when it stopped keeps its place, ahead of those sent while it was down. The daemon first re-checks the peer against today's spawn config: `daemon.spawn.commands.antigravity` (with the peer's profile, if it had one) must still resolve to exactly the command it ran, and its path must still be allowed and exist. A peer started under another command, say the bypass default before you configured plain `agy`, is never run again with the older command: it is marked lost (`spawn_command_changed`). One it refuses, or whose session agy no longer has, is marked lost and journaled as `acp_adopt_failed`. A peer that needs a sign-in waits for the next start. Each one taken back is journaled as `acp_peer_adopted`.
- **Restart** (`repowire peers restart`) ends the agy process and loads the same session in a new one, under the same peer_id, with the command it ran. If that is no longer today's configured command, restart refuses (`spawn_command_changed`) before stopping anything. It finishes before it answers. A restart's message joins the inbox behind what is already waiting. To run a peer under a different command, kill it and spawn it again.
- **The record** of what to take back is the peer's session binding: `active` while it runs and after the daemon stops, `archived` once killed or deleted (also when agy had already exited), `lost` when agy exited on its own or the session could not come back. A late exit never makes an archived binding lost again, and never changes a binding another peer has since adopted.

## Adopt a conversation

A conversation you started in agy itself (its terminal or app) can become a mesh peer: spawn with its id, in its directory. Outside tmux, `--circle` is required; inside, it defaults to the tmux session's circle.

```bash
SESSION='your agy session id'
repowire spawn ~/work/app --backend antigravity --circle default --session "$SESSION"
```

The same is `session_id` on `POST /spawn` and on the MCP `spawn` tool. The daemon starts `agy acp`, checks the id against agy's own `session/list` before loading anything, and loads the conversation under a new peer_id. A conversation whose peer was lost (agy exited on its own) can be adopted again: it takes that peer_id back, in that peer's circle and role, and takes back its inbox, so mail queued for the peer while it was away comes first, in order. An opening message given with the adopt follows that mail (`seed_state: queued`). The lost peer is taken back under the directory it recorded, even when PATH spells that directory differently. A conversation whose peer was closed by kill or `DELETE /peers/{name}` (its binding `archived`, also when agy had already exited) is adopted as a new peer, in the same circle; the closed peer_id never comes back. The conversation's binding alone decides who the peer is. A peer comes back by its id only when the daemon itself recorded it as lost (agy exited) and no close of it is on record; it comes back in its own role. Any other conversation gets a new peer_id: one no binding names, a closed peer's, or a lost one from before this release, whose history (exited, or closed by an older daemon) cannot be told. A new peer_id never takes the id or mail of another peer that ran in the same directory; mail left queued for an old id expires. A conversation a spawn has just created is that spawn's: an adopt of it meanwhile answers 409 `session_owned`. The peer then knows what was said before; its transcript starts at the adopt. The adopted peer restarts, stops and comes back after a daemon restart like any agy peer.

It is refused, and nothing is started or registered, when:

- agy does not list the id: 404 `session_not_found`. A list agy does not finish (it repeats a page cursor, or runs past 100 pages) is an error, not a 404, since the id's absence is not established;
- the conversation's directory is not PATH (compared as directories, so a symlink or a case difference on a case-insensitive volume still matches): 422 `session_cwd_mismatch`, naming the conversation's directory to spawn with;
- a peer already runs it (whatever its binding says), or will when the daemon starts (an active binding), or another spawn is adopting it now: 409 `session_owned`, naming the peer; restart or kill that peer instead;
- the conversation belongs to another circle (its lost peer's, or its closed peer's): 409 `session_circle_mismatch`, naming that peer and the circle. A conversation's history is its circle's, so an adopt never moves it across circles;
- the conversation is a lost peer's, recorded in another directory than PATH (agy lists it somewhere else now): 409 `session_path_changed`, naming the peer and its directory. The peer could not come back under its id there, and a new one would strand the mail queued for it; a moved conversation cannot be re-adopted yet ([#1459](https://github.com/prassanna-ravishankar/repowire/issues/1459));
- the lost peer it would take back is being closed or started right now: 409 `busy`, with `retry_after_seconds`. While an adopt takes a lost peer back, a kill of that peer is `busy` in turn;
- `session_id` is given empty, or is malformed: 422 `invalid_session_id` (leave it out to start a new conversation);
- the backend is not antigravity: 422 `session_id_unsupported`.

`GET /spawn/config` lists the backends a daemon adopts for in `session_adoption`; `repowire spawn --session` checks it first, so a daemon that predates adoption is never asked to spawn a fresh conversation in its place.

Close the conversation in agy before adopting it. The daemon cannot see another agy client, so it only warns: two clients writing one conversation conflict.

## Trust

- agy over ACP does not ask whether to trust a folder, as its terminal UI does. `daemon.spawn.allowed_paths` is the gate.
- Any process agy starts (another MCP server, a tool) is also a child of the agy process and could present the peer's certificate. Claude Code and Codex peers have the same boundary.

## Verify

```bash
repowire peers list
```

After a spawn, an `antigravity` peer is listed with no pane, and the dashboard shows its first turn. If the spawn fails with `acp_start_failed`, the hint carries agy's own error.

## Related

- [Agent backends](../../concepts/agent-backends.md)
- [Transports](../../operate/transports.md#acp-transport)
- [Spawning](spawning.md)
