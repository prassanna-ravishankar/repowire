# Newest-request mechanism probe

Issue #845 remains open. The debug-only `NewestRequestProbe` isolates explicit
newest requests on a fixed long `LazyVStack`, using the production
`EndScrollPosition.jumpToLatest` action. That action clears reading/unseen state
and uses the existing animation and short-content target selector. Extracting
the action does not add a following rule or change the production scroll policy.

Launch a Debug app with `-fixtures -newestProbe`. Adding
`-requestOnDeceleration` issues one request synchronously in the first observed
decelerating callback. Neither flag is used by the release app. The normal fixture
helper adds `-stillMotion`; these three tests remove it so that requests use the
production animation. Captured state records still-motion, Reduce Motion and
UIKit animation settings. A result with a different motion setting is a distinct
condition, not evidence for an untested animation mode.

The three methods in `NewestRequestProbeTests` cover:

- An actual button tap after user displacement has reached idle.
- One request in an actual gesture's decelerating callback.
- Two actual button requests, with user displacement between them.

There are no arrivals, keyboard changes, draft restoration or variable row heights.
The bottom inset stays constant even when the jump button becomes hidden. This
removes layout confounds; it also deliberately excludes the real conversation's
dynamic chip inset and lazy message lifecycle. The fixture reuses the production
request action, target selector and Edge measurement, while its phase/end wiring
mirrors the current conversation. It is an engine probe, not full product proof.

Phase callbacks record sequence, uptime and one coherent geometry record supplied
by that callback. Request records include the position before/after, value equality,
phase, and the last phase geometry (explicitly historical, not a fresh measurement).
The Edge observer uses production equality; it does not gain raw-offset fields
that force more production callbacks. No timer, pending request, repeated repair,
offset overlay or raw-offset-driven policy is added. The fixed toolbar state
contains current publication facts and event records; checkpoints retain it and
screenshots as test attachments. Test expectations wait for bounded outcomes and
do not issue replacement requests.

Each outcome checks live end publication separately from actual newest-message
hittability and navigation/composer bounds. A hidden chip alone is insufficient.
Missing deceleration is a failed mechanism condition, not a reason to inject at
some other phase. A matching before/after value is an observation; it does not by
itself prove that SwiftUI deduplicated a request.

Run only these three conditions after independent exact-source review. Stop to
interpret the event history before selecting another experiment. In particular,
the callback-injected request is not a real newest-button tap during momentum:
the tap itself may interrupt scrolling before the button action runs. An actual
`ConversationView` user path is still required before approving any remedy.
Previously accepted #911 short-content/first-load evidence remains scoped to its
exact tree; #888 audit movement and native VoiceOver are separate open work.

Apple documents edge positions as retained semantic targets and point positions
as offsets that are not kept across content-size changes. Its public API does not
specify identical-edge redelivery or deceleration-interruption ordering. Consult
[ScrollPosition](https://developer.apple.com/documentation/swiftui/scrollposition)
and [ScrollPhase](https://developer.apple.com/documentation/swiftui/scrollphase).
No coalescing diagnosis or remedy follows from `Equatable` conformance alone.
