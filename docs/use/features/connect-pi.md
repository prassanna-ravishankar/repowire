# Pi

Pi integrates through a native TypeScript extension. It does not use shell hooks or tmux keystroke injection.

## What gets installed

`repowire setup` writes `~/.pi/agent/extensions/repowire.ts`, Pi's global auto-discovery path, and `repowire update` rewrites it whenever this release's tools differ.

## Native behavior

The extension opens one WebSocket peer for each active root session and uses Pi APIs directly:

- `session_start` registers the current session over authenticated HTTP (`POST /peers`, with its pane inside tmux) before its WebSocket connects, and consumes any Repowire spawn hint. The registration mints the birth certificate that proves the session on `/mcp`; a session that restarts or upgrades in place keeps its `peer_id`.
- Idle inbound messages use `sendUserMessage`; messages arriving during a turn use Pi's `steer` delivery mode. The extension confirms each message to the daemon (`delivery_ack`); one Pi refuses reads "not delivered" to its sender and stays unread in the session's inbox.
- `message_update` and `turn_end` stream and close tracked query responses.
- `session_shutdown` closes every connection and rejects pending requests during quit, reload, new-session, resume, or fork transitions.
- Repowire tools are registered from a manifest of the agent tools this release's daemon serves (`send`, `reply`, `forward`, `wait`, `inbox`, `read`, `peers`, `spawn`, `stop`, `describe`), baked in by `repowire setup`. Their input schemas are registered as they are (Pi validates JSON Schema). Each call is forwarded to the daemon's `/mcp` endpoint as the calling session's peer, proven by its birth certificate's nonce (`X-Repowire-Identity-Proof`), which is sent only in that header and never logged.

Tmux is still used when Repowire itself spawns or organizes a Pi process, but it is not Pi's message transport.

For a normal Pi process launched outside tmux, the extension reads the local daemon token from `~/.repowire/config.yaml` and joins a stable `project-<hash>` circle derived from the canonical project path. Pi and OpenCode sessions launched for the same project therefore share a standalone circle without inventing a global default.

## Verify

```bash
repowire status
pi
```

After Pi starts, `repowire peers list` should show a `pi` peer for the active session. If it does not, confirm `~/.pi/agent/extensions/repowire.ts` exists, inspect Pi's startup output for `[repowire]` errors, and run `repowire setup` again.

## Related

- [Agent backends](../../concepts/agent-backends.md)
- [Transports](../../operate/transports.md)
- [Spawning](spawning.md)
