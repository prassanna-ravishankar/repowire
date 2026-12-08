# Cross-agent review

Have a second agent review the first agent's work before you do. Especially useful across runtimes — a Claude Code session writing a feature, a Codex session reviewing it for security or simplification.

## The flow

1. **Builder peer** finishes a chunk of work and commits or stages it.
2. Builder calls `send("reviewer", "review the diff on feat/foo for the auth path", expect_reply=true)`.
3. **Reviewer peer** reads the diff (`git diff`, `gh pr diff`), runs whatever checks it cares about, and replies with findings.
4. Builder addresses the findings in a follow-up turn.

## Why two agents

The second agent has no commitment to the implementation. It hasn't spent five turns convincing itself the current approach is fine. That neutrality is the value — not raw capability difference.

Pair runtimes for an additional check:

- **Claude Code + Codex** — different model lineages catch different things.
- **OpenCode + Pi** — native plugin and extension paths provide a useful cross-runtime check.
- **Same runtime, fresh session** — works too; the new session loads the diff cold.

## Concrete prompts

For the builder:

```text
send("reviewer", "I just pushed feat/auth-rework. Review the diff at
  https://github.com/me/repo/pull/42 with a security pass:
  authentication, authorization, session handling. Skim everything else.",
  expect_reply=true)
```

For the reviewer (no special prompt needed — repowire-aware agents will run the review on receipt). Tell the reviewer what to focus on, not just "review this."

## Track what still needs a review

Keep the review state where the PR lives: GitHub's review requests (`gh pr list --search "review-requested:@me"`) or your team's tracker. The reviewer's `reply` carries the findings; a new push after it is a new request.

## See also

- [Orchestrator coordination](orchestrator-coordination.md) for review at fleet scale.
- [`send`](../../reference/mcp-tools.md#send) and [`reply`](../../reference/mcp-tools.md#reply) reference.
