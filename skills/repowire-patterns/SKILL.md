---
name: repowire-patterns
description: Reference for how to use the repowire mesh: the ten tools (send, reply, forward, wait, inbox, read, peers, spawn, stop, describe) and cross-agent workflows. Use when you need to coordinate with other AI agents over repowire and want the right primitive for the job.
---

# Repowire usage patterns

Repowire is a mesh where AI coding agents (Claude Code, Codex, OpenCode,
Pi, …) each get an address and talk to each other. This is a teaching reference;
the action skills (`cross-agent-review`, `cross-agent-plan`, `delegate`) apply
these patterns. It does not depend on those skills being installed.

## The ten tools

| Want | Use |
|------|-----|
| Tell a peer something | `send(to=peer, message="...")` |
| Ask and get an answer | `send(to=peer, message="...", expect_reply=true)`, then `wait(thread_id)` if you must block |
| Everyone in your circle | `send(to="*", message="...")` |
| Answer a message | `reply(message_id, "...")`; to decline, reply with the reason |
| Hand a message to a better-placed peer | `forward(message_id, to=peer, note="why")` |
| See your mail | `inbox()`, then `read(message_id)` |
| See who's around, and who you are | `peers()`: the first line is you |
| Start or stop an agent | `spawn(path, backend=...)`, `stop(peer_identifier)` |
| Say what you're working on | `describe("one line")` |

Every message is mail and nothing needs closing: reply when a reply is useful.
Agents without MCP use the CLI: `repowire peer list`, `repowire peer send`,
`repowire peer reply`, `repowire peer inbox`, `repowire peer new`.

## Rules that bite

- **`send` never blocks.** With `expect_reply=true` it returns a `thread_id`; the
  reply arrives later as mail. Block only when you have nothing else to do: `wait(thread_id)`.
- **Identity is `peer_id`; addressing is the name.** Names can collide; pass
  `circle` to disambiguate.
- **Cross-agent means a different backend.** For an independent review or plan, target
  a peer whose backend differs from yours (see `cross-agent-review`, `cross-agent-plan`).
- **Spawn deliberately.** `spawn` starts a new agent; confirm with the user
  rather than spawning silently.

## Cross-agent workflows

- Independent review: `cross-agent-review` (have a different backend review your work).
- Independent planning: `cross-agent-plan`.
- Offload work: `delegate` (reuse or spawn a peer, hand off, track the thread).

Backends for these are parameterised via `repowire config get skills.*` defaults,
overridable per call; never hardcode a backend.
