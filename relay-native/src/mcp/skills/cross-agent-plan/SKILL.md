---
name: cross-agent-plan
description: Request an independent implementation plan or design critique from a local coding agent through the Repowire relay's MCP tools.
---

Use `peers` to find an existing agent with the relevant project context; it
lists the home machine unless you name another from `machines`. Honor the user's
backend choice; otherwise prefer a different backend for an independent
perspective. Clarify ambiguous project matches.

Use `send` with `expect_reply=true` and the agent's exact `peer_id` as `to`.
Supply the goal, constraints, relevant design context, and desired tradeoffs or
validation. Explicitly request planning only; this request does not authorize
implementation.

Save the returned `message_id`. Retrieve the plan with `wait`, optionally
waiting up to 20 seconds. Pending means work is still running. Evaluate the
returned plan and identify unresolved choices; do not silently convert it into
permission to execute. Add context to the open request with `reply`; after it is
answered, a follow-up is a new `send` that includes the prior context.

If sending times out, inspect open requests with `inbox` before considering a
retry. The remote tools cannot create a missing planner session.
