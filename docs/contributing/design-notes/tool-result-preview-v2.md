# Private tool result previews, v2

This bounded slice extends metadata activity with result-only typed text for
exact initialized Codex app-server 0.172.0 and 0.174.0. Command v1 is unchanged.
MCP uses profile `codex-mcp-v2`; dynamic tools use `codex-dynamic-v2`. The existing
runtime_activity event, socket, source binding, immutable per-phase journal,
shared queue/rate/start budgets, retention and private audience are reused.

Arguments and formal errors remain zero bytes. Only direct provider-typed MCP
`result.content` text entries or dynamic `contentItems` inputText entries are
eligible. No arbitrary JSON, structuredContent, _meta, resource/image traversal,
environment, reasoning, backfill or fallback stringification. Private plaintext
may itself contain secrets or JSON: this is an explicit sensitive-content
allowance, not redaction or a security guarantee. Anonymous share, push, export
and forwarding exclusions remain unchanged. Legacy chat is unchanged.

The exact 17-key observation replaces metadata-v1 result_text_omitted with an
11-key result_preview: availability, source_issue, entries_total,
entries_scanned, entries_unscanned, text_seen_scanned, text_omitted_scanned,
unsupported_entries_scanned, atoms, scan_limited, limited. Nullable fields must
be present; atoms is an array. Each atom has entry_index, text and limited.
Unknown/duplicate/case-aliased fields, null booleans and noncanonical counts are
rejected. Missing and explicit null source results differ; null is not_provided,
missing/malformed is unavailable. A valid empty array is available with zero
entries, not an assertion of a complete provider result.

Only the first 32 source entries are inspected. At most eight text atoms,
4 KiB per atom and 16 KiB aggregate UTF-8 are retained. Unscanned text eligibility
is unknown; counts describe entries and eligible text only in the scanned prefix.
A deterministic final escaped-JSON rebound removes/truncates trailing text to
20 KiB including the socket encoder newline. Hub admission additionally checks
the ACTUAL flat event root, including maximum timestamp and remote references,
against 24 KiB before journal/fanout. IDs and metadata are never shortened.
No retry rewrites an already admitted observation.

Started observations never contain results. End text requires an independently
eligible ending observation: completed status, no source inconsistency, plus
MCP explicit error_present=false or dynamic explicit success=true. This is not
business-success authority. A successfully admitted same-profile inconsistent
start still authorizes its later eligible end, while sticky subject-level
source inconsistency keeps the row unknown. Journal conflict is separate and
sticky: first body/timestamp remain immutable; only a reference marker is added,
never the losing body. V1 starts cannot authorize V2 ends. No historical fill.

The producer emits V2 instead of duplicate V1+V2 facts after deployment; V1
admission remains compatible. Strict old clients skip unknown profiles without
losing cursor progress or suppressing legacy activity. V2 rendering and runtime
activation require their own exact integration gates; source fixtures are not
live provider proof. Naturally new-thread coverage remains partial. Existing
loaded threads/reconnect are not auto-resumed or attached by this change.
