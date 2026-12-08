# OpenCode

OpenCode integrates via a TypeScript plugin instead of shell hooks. The plugin holds a persistent WebSocket connection to the daemon for the lifetime of the session.

## What gets installed

| Path | What |
| --- | --- |
| `~/.config/opencode/plugins/repowire.ts` | Global plugin (default) |

The plugin uses the current OpenCode plugin API (`@opencode-ai/plugin`). It hooks into session lifecycle events from inside the OpenCode runtime — not via external shell hooks — and bridges them to the Repowire daemon over WebSocket. OpenCode calls the plugin's `dispose` hook on reload or shutdown so connections and pending requests are released without process-level signal handlers.

OpenCode's `session.status` event is the authoritative status source:
`busy` sends `status=busy, turn_state=working`, and `idle` sends
`status=idle, turn_state=idle`. Query timeouts also clear the plugin's local
busy flag so a failed injected prompt does not strand the peer.

## Inbound mail

Mail for the session arrives over the plugin's WebSocket and is handed to
that session as a prompt through the client OpenCode gives the plugin
(`session.promptAsync`). The client reaches OpenCode in-process, so the TUI
needs no server port, and the message runs in the session it was sent to.
The plugin confirms each message to the daemon (`delivery_ack`): when
OpenCode refuses the prompt, the sender reads "not delivered" with the reason
and the message stays unread in the session's inbox. Mail sent while the
session is busy waits in the daemon and arrives when the turn ends.

## Tools

The plugin owns no tool logic. `repowire setup` (and `repowire update`, which runs it) writes the plugin with a manifest of the agent tools this release's daemon serves (`send`, `reply`, `forward`, `wait`, `inbox`, `read`, `peers`, `spawn`, `stop`, `describe`), listed from the daemon's own tool registration, and rewrites the file whenever that differs. Each tool call is forwarded to the daemon's `/mcp` endpoint (`tools/call`) as the calling session's peer: the plugin sends `X-Repowire-Peer` with the session's `peer_id`, the nonce of its birth certificate as `X-Repowire-Identity-Proof`, and the daemon token. A certificate close to expiry is renewed before the call. The nonce is sent only in its header, never logged.

A plugin file that was not written by `repowire setup` has no manifest and offers no tools; it says so at startup.

## Why a plugin instead of hooks

OpenCode does not expose Claude-style stdout hooks. The plugin model gives the integration:

- Direct access to session state without parsing a transcript file.
- Persistent WebSocket connection (no spawn-on-each-event overhead).
- Tool-call interception in-process (used for the dashboard's tool-call detail view).

The trade-off: the plugin runs inside OpenCode's process, so a plugin crash takes the OpenCode session with it. Repowire's plugin is small and defensive on purpose.

## Verifying

```bash
repowire status
```

Open an OpenCode session, submit its first prompt, and watch `repowire peers list`. The peer registers from the first live session event. The plugin deliberately does not mark every historical session returned by `session.list()` online at startup. If the active peer does not appear, check OpenCode's plugin log for the error.

`repowire setup` installs globally in OpenCode's canonical plural `plugins` directory. It removes the old Repowire file from `~/.opencode/plugin/` after the new file is written, preventing the plugin from loading twice during migration.

Each session registers over authenticated HTTP (`POST /peers`) before its WebSocket connects, inside tmux (with its pane) or outside it, as a Claude Code session's `SessionStart` does. The registration mints the birth certificate that proves the session on `/mcp`, and a session that restarts or upgrades in place keeps its `peer_id`. The plugin reads the local daemon token from `~/.repowire/config.yaml`. Outside tmux it uses the same stable project-derived circle as Pi; inside a Repowire-spawned tmux pane, verified tmux/spawn placement remains authoritative.

## Troubleshooting

- Peer never appears → the plugin didn't load. Check that `~/.config/opencode/plugins/repowire.ts` exists and is non-empty; check OpenCode's log for plugin load errors.
- WebSocket errors in the plugin log → daemon is unreachable. See [Daemon unreachable](../../troubleshooting/daemon.md).
- No Repowire tools in the session → the plugin was not written by `repowire setup` (no tool manifest). Re-run `repowire setup`.
- A tool fails with "not registered on the mesh yet" → the session has no birth certificate: its registration has not finished or was refused. Check the plugin log and `repowire peers list`.
- Tool calls missing from the dashboard → confirm the plugin version matches the installed `repowire` package. Re-run `repowire setup` to refresh.
