# One affected native gate — proposed, not dispatched

Source: `a5940c06dc405d99763c4ed1affc5155c62448f8`, parent `7a0266db`. Independent source review CLEAN; generic app/UI compile and style checks pass. No new routing, answer/send, scroll or full-suite gate.

## Exact comparison

Use the same pinned Xcode/device/runtime, viewport, fixture IDs and text size for base and candidate. Baseline captures only normal-light Inbox questions and Messages; candidate captures normal-light, dark and explicitly Accessibility XXXL (the named maximum category already used by RowHierarchyTests). Record actual category, counts, tree pins and attachments. Native screenshots replace the HTML reconstruction as layout evidence; never compare different fixtures as density proof.

## Existing ownership and necessary variance

Reuse FixtureMesh’s actual permission ask (`ask-backend-1`, Allow plus Always allow), choice (`ask-docs-1`, existing two option IDs), plain/free-text ask (`ask-infra-1`), unread Messages and existing exact-thread handoff. Reuse RowHierarchyTests’ scoped Inbox selection/handoff assertions, without its Agents search journey. Do not select existing approving/denying/answering FlowTests: they mutate fixture answers and are outside this presentation gate.

Only necessary opt-in fixture variance: give an existing ask sender a full long remote identity with canonical machine context; include same-title peers to verify identity comes from the canonical sender, and one missing-peer fallback. Use fixture-only answering state to display busy/disabled without submitting an answer or changing transport behavior. Defaults remain unchanged; compile/review exact fixture and test delta before dispatch. Do not create invented permission choices or inferred permission summaries.

## One bounded candidate method

For each of normal-light, normal-dark and Accessibility XXXL: open Inbox; assert actual sender/question and readable Permission request; capture the first viewport; reveal and capture the complete remote identity/context/time; inspect Deny/Allow/More, open More only and assert existing Always allow title (dismiss without selection). Inspect existing choice labels/order and plain ask Got it/reply/disabled-empty Send without answering. Capture busy fixture state and verify controls disabled. Select Unread, capture Messages grouping and open its exact existing conversation; assert selected tab and actual destination identity, without typing or sending. Capture matched normal baseline at the same initial viewport and Messages filter. Use bounded, direction-aware visibility checks only where required; no blind tap retries or audit exemptions.

## Acceptance and limits

Personally inspect actual captures for question prominence, ordinary versus strong Markdown legibility, wrapping identity/context/time, row-count cost at identical viewport, clear Messages grouping, permission extra options and named-size controls. Preserve textual state and full content; no invented density threshold or claim that more space is inherently better. Capture the lower portions separately where offscreen. A screenshot is not full VoiceOver reading, whole-scroll or accessibility-audit proof. Report actual per-method counts and raw failures; no automatic retry or polish loop. No native dispatch until Anya aligns this plan and exact harness/fixture delta is independently reviewed. No merge or upload authority follows from this plan.
