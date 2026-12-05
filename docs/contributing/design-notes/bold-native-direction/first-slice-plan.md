# First presentation slice: Inbox hierarchy

The three-screen study is accepted as a reviewable artifact, not as permission to ship a redesign. Prass’s instruction to keep pushing and Anya’s subsequent alignment authorize a reversible local two-file candidate once independent plan critique closes; no additional response wait is imposed. Native execution, CI, merge and distribution remain separate gates. No additional broad visual-study rounds are proposed.

## Recommendation

Establish the work-first grammar on **Inbox only** before applying it to Conversation or Jobs. This is a concrete native presentation slice, not a custom app shell: preserve the system NavigationStack, large/collapsing title, segmented Picker, List, four TabView destinations, sheets and edge-back behavior. The study’s HTML tab geometry, fixed phone frame, pixel sizes and mock controls are not implementation specifications.

### Layout truth that changes

- The actual question carries more visual weight than repeated badge/container chrome. Keep complete Markdown content, commands and permission context; do not invent a heading or summary from arbitrary message text. Use existing native text styles and a modest weight change where the current renderer supports it, not a fixed 21-point HTML heading applied to an entire long ask.
- The sender is a stable, wrapping identity above that content. Replace the question header’s single-line truncation with natural wrapping, including full remote identity. Put existing machine/context and textual “Needs you” beneath/beside it, where the current peer record supplies them; unknown machine data is not inferred. Approval remains explicitly identifiable independently of color.
- Reduce the enclosing background around ordinary Messages so the existing identity/preview/verb/time rows read as a compact list. Questions retain one quiet grouping surface. Keep native separators and existing row insets initially; do not add padding, shadow layers or nested cards. Verify actual visible-row density rather than promise that fewer containers automatically produce more rows.

This changes hierarchy, wrapping and surface prominence. It does **not** change which records appear, their order, the default filter, content text, preview limits, read behavior, destination or action.

## Proposed ownership

Production presentation: `ios/Repowire/Features/InboxView.swift` and `QuestionCard.swift`. Keep existing Theme palette/spacing/type tokens; no global theme or tab-bar rewrite. If a reusable presentation primitive is clearly necessary, name that tiny extraction in the implementation diff before broadening scope.

Proportional evidence: one dedicated Inbox presentation fixture/test file and a short update to the existing iOS guide, after scope approval. No AppModel, transport, routing, persisted-draft, ConversationView, Composer, scroll helper or job-history changes. Coordinate any additive FixtureMesh argument before touching its owner’s files.

## Behavior boundaries

- **Real reply options:** Proceed/Hold in the study are illustrative option titles. Production renders only daemon-provided titles and option IDs, in their existing order. Preserve the current permission Deny/Allow/More branches, command text, plain-ask Got it/reply field, disabled/busy state and answer callbacks. Do not introduce a default approval, promote an arbitrary option or turn a visual selection into a new action.
- **Question context:** sender, correlation ID, timestamps and per-agent question ownership remain attached to the actual item. Long names can wrap; no truncation of the underlying question or permission prompt.
- **Native accessibility:** system text styles, semantic colors and SF Symbols; 44-point targets; independent readable state labels; current accessibility IDs/contained children; approval actions stack at accessibility sizes; Reduce Motion honored. Keep native keyboard dismissal, list scrolling and swipe/context menus.
- **Conversation is later:** before its presentation slice, demonstrate **Viewing Every agent / To Orchestrator**, a full remote recipient, and the real per-peer persisted draft boundary. The study’s Orchestrator/Orchestrator example does not prove that distinction. Any recipient info affordance must be read-only, not imply a new picker. Wait for #929’s ownership and keyboard evidence; do not import or fix those behaviors through a redesign.
- **Jobs is later:** retain responsibility/run/attempt identity, Running versus final report, selected recorded run, opaque pagination and retention truth. No invented analytics or inferred missed execution.

## Verification after implementation is authorized

1. Source review confirms the presentation-only boundary and unchanged action/options/read/destination semantics. Run existing package/style/design checks and a generic app/UI compile once.
2. One bounded affected native Inbox gate: ordinary text/dark plus Accessibility Large or an explicitly named maximum category. Include a long remote sender, approval with extra options, ordinary choices and free-text ask, busy/disabled action, empty Inbox and Messages. Assert exact source option titles/IDs and visible content; inspect captures for density, wrapping and viewport reachability.
3. Preserve any raw accessibility findings, partial captures or failures honestly. Do not repeat history, conversation scroll, a full native suite or distribution merely to validate these two presentation files. VoiceOver and keyboard interaction require real evidence when claimed; HTML previews provide neither.

First slice success: a real question is easier to identify and read, full identity remains available, and existing actions remain exactly the same. Product acceptance and a proportionate native result—not the proposal screenshot alone—gate expansion to the other two screens.
