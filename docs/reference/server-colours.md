# Tool names and server colours

The web dashboard and the iOS app show an agent's tool calls the same way. This page is the shared definition; both clients test against the vectors below.

## Names

Timeline tool calls (`GET /peers/{peer}/timeline`) carry `name`, and for an MCP call `server` and `tool`:

- Claude Code names an MCP call `mcp__<server>__<tool>`: the daemon splits it at the first `__` after `mcp__` (`mcp__srv__ns__tool` is server `srv`, tool `ns__tool`).
- Codex records `server` and `tool` on the call; its `name` stays `<server>__<tool>`.
- A built-in tool (`Bash`, `exec_command`) has neither.

A client shows the tool's name in words, never the raw name:

- A name with `_` or `-`, or one that starts lowercase, becomes words: split on `_` and `-`, lowercase, first letter capitalized (`notify_peer` is "Notify peer", `query-docs` "Query docs", `ack` "Ack").
- A name that starts with a capital stays as written (`Bash`, `WebFetch`).
- An MCP tool shows the humanized `tool` with a small label naming its `server`.
- From an older daemon that sends no `server`/`tool`, the client splits `mcp__<server>__<tool>` itself, the same way.

## Icons and colours

Every tool row has a spanner. A built-in tool's spanner is plain (the subtle text colour); an MCP tool's spanner is tinted by its server. Subagent rows keep their own icon and status.

The server picks its colour by hash:

1. Lowercase the server name and take its UTF-8 bytes.
2. FNV-1a, 32-bit: start at `0x811c9dc5`; for each byte, XOR it in, then multiply by `0x01000193` modulo 2^32.
3. The slot is the hash modulo 7.

| Slot | Name | Light | Dark |
|---|---|---|---|
| 0 | blue | `#1d5fbf` | `#6ea8ff` |
| 1 | teal | `#0f766e` | `#3cc6b4` |
| 2 | green | `#3f7a1c` | `#86c94f` |
| 3 | amber | `#9a5b00` | `#e0a33a` |
| 4 | pink | `#b0237a` | `#f17ac4` |
| 5 | violet | `#6b3fc4` | `#b294ff` |
| 6 | slate | `#4a5868` | `#a3b1c2` |

Each colour has at least 4.5:1 contrast against every surface of its theme (light: `#ffffff`, `#fcfbfa`, `#f7f6f3`; dark: `#0a0a09` to `#232220`). There is no red, so a tinted spanner never reads as a failed call.

Test vectors:

| Server | FNV-1a | Slot |
|---|---|---|
| `repowire` | `0x3fcf1f40` | 0 blue |
| `context7` | `0x839ea611` | 1 teal |
| `tmux-mcp` | `0xd4543a92` | 2 green |
| `claude-artifacts` | `0x434f87cd` | 4 pink |
| `easel` | `0xd9382c89` | 5 violet |
| `plugin_repowire-remote_repowire-remote` | `0xa067b3fe` | 6 slate |

`Repowire` and `repowire` get the same slot.

The web defines the colours as `--server-0` to `--server-6` in `web/app/globals.css` and the hash in `web/app/dashboard/lib/toolName.ts`. iOS defines both in `ServerColour` (`ios/RepowireKit/Sources/RepowireKit/ToolName.swift`), tested against the vectors above.
