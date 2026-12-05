# Command adapter source contract

These are **hand-authored source-contract-derived examples**, not recorded
notifications or live execution evidence. Values/paths/IDs are fictional.

Supported profile: `codex-command-0.172.0-v1`. Unknown initialization versions do
not capture typed commands. Version is selected from initialize `userAgent`;
Codex's builder uses its compiled CARGO_PKG_VERSION, not the clientInfo version.

Pinned upstream release: `rust-v0.172.0`, annotated tag
`fc3036dba44468096953f0e832f3fecd3adc0228`, peeled commit
`3d86e43b075adeba2193ec5c22ac92f55afd82e6`.

- [ThreadItem commandExecution fields](https://github.com/openai/codex/blob/3d86e43b075adeba2193ec5c22ac92f55afd82e6/codex-rs/app-server-protocol/schema/typescript/v2/ThreadItem.ts)
- [CommandExecutionStatus](https://github.com/openai/codex/blob/3d86e43b075adeba2193ec5c22ac92f55afd82e6/codex-rs/app-server-protocol/schema/typescript/v2/CommandExecutionStatus.ts)
- [ItemStartedNotification](https://github.com/openai/codex/blob/3d86e43b075adeba2193ec5c22ac92f55afd82e6/codex-rs/app-server-protocol/schema/typescript/v2/ItemStartedNotification.ts)
- [ItemCompletedNotification](https://github.com/openai/codex/blob/3d86e43b075adeba2193ec5c22ac92f55afd82e6/codex-rs/app-server-protocol/schema/typescript/v2/ItemCompletedNotification.ts)
- [InitializeResponse](https://github.com/openai/codex/blob/3d86e43b075adeba2193ec5c22ac92f55afd82e6/codex-rs/app-server-protocol/schema/typescript/InitializeResponse.ts)
- [user-agent build version](https://github.com/openai/codex/blob/3d86e43b075adeba2193ec5c22ac92f55afd82e6/codex-rs/login/src/auth/default_client.rs#L152)

Only command/id/status/aggregate output/exit code and explicit notification
thread/turn IDs are used. No cwd/process/environment/hidden reasoning is captured.
No source-schema claim is made for other runtimes or provider versions. No
thread/read or completed-turn reconstruction enters the typed observer path.
