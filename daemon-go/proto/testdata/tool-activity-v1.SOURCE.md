# Metadata-only tool activity fixture provenance

Official openai/codex rust-v0.174.0 peeled2d42293d1d32079068f1e4ed8aa70fdbf146ec01
and rust-v0.172.0 peeled3d86e43b075adeba2193ec5c22ac92f55afd82e6.
Generated v2 ThreadItem MCP/dynamic variants, McpToolCallStatus/Result/Error,
DynamicToolCallStatus/OutputContentItem, ItemStarted/CompletedNotification are byte
equal in the selected contracts. Canonical conversion protocol/v2/item.rs keeps
native id/status and dynamic nullable success. MCP conversion byte equal; dynamic
content conversion differs only equivalent Into/from mapping (content omitted).
App-server bespoke_event_handling.rs canonical ItemStarted/Completed dispatch is
the source; legacy MCP/dynamic events are explicitly ignored for v2.174 advertises
structured dynamic-result format in a separate execution request, not this adapter.

All JSON fixtures are SYNTHETIC/source-derived, not captured notifications,
execution of upstream Rust, installed-provider certification or live coverage.
Fake secret/env/media strings are adversarial omission sentinels, not real data.
Argument/result/error bodies are NOT admitted to the new runtime_activity path.
Existing legacy chat summaries remain unchanged; this is not a claim that the
same strings cannot appear in already-shared legacy chat from other sources.

Canonical identity examples use the normative length-prefixed UTF8/SHA256
reference calculation, scoped by family/profile/native runtime+turn+item and
origin namespace. Observed machine label is not routing/storage authority.
Source_inconsistent is per immutable observation; reducer evidence ORs it sticky
across retained facts, forcing unknown outcome without setting journal conflict.
Missing history prefix remains partial/unknown, not invented inconsistency.

These fixtures carry no copied implementation. Primary upstream source license
Apache-2.0. Pinned links:
https://github.com/openai/codex/tree/2d42293d1d32079068f1e4ed8aa70fdbf146ec01/codex-rs/app-server-protocol
https://github.com/openai/codex/blob/2d42293d1d32079068f1e4ed8aa70fdbf146ec01/codex-rs/app-server/src/bespoke_event_handling.rs
