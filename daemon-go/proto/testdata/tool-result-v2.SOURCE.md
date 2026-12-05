These 26 fixtures are source-shaped synthetic inputs and expected outputs, not
captured provider traffic or installed-runtime certification. They implement the
reviewed result-only contract (3287b5c73a954eefbe8b29e09137a7f29b0c9fbcddc1c99f0ac23f714469ab5f),
fixture source SHA256 551cdeab30fc484f19c9e1fb8eeaa191c8d4e570119f7076fe317851ec20380e.

Pinned official Codex sources:
- rust-v0.174.0: 2d42293d1d32079068f1e4ed8aa70fdbf146ec01
- rust-v0.172.0: 3d86e43b075adeba2193ec5c22ac92f55afd82e6
- codex-rs/app-server-protocol/src/protocol/v2.rs: McpToolCallResult,
  DynamicToolCall, DynamicToolCallOutputContentItem; canonical item lifecycle.
- codex-rs/app-server-protocol/src/protocol/v2/mcp.rs: MCP result conversion.

Selected result definitions/conversions agree across these exact versions, not
all source files or all app-server behavior. MCP uses result.content[] entries
with type=text and a direct text string. Dynamic uses contentItems[] entries
with type=inputText and a direct text string. No recursive extraction,
structuredContent, _meta, arguments, formal error text, images or resources.

Private plaintext MAY contain secrets, JSON-looking text or other sensitive
material. Format filtering is not redaction or DLP. Error/argument omission
applies to the new typed path, not unchanged legacy summaries/chat. Existing
thread/reconnect subscription remains unsupported; new-thread partial coverage
and fake protocol composition do not prove past or universal live coverage.
