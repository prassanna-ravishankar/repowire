# Inbox presentation candidate

Reversible local candidate based on main `7a0266db`, following independent plan critique and Anya’s instruction to keep moving. The previous “wait for Prass response” sentence in the design plan is superseded; implementation scope is authorized locally, while native execution and merge are separate gates.

Production scope is exactly `InboxView.swift` and `QuestionCard.swift`. Sender has a full-width wrapping line; textual Needs you / Permission request and canonical machine context use a separate caption row with the existing timestamp. Complete Markdown retains body text size with medium emphasis. Messages use a clear row background. Native List/Nav/Picker/Tab, Theme, option titles/IDs/order/permission branches, disabled/busy behavior, read/order/destination semantics remain unchanged. The decorative question monogram and badge capsule are removed to give identity width; their readable state remains.

Open [comparison.html](comparison.html). Left default is an actual historical native fixture screenshot whose QuestionCard source equals the base; surrounding Inbox message chrome is not claimed identical. Right is a source-faithful HTML layout reconstruction, **not a SwiftUI render or native accessibility/density proof**. Other scenarios reconstruct both layouts using labeled fixture/synthetic content. No live requests, answers, clipboard or sends. Read-only action labels correspond to current existing branches.

Relevant proof: source action/answer section is byte-identical; Inbox source differs only in Messages row fill. Native generic app/UI compile is separate from runtime; there is no simulator, CI, native run, merge or upload here.

Future affected native gate, after review/alignment: long remote identity/same names/missing canonical peer, approval with extra options, choices/free-text, busy/disabled, Messages/unread handoff, light/dark and explicitly named accessibility size. Preserve raw failures; no full suite or unrelated history/scroll repetition.
