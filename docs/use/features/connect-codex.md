# Codex

OpenAI's Codex CLI connects through its native App Server thread API. Repowire
keeps the normal Codex TUI visible; App Server replaces tmux keystroke injection
as the message transport.

## What gets installed

| Surface | Purpose |
| --- | --- |
| `repowire-codex` user service | Runs the thread bridge, which attaches to Codex's shared App Server |
| `~/.codex/config.toml` | The Repowire MCP server, registered with `codex mcp add`, and its tool approvals |
| `~/.codex/hooks.json` | Hooks-only Codex only: `SessionStart`, `Stop` and `UserPromptSubmit` hooks |

The MCP entry points at the installed `repowire` binary:

```toml
[mcp_servers.repowire]
command = "repowire"
args = ["mcp"]

[mcp_servers.repowire.env]
REPOWIRE_BACKEND = "codex"

[mcp_servers.repowire.tools.reply]
approval_mode = "approve"

[mcp_servers.repowire.tools.forward]
approval_mode = "approve"

[mcp_servers.repowire.tools.inbox]
approval_mode = "approve"

[mcp_servers.repowire.tools.read]
approval_mode = "approve"
```

Setup pre-approves replying, forwarding and reading the peer's own mail, so a
non-interactive approval policy cannot stall a peer on its own housekeeping and
pull delivery never waits on an approval prompt.

Setup turns on Codex's shared App Server (`daemon_auto_start`) when it is off
and Codex has it, unless `~/.codex/config.toml` sets it to `false`: that is your
choice, and setup keeps it. Codex sessions already open when setup turns it on
move to the App Server when restarted. To stay on hooks, run
`codex features disable daemon_auto_start`, then `repowire setup`.

Codex without the feature (before 0.158), or with it turned off, uses the hooks
transport: each session gets its mail only at its turn end. `repowire status`
shows `transport=hooks` for it and says how to switch.

## Registration and delivery

Codex owns its App Server. Since 0.158 every Codex TUI starts a shared
background server if none is running (`daemon_auto_start`) and attaches to it,
and Codex restarts that server across its own upgrades. `repowire setup`
installs only the bridge, which attaches to the same control socket
(`$CODEX_HOME/app-server-control/app-server-control.sock`) and waits while no
server is running.

Some launches make Codex run a private embedded server instead of attaching to
the shared one: `--no-daemon`, `--profile`/`-p`, `--search`, `--oss`,
`--strict-config`, `--dangerously-bypass-hook-trust`, `--approve-for-me`,
`CODEX_EXEC_SERVER_URL` or workload-identity variables, any `-c` override other
than a boolean `features.*` toggle, and choosing "Run without daemon" at
startup. The bridge cannot see those sessions, so they never
receive mesh messages. `--model`, `-s`, `-a`, `--enable`, and `--disable` keep
the shared server. Put other settings in `~/.codex/config.toml`.

Spawn, fork, job workers, and restart refuse a Codex launch that would run
embedded, with a `codex_embedded_app_server` error that names the option. They
check the configured command plus profile args and its environment; restart also
checks the command it would relaunch, including an observed argv. The check
reads the launch line only, so it can miss settings it cannot see, such as
variables inherited from the tmux server. `repowire peers doctor` reports `CODEX_NOT_ON_APP_SERVER` for a
Codex peer the bridge did not register, for example one started by hand with
those options. `repowire setup codex` prints which transport it chose. None of
this applies on the hooks transport, where every Codex session registers through
its own hooks.

A thread registers as soon as Codex creates it, before its first user prompt.
There is no warmup prompt or `UserPromptSubmit` one-turn delay. Repowire sends an
idle thread a native `turn/start` request and steers an active thread with
`turn/steer`. App Server lifecycle notifications drive `busy` and `online`
status, including interrupt and completion boundaries. A thread resumed after
the bridge starts is discovered from its first status notification, so service
restarts do not leave its MCP calls under the fallback `mcp-http` identity.
A thread that stays connected past half its birth certificate's 24 h lifetime
has the certificate renewed at its next turn start, so long-lived threads keep
their MCP identity too.
`stop` on a thread's peer closes that `peer_id` for good. The bridge then
interrupts the thread's active turn, unsubscribes from the thread, and keeps it
off the mesh. It does not register the thread again under a new id. If someone
resumes the thread in Codex, it rejoins under a fresh `peer_id`.
Because completed-item
notifications are scoped to the App Server client that started the turn, the
bridge reads the completed turn once when the thread becomes idle; it does not
poll.

