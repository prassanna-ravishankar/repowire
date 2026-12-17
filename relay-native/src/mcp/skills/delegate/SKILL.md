---
name: delegate
description: Delegate a user-requested task to an existing local coding agent through the Repowire relay's MCP tools and retrieve its completion report.
---

Discover the user's agents with `peers`; it lists the home machine unless you
name another from `machines`. Honor the requested project and backend; clarify
ambiguous recipients. Use the returned `peer_id`, never an inferred display name.

Send the agent a self-contained brief with `send` and `expect_reply=true`: goal,
relevant context, constraints, allowed changes, and what evidence the completion
report should contain. Do not broaden authorization to deployment, publication,
or unrelated work.

Save `machine` and `message_id`, then retrieve the report with `wait`,
optionally waiting up to 20 seconds per call. Delivery acceptance is not task
completion. Pending work remains active; do useful independent work or report
that it is still running. Inspect the close reason and evidence before calling
it done. Use `reply` to add to the task while it is open; further tasks use a
new `send` with the earlier context included.

For an uncertain send, inspect `inbox` rather than automatically resending.
It lists open requests, and answered ones (`status: answered`) for about a day;
an absent one may still have been delivered.
If no suitable agent is connected, explain that the remote tools cannot spawn one.
