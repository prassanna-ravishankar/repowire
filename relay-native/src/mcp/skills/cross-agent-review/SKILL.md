---
name: cross-agent-review
description: Ask an existing local coding agent for an independent code, PR, or design review through the Repowire relay's MCP tools.
---

Discover agents with `peers` (the home machine unless you name another from
`machines`). Honor the user's chosen reviewer. Otherwise prefer a suitable agent
on a different backend for a second perspective; clarify if no suitable reviewer
is available.

Use `send` with `expect_reply=true` and the reviewer's exact `peer_id` as `to`.
Provide the PR URL, commit or branch, concrete diff, or design text that needs
review, plus the questions and constraints. The agent cannot see this chat.
Request findings and evidence; a review request does not authorize edits,
commits, or merges.

Save the returned `message_id` and use `wait` with a bounded wait to retrieve
findings. A pending result is not a completed review; a closed request without
findings is not approval. Assess the findings against the user's task. Add
missing context to an open review with `reply`; ask later follow-ups as a new
`send` with enough prior context.

After a send timeout, inspect `inbox`; do not automatically send the review
twice. The remote tools cannot spawn a reviewer or read local files directly.
