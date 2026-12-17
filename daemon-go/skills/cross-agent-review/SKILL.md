---
name: cross-agent-review
description: Get a code/PR/plan review from a DIFFERENT AI agent over the repowire mesh (e.g. have Codex review Claude's work). Use when you want an independent second opinion from another backend before merging or committing.
---

# Cross-agent review

Ask a peer running a **different** agent backend to review your work, so the
review is genuinely independent (not the same model checking itself).

## Resolve the reviewer backend

Pick the reviewer in this order:

1. **Explicit argument**: if the user named a backend (e.g. "review with codex"), use it.
2. **Configured default**: else read it:
   ```bash
   repowire advanced config get skills.default_reviewer_backend
   ```
   (Prints the value, or nothing if unset. `--json` for the raw value.)
3. **Safe fallback**: if still unset, pick any *online peer whose backend differs
   from yours*, or ask the user which backend to use. **Never** default to your own
   backend; that defeats the purpose. Never hardcode a specific backend.

See who is available and on which backend: `peers()` (MCP) or `repowire peers` (CLI).

## Run the review

1. Find (or spawn) a peer on the chosen backend.
2. Send it the concrete diff, PR or plan to review, and say what to check:
   `send(to=peer, message="Review this diff for correctness and bugs: <context>", expect_reply=true)`.
3. `send` returns a `thread_id` at once. The review arrives as mail; `wait(thread_id)`
   to block on it.
4. Apply the review. Follow up with `reply(message_id, "...")` on the review's message.

If no different-backend peer is available and the user wants one, spawn it
(see the `delegate` skill), but only with the user's go-ahead.
