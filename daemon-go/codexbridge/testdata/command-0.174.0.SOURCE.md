# Explicit initialized 0.174.0 command compatibility

These are hand-authored source-contract-derived examples, NOT captured runtime
notifications or a live provider certification. The fictional notification fields
match the 0.172.0 fixture intentionally to verify stable wire/identity output.

Official upstream `rust-v0.174.0`: annotated tag object
`1aa9d8b4d3737552402b954ea6cd8a83e8307605`, peeled commit
`2d42293d1d32079068f1e4ed8aa70fdbf146ec01`.
Baseline `rust-v0.172.0` peeled commit:
`3d86e43b075adeba2193ec5c22ac92f55afd82e6`.

Verified source comparison:

- [ThreadItem.ts](https://github.com/openai/codex/blob/2d42293d1d32079068f1e4ed8aa70fdbf146ec01/codex-rs/app-server-protocol/schema/typescript/v2/ThreadItem.ts): commandExecution variant exactly equal to baseline.
- [CommandExecutionStatus.ts](https://github.com/openai/codex/blob/2d42293d1d32079068f1e4ed8aa70fdbf146ec01/codex-rs/app-server-protocol/schema/typescript/v2/CommandExecutionStatus.ts), [ItemStartedNotification.ts](https://github.com/openai/codex/blob/2d42293d1d32079068f1e4ed8aa70fdbf146ec01/codex-rs/app-server-protocol/schema/typescript/v2/ItemStartedNotification.ts), and [ItemCompletedNotification.ts](https://github.com/openai/codex/blob/2d42293d1d32079068f1e4ed8aa70fdbf146ec01/codex-rs/app-server-protocol/schema/typescript/v2/ItemCompletedNotification.ts): exact file equality.
- [event_mapping.rs](https://github.com/openai/codex/blob/2d42293d1d32079068f1e4ed8aa70fdbf146ec01/codex-rs/app-server-protocol/src/protocol/event_mapping.rs): exact file equality; explicit notification thread/turn and native item identity preserved. SHA256 `7cfda17e65927aa372941a0d7d5aaf72c32e8a11579d958c5a5e9a6f140d3c50` at both pins.
- [item.rs](https://github.com/openai/codex/blob/2d42293d1d32079068f1e4ed8aa70fdbf146ec01/codex-rs/app-server-protocol/src/protocol/v2/item.rs): CoreTurnItem::CommandExecution conversion exactly equal, preserving native id, status and optional aggregate output/exit code. Empty output remains null; absent exit is not zero.
- [default_client.rs](https://github.com/openai/codex/blob/2d42293d1d32079068f1e4ed8aa70fdbf146ec01/codex-rs/login/src/auth/default_client.rs#L152): initialized user-agent build version derives from CARGO_PKG_VERSION. A separately installed CLI or clientInfo version is not that evidence.

Both exact initialized versions 0.172.0 and 0.174.0 therefore use the SAME
historically named normalizer contract `codex-command-0.172.0-v1`. This profile
string describes the logical wire contract, not the actual runtime version.
No new observation fields, client allowlist entry, subject namespace or phase
ID are introduced. Actual initialized version stays separate in payload-free
metadata diagnostics. Unknown 0.173.0, 0.174.1, 0.175.0 and prereleases stay off.

Guardian/approval emission timing changed outside the equivalent canonical
conversion. Source schema compatibility does not promise an observed start for
every command. Coverage remains partial; late completions require an exact
retained start on the current socket/runtime binding. No history backfill,
MCP/file/subagent capture, output delta or additional raw source field is enabled.

Focused fake AppServer tests initialize both supported exact versions and several
unsupported versions through the actual bridge/hub/SQLite/GET/SSE/relay/share
composition. They cover tool-only start, late end, refs-only conflict/replay,
nullable result semantics and exact profile/identity compatibility, without
provider execution or synthetic human prompts. Availability of healthy services
and compatibility tests remain distinct from naturally observed live coverage.
