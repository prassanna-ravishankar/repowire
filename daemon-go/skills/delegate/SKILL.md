---
name: delegate
description: Hand a task to another AI agent peer over the repowire mesh, reusing an existing peer on the chosen backend or spawning one if none exists. Use when you want to offload work to a specific agent (e.g. delegate a refactor to a Codex peer) and track it to completion.
---

# Delegate a task to a peer

Hand a self-contained task to a peer on a chosen backend and track it to completion.

## Resolve the delegate backend

1. **Explicit argument**: if the user named a backend, use it.
2. **Configured default**: else
   ```bash
   repowire advanced config get skills.default_delegate_backend
   ```
3. **Safe fallback**: else ask the user which backend to delegate to. Don't
   hardcode one. (Unlike review and plan, delegation MAY target your own backend:
   delegating to another claude-code peer is legitimate.)

## Choose or create the executor

1. **Prefer an existing peer** on the chosen backend (idle if possible):
   `peers()` (MCP) or `repowire peers` (CLI), then pick an online peer with the right backend.
2. **Spawn only if none exists and the user is clearly delegating** (don't spawn
   silently). Confirm before spawning:
   `spawn(path, backend=<chosen>, circle=<skills.default_circle or current>)`, or `repowire spawn ...` from the CLI.
   Default circle: `repowire advanced config get skills.default_circle` (else your current circle).

## Hand off and track

1. Send a complete, self-contained brief (the peer doesn't share your context):
   `send(to=peer, message="<full task brief + acceptance criteria>", expect_reply=true)`.
2. `send` returns a `thread_id`; the peer's report arrives as mail on that thread.
   `wait(thread_id)` blocks until it does.
3. Follow up with `reply(message_id, "...")` on its report.

If a task you were handed belongs with someone better placed, `forward(message_id, to=peer, note="why")`:
the reply still reaches the original sender.