The bridge injects one identity line (the thread's mesh name and circle, how
its mail arrives, and which of it is the user's) directly into the thread's
model-visible history without starting a turn, once. Nothing else is added to
the thread: no peer list, no description reminder. The description comes from
the spawn task or the thread's own title until the agent sets one with
`describe`. Inbound peer content
keeps its `<peer-message>` provenance and ask correlation id; dashboard,
Telegram, and Slack messages remain direct human instructions. Uploaded images
are also passed as native Codex image input when they resolve to a daemon-owned
attachment file. Other attachments remain visible as text metadata.

App Server shares one MCP subprocess across threads, so Codex includes the
calling thread as `_meta.threadId` on each tool call. Repowire uses that id only
to locate the daemon-minted runtime certificate saved by the bridge, then
validates the certificate before assigning the call to the peer. The MCP shim
therefore uses the same `peer_id` as the App Server thread instead of lazily
creating a second peer. `CODEX_THREAD_ID` remains a fallback for Codex surfaces
that launch MCP per thread.

App Server threads need no Repowire hook, and setup installs none. An open
structured question is reminded once by mail after a turn that ends with it
still held, and the bridge delivers that mail with `turn/start` like any other.
The bridge reports each thread's turn state whenever it (re)connects, so a
daemon restarted mid-turn still reminds at the end of that turn.
Hooks-only Codex (no App Server, see below) keeps a Stop hook that blocks, only
to hand over the mail queued for it during the turn, reminder included: it has
no other way to receive mail. Nothing else blocks.

Tmux and rex remain useful for hosting and restarting a TUI, but neither is used
for message delivery.

Final App Server chat events include completed command, file-change, MCP, and
other supported tool-call summaries for the dashboard. Registration metadata includes
branch and git status, plus tmux diagnostics only when exactly one matching
Codex pane can be identified; ambiguous cwd matches are deliberately omitted.

The bridge is separate from the Repowire daemon, and neither owns the App
Server. `repowire daemon restart`, `restart bridge`, `stop`, and `uninstall`
never stop Codex threads. The App Server runs with the environment of the Codex
TUI that started it, so custom model providers that rely on an `env_key` work
as they do in plain Codex.

### How a Codex thread gets its circle

The first of these that applies decides:

1. The spawn hint, for a thread Repowire spawned.
2. `REPOWIRE_CODEX_CIRCLE`, in the environment of the bridge service, for a
   thread new to the mesh.
3. The tmux panes and rex blocks running Codex in the thread's working
   directory, when all of them are in one circle (the session's or the
   window's, by `daemon.circle_boundary`).
4. `default`, or the circle the daemon already stored for a known thread.

A bridge restart finds known threads again and repeats step 3 for them. A match
that includes a tmux pane replaces the stored circle. A match in rex alone
replaces it only when it is `default`, since the Codex found there may be
another thread's. The daemon checks the stored circle during registration.
An older daemon ignores the request to move a thread out of `default` and
keeps it there until you upgrade the daemon and restart the bridge.

An App Server thread does not name its pane, so step 3 finds a circle and never
binds the peer to a pane or block: Repowire does not stop one on this evidence.
Matches in different circles, a tmux and a rex one included, are ambiguous and
skip to step 4. So does a tmux or rex that is running but does not answer (the
rex scan is stopped after two seconds, or half a second later when a process it
left behind holds its output). The bridge log says why a scan was not used.

## Verifying

```bash
repowire daemon status
codex
# in another terminal, before prompting Codex:
repowire peers list
```

The Codex peer should already be listed. Its metadata reports
`transport=codex-app-server`, and its TUI remains interactive.

### Process ownership

The App Server is started by Codex from your terminal, so macOS attributes
privacy prompts for Codex's tools to the terminal, exactly as in plain Codex.
Repowire never launches it.

Releases before this change ran their own App Server as the LaunchAgent
`io.repowire.codex-app-server`. Codex did not manage or upgrade that server, so
after a Codex upgrade new TUIs reported "Background server has incompatible
feature settings". Setup now removes that LaunchAgent and runs
`codex app-server daemon start`; open Codex TUIs reconnect to the new server
with their conversations intact.

## Troubleshooting

- Codex peer never registers → run `repowire daemon status`, then inspect
  `~/.repowire/codex-bridge.log`. `codex app-server daemon version` shows
  whether Codex's shared server is running and which version it serves.
- Codex joins `default` instead of its tmux or rex circle → Codex runs in the
  same working directory in more than one circle, or in none, or tmux or rex
  did not answer (`~/.repowire/codex-bridge.log` says which). Spawn it through
  Repowire for an explicit circle.
- MCP tools return errors → check `~/.codex/config.toml` contains
  `[mcp_servers.repowire]` and that `repowire` is on the service `PATH`.
