# iOS app

The native client lives in `ios/`. It is a SwiftUI app that reaches a daemon through the relay, sends as the human through `POST /conversation`, and renders the human inbox as the `ios` surface, plus a Swift package with everything that does not need UIKit.

| Path | Contents |
| --- | --- |
| `ios/RepowireKit/` | Swift package: models, `RelayAPI`, the SSE event stream, Keychain credentials, and `FixtureMesh` |
| `ios/Repowire/` | App target: `App/` (model, push), `Design/` (tokens and shared components), `Features/` (screens) |
| `ios/RepowireUITests/` | `FlowTests` (functional), `ComposerDraftTests`, `AccessibilityAuditTests`, `TypesettingTests` (what VoiceOver hears, how rows behave) and `ScreenshotTour` (design review captures) |
| `ios/Config/` | `Base.xcconfig` (signing defaults), `shipping-xcode` (the Xcode builds ship with) and your gitignored `Local.xcconfig` |
| `ios/scripts/` | `check.sh`, `live-relay-e2e.sh`, `design-lint.py`, `contact-sheet.py`, `montage.swift`, `mark-dots.py`, `render-icon.swift` |

Requirements: Xcode 27.2 with the iOS 27.2 and iOS 26.5 simulator runtimes. Two toolchains build the app, and code must compile on both. The app ships (TestFlight) with Xcode 27.2, the shipping toolchain, named in `ios/Config/shipping-xcode`. CI's PR and merge checks compile and test with Xcode 26.6 (`XCODE` in `.github/workflows/ios.yml`), the newest on the `macos-26` runner image, so 26.6 is the floor. They disagree at the edges: Xcode 27 accepted a main-actor static referenced from a geometry closure that 26.6 refused, and that showed only in CI (#1242). Xcode 27 runs only on the `xcode-27` runner images, which have no iOS 26.5 runtime or iPhone 17 Pro. CI runs it by hand before each iOS release, not on merges: twice in a row no `xcode-27` runner took a job (#1244), and nothing that blocks a merge may wait on one. The project uses folder-synchronized groups, so new Swift files under `ios/Repowire/` join the target without editing the project file.

## Install on your iPhone

1. In Xcode, add your Apple ID under **Settings → Accounts**. A free Apple ID works; push notifications need a paid Apple Developer account.
2. Copy `ios/Config/Local.xcconfig.example` to `ios/Config/Local.xcconfig` and set `DEVELOPMENT_TEAM`. With a free Apple ID, also uncomment the two lines that drop the push entitlement and give the app a bundle id of your own.
3. On the iPhone, turn on **Settings → Privacy & Security → Developer Mode**, then connect it to the Mac and trust the computer.
4. Open `ios/Repowire.xcodeproj`, pick your iPhone as the run destination, and press Run. The first launch asks you to trust the developer under **Settings → General → VPN & Device Management**.

Builds signed with a free Apple ID expire after 7 days; run again from Xcode to renew. For a build that lasts, use [TestFlight](#testflight) (paid account).

## TestFlight

`ios/scripts/testflight.sh` archives a Release build, signs it for distribution, and uploads it for internal TestFlight testing only (`testFlightInternalTestingOnly`: it cannot reach external testers or the App Store). It first checks that the selected Xcode is the one in `ios/Config/shipping-xcode`, which the `xcode-27` CI job also builds with, and refuses otherwise, saying how to select it: an Xcode update never changes what ships without CI having built it (#1397). To ship with a newer Xcode, once the `xcode-27` runner image has it, change that file and run the `xcode-27` check before the next build. `scripts/test-shipping-xcode.sh`, part of `check.sh`'s lint, pins the check. App Store Connect assigns the next build number on upload. Internal testers in a group with access to all builds get it once processing finishes, usually within minutes.

One-time setup, all free with a paid Apple Developer account:

1. An App Store Connect team API key (App Manager role), its `.p8` in `~/.appstoreconnect/private_keys/`.
2. The explicit bundle id `io.repowire.app` with Push Notifications, and an app record for it (Apps → + → New App). The API can register the bundle id but not create the app record.
3. An Apple Distribution certificate whose private key lives in a dedicated keychain with codesign pre-approved in its partition list (`security set-key-partition-list -S apple-tool:,apple:,codesign:`), so signing never waits on a keychain prompt. The script adds that keychain to the search list for its own run only.
4. An `IOS_APP_STORE` provisioning profile for the bundle id and that certificate.
5. `ios/Config/testflight.env` from `testflight.env.example`, and `DEVELOPMENT_TEAM` in `Local.xcconfig` without the free-Apple-ID lines.

The app declares `ITSAppUsesNonExemptEncryption = NO` (it uses only the system's HTTPS/WSS and the Keychain), so builds skip the export compliance question.

## Run it

Open `ios/Repowire.xcodeproj` and run the `Repowire` scheme. To work without a relay, enable the `-fixtures` launch argument in the scheme: the app then serves `FixtureMesh`, a deterministic in-memory mesh whose answers and sends behave like a daemon's. With `-fixtures -onboarding`, any key ending in `demo` connects.

From a terminal:

```bash
ios/scripts/check.sh --full
```

`--fast` runs only the package tests (on the Mac) and the lint; `--smoke` runs the lint and one xcodebuild on the simulator that builds the app and runs the package tests and the one UI smoke test, as CI's PR check does; `--full` adds every UI flow, the accessibility audit and the screenshot tour. If the Mac sleeps during a run (a closed lid sleeps whatever holds it awake), the check says so beside the summary, with how many times and why, from `pmset -g log`: a sleep stalls the simulator and every wait across it overruns its budget. `IOS_SIM_DEVICE` and `IOS_SIM_OS` pick the simulator (default `iPhone 17` on iOS 27.2, the shipping toolchain's simulator; CI's PR and merge checks set `iPhone 17 Pro` on iOS 26.5).

## How it talks to the mesh

All traffic goes through the relay tunnel with `Authorization: Bearer <relay key>`. The relay strips the key before forwarding, so the daemon never sees it.

| Need | Route |
| --- | --- |
| Roster | `GET /peers` (`?machines=all` with a machine registry) |
| Agent work | `GET /peers/{id}/transcript` (30 turns a page, `before` for older; with `X-Repowire-Machine` for another machine), refetched on a `chat_turn` or `chat_turn_delta` for that peer as the web does (`RepowireKit/TimelineRefetch.swift`): trailing, the first read about 300 ms after an event, reads at least 1 s apart, a waiting read never pushed back, and always one read after the last event |
| Live updates | `GET /events/stream` (SSE), with `GET /events?since=<id>` to recover gaps after a reconnect |
| Send, reply | `POST /conversation` with `surface: "ios"`, an idempotency key, and `in_reply_to` for a reply. Crash reports go to the orchestrator the same way |
| Chat | `GET /conversation?peer=…&zoom=direct` (newest page, then `before` pages), refetched on `conversation_item`, `inbox_*`, `ack` and `activity_item` events; per-agent counts from `GET /conversations` |
| Answer a question | `POST /answer` with `option_id`, `outcome`, or `text` |
| Read state | `POST /inbox/{id}/read` with `surface: "ios"` |
| Push registration | `POST /push/devices` (tunneled to the daemon), then `POST /push/devices/verify` (answered by the relay) with the nonce from the relay's background push |

Chat renders only what the Direct projection returns, plus your sends until the daemon's item for each arrives (matched by the `id` that `POST /conversation` returns). Open questions are the projection's items with `kind: ask` and `state: open`; `question_scope: tool_permission` marks an approval. Counts are the daemon's: `open_asks_count` and `unread_count` per row of `GET /conversations`, and the `*` row for totals. An item is marked read when `unread` is set, `source` is `inbox`, it is not from the human, and at least half of it has been on screen with the app active, which is the web's rule.

A failed counts or thread read while the event stream stays up is retried with backoff (2 s doubling to 30 s) until one lands, and at once when the app comes to the front or the network comes back (`RepowireKit/ReadRetry.swift`). Nothing is scheduled while reads succeed.

The scroll rules live in `RepowireKit/ThreadFollow.swift` and are unit tested: follow arrivals only at the bottom, never while the reader's finger or momentum is moving the list, never for content that fits on screen; count arrivals while scrolled up for the jump button; and always follow your own send.

Jobs, history search, file metadata, share links and forward keep their `RelayAPI` routes and Kit tests but have no screen in the app.

Push is the daemon's `ios` inbox surface (`daemon-go/push`). When an item is stored, the inbox calls the surface, which sends one frame through the relay with the alert and the registered tokens. The relay signs the APNs request with its key and answers with the outcome, which becomes the push's trace stage. The alert's `repowire` payload carries `item_id`, `kind`, `from`, and, for an ask, `correlation_id` and the question's `options`; the notification actions use them.

## Quality gates

`check.sh` tests three things: whether the app works, whether it stays consistent, and whether it looks right.

### Function

- `RepowireKit` tests (Swift Testing) cover the relay client against a `URLProtocol` stub: auth header, request bodies, error mapping, lossy event decoding, SSE framing, question derivation, and fixture behavior.
- `FlowTests` drive the app on `FixtureMesh`: onboarding rejects a bad key and connects with a good one; Allow and Deny clear an approval; an option or a written reply answers a question; a send appears and is answered; the switcher shows each agent's counts and seeing a message marks it read; the thread follows new messages at the bottom and, scrolled up, counts them on the jump button (`-trickle` sends six notes 1.5 s apart); machines, spawn and Disconnect.
- UI waits go through `UIWait` (`RepowireUITests/UIWait.swift`): `waitToAppear`, `waitToDisappear`, `appears(within:)`, `UIWait.until` and `UIWait.wait`, never a bare `waitForExistence(timeout:)`, `XCTWaiter`, `wait(for:timeout:)` or a hand-made `Date` deadline. `design-lint.py` refuses those in `RepowireUITests` (#1359); a line that means to look without waiting says why with `// unscaled:`, as `reveal`'s one-second look after each drag does, where the next drag, not more time, is the remedy. An element that leaves after an action is waited out with `waitToDisappear`, not checked once with `exists`: on a slow runner it can still be leaving. One that must not appear after a transition is the opposite case: `waitToDisappear` would pass at once before it had a chance to appear, so wait for the transition to come to rest (`waitToRest` on the keyboard, the composer or the newest row, `waitForRowsToRest` on a list) and then check `exists` once. Rest is `UIWait.steady`: two looks a poll apart that agree, never a first look compared with itself (#1367). Each budget is written at a laptop's pace and scaled by `UITEST_TIME_SCALE`: 1 locally, 3 on CI's hosted runner, which is about twice as slow and less steady (#1249). A wait that runs out prints its budget and the scale, and one that holds after more than half its budget prints how long it took, so a CI timing failure says whether it was close or hung. Each look is timed as well: on the hosted runner one query sometimes blocks for tens of seconds (a 107 s look once, #1380), so a look over a second, scaled, prints what it queried and how long it took, and a rest whose look ran past the whole budget is not a rest, since two agreeing looks that far apart prove nothing: it starts again once with a fresh budget, never comparing across the stall, and fails as "one look took N s … the query stalled", not as something that kept moving, only if a look stalls again (#1430). Wait for a condition, not a fixed sleep: the lint refuses `Thread.sleep` and `sleep(` there too (#1367), and a deliberate measuring window says so with `// unscaled:`. Helpers that poll read frames from one snapshot (`frames(of:)`), not one query per element. Failed tests are not retried.
- A test that only needs an agent open uses `openAgent(name)`, which finds it through the Agents search: searching opens every circle, so no drag runs over a circle's header. On iOS 27.2 one of `reveal`'s scroll drags landed on a header as a tap and folded the circle with the row inside (#1244). Why 27.2 read it as a tap is not known; the search avoids it rather than explaining it. Tests about the list itself (its rows, circles and layout) still scroll with `reveal`. Back on Agents, `closeAgentSearch()` closes the search so the bar's buttons return.
- `reveal(element, in: app.list(name))` scrolls a named list (each scrolling screen has a `list.*` identifier: agents, thread, work, about, settings, switcher, onboarding, toolCall) until the element's middle sits in the stretch of that list you can see: the list's frame less whatever lies over it from outside it (the bars, a pinned approval, the composer), read from one snapshot, and never the screen's top or bottom 44 pt, where the system's own gestures start: a drag from the home indicator's strip once closed the About sheet it meant to scroll (#1373). Every drag starts and ends inside that stretch, slowly: a fast drag flung the list past the row and the next drag, measured mid-coast, flung it back. Between drags it waits for the row to rest, each look one snapshot of the list rather than a query of the whole app (#1380). If no stretch is tall enough to drag in, it fails rather than drag on chrome. If the list goes away after a drag, or the row is still missing after the last drag, it fails at once and says so, rather than dragging on over whatever lay beneath. A fixed drag point once landed on a pinned approval, which scrolls nothing, and the row's tap then landed on the bar (#1244).
- `LayoutFeedbackTests` open Chat and Expanded with an approval pinned, at the largest text size, upright and on its side, and fail if a measured room keeps changing once settled (`-measureAudit` counts the changes). A size measured from a layout must not feed back into that layout: a screen reads the room its tab measures (`measuresRoom`, on the tab's root, which no bar can stretch) and never measures its own; and a part that sets another part's size is measured itself, never as one height less another, since two heights arrive in separate layout passes (#1233).

- `LiveRelayTests` run the app against a real relay and daemon. `ios/scripts/live-relay-e2e.sh` starts both under a temporary `HOME` (your own daemon, config, and bots are untouched), raises a blocking tool-permission question on the daemon, and checks that it streams to the app, that tapping Allow resolves it on the daemon, and that the daemon's push frame reaches the relay. Outside that script the test skips.

```bash
ios/scripts/live-relay-e2e.sh
```

### Consistency

`swift format lint --strict` (the formatter in the Swift toolchain, configured by `ios/.swift-format`) enforces layout and safety rules: no force unwraps, no `try!`, no implicitly unwrapped optionals, ordered imports, early `guard` exits. Run `swift format format -i -r <paths>` to apply the layout. A deliberate exception is marked inline with `// swift-format-ignore: <Rule>` and a reason. Builds in `check.sh` also treat compiler warnings as errors.

The app's code runs on the main actor by default. Types that SwiftUI uses for identity (`Identifiable`, `Hashable`, `Equatable`) are declared `nonisolated`: SwiftUI reads ids, hashes and equality while rendering off the main thread, and main-actor code inside them traps there (build 18 crashed in `Entry.id`). `design-lint.py` enforces it (`isolated-identity`).

`scripts/design-lint.py` fails when feature code bypasses the design system:

| Rule | Catches |
| --- | --- |
| `raw-color` | `Color(red:…)`, `UIColor(…)`, `Color.blue`, `.foregroundStyle(.red)` |
| `raw-space` | numeric padding, spacing, radii, frame sizes, and stroke widths |
| `raw-font` | `.font(.system(size:))`, custom fonts |
| `raw-motion` | animations that are not `Theme.Motion` |
| `emoji`, `exclamation`, `title-case` | copy that breaks the Repowire voice |
| `isolated-identity` | an `Identifiable`, `Hashable` or `Equatable` type not declared `nonisolated` (whole app) |
| `exact-text` | a `Text`, `Button`, `Label` or `LabeledContent` value showing a name, host, path or id without `ExactText` (menu items, `.tag(`, excepted) |
| `zxx` | `typesettingLanguage("zxx")` outside `ExactText` (whole app) |

Tokens live in `ios/Repowire/Design/Theme.swift` and mirror [Design system](design-system.md): warm-paper neutrals, one cobalt accent, a 4pt grid, 10pt control and 14pt card radii, monospaced type for technical chrome (peer names, ids, timestamps, eyebrows). Add a token instead of a literal.

`ScreenshotTour` (in `--full`) also checks consistency across variants: it captures every screen in light, dark, and accessibility-large text, and `contact-sheet.py` lays them out as `ios/build/design-review/index.html` with screens as rows and variants as columns, so a screen that drifts in one variant stands out.

Agent threads use `EndScrollPosition` to select an explicit newest-message target before writing the scroll position. Measured content that fits targets its inset-adjusted origin; overflowing or unmeasured content keeps the bottom edge. Geometry publishes these facts without rewriting requests. The existing reading, following, initial-load lifecycle, and question-ID navigation remain unchanged.

A name, host, path or id is shown with `ExactText` (`Design/Components.swift`), never a plain `Text`: it never gains a hyphen the text doesn't have, and VoiceOver reads it in the user's language. It sets the "zxx" typesetting language, which has no hyphenation, and gives VoiceOver an `accessibilityRepresentation` in the user's language, because SwiftUI otherwise hands "zxx" to VoiceOver too. Prose stays a plain `Text` and hyphenates as its language does; a markdown block that holds code goes through `ExactText` whole, links and selection included.

Text the user types goes in `WrappingTextView` (`Design/WrappingTextView.swift`): the composer through `MessageField`, a single value such as the relay URL through `WrappingField`. It wraps instead of scrolling sideways, its placeholder wraps too, and it never adds a hyphen, so a host, path or id typed at the largest sizes reads exactly as typed. Hyphenation is refused at the text layout manager, not by language, so VoiceOver's voice is unchanged.

`TypesettingTests` launch with `-speechAudit`, a debug-only element whose value, read, lists every label VoiceOver would speak in the "zxx" (no language) voice. SwiftUI puts a Text's typesetting language on its label, so `typesettingLanguage(zxx)`, used to stop hyphens, also changes speech; the audit must stay at "zxx: 0". The app also keeps a trace of taps it handled, each step with the seconds since the first (About's action and its sheet appearing, for a tap that once opened nothing on CI, #1344; the open pill's aim and re-aims, and a subagent row's fold and its run appearing, for taps that once showed no effect, #1384); a test that waits on a tap's effect prints it (`app.trace`) when the effect does not come. Every UI test's app keeps it: `fixtures()` launches with `-traceTouches`, which installs a receipt on the app window that notes each touch it gets, where it landed and the type of view it hit, and a read-only `debug.trace` element, one point in the corner that takes no touch, which carries the trace (`app.trace`). The receipt claims no touch and delays none. Any failure in a test whose app is up prints the trace (`TraceOnFailure` in `Support.swift`), so a tap that shows no effect in any test says where it went. To read a lost tap from the trace: no touch means the touch never reached the app, a touch on the wrong view is a hit-test problem, and for Reply, "chat missing" means the environment was missing, while "chat there" with no "Reply chip shown" puts the fault in the composer's state (#1384). Only `-speechAudit` adds the probe, the tap target below. A tap on the same element (`cueFixtures()`) is a test's cue to the fixtures: `-trickle`'s six notes from the orchestrator start on it, not when the thread is first read. Started on the first read, they were all in before a slow runner had scrolled up to watch them arrive (#1352). With the probe, the pairing fixture's computer answers on the cue too, so the test sees the waiting screen for as long as it looks: on a 1.5 s clock, a slow runner's first look came after it had gone (#1383). The rule: a fixture state a test must see is held until its cue, never ended on a clock; states a test only waits past (a send read, a reply arriving) can stay on one. A cue that comes before anything waits is kept for the next wait, so a test sends one cue per state it waits on: an extra cue before a pairing would skip its waiting screen. The element is a 44-point target at the leading edge, mid-screen, since XCUITest on iOS reaches an element only by a touch and a 1-point view never got one. It sits in a window of its own above the app's that passes every other touch through, so a tap reaches it over a sheet. `-manyAgents` adds 60 agents to the fixtures, for measuring the agent list.

`AccessibilityAuditTests` run Apple's accessibility audit on every screen in light and dark: contrast, hit regions, element descriptions, and clipped text. Exemptions are explicit in the test and each states its reason: text under translucent bars, disabled controls, the system search field, hostnames read as written, and Dynamic Type sizing, which the large-text screenshot variant checks instead.

### Rendering screens without a simulator

Debug builds take `-fixtures -tourScreen <screen> -tourOut <name>` (`home`, `inbox`, `peers`, `peer` with `-tourPeer <name>`, `jobs`, `settings`, `onboarding`; add `-onboarding` for the last, `-tourAnchor top` to open a conversation at its start). The app opens that screen, draws its own window, writes it to stdout as `TOUR <name> <base64 png>` and quits (`Repowire/App/DesignTour.swift`). On an Apple silicon Mac the app runs as "Designed for iPad", so a design review needs no simulator: build for `platform=macOS,variant=Designed for iPad` with a development profile that includes the Mac, wrap the product as `Repowire.app/Wrapper/Repowire.app` with a `WrappedBundle` link, register it with `lsregister`, then `open -g -n -W --stdout <file> Repowire.app --args …` and decode the line. Stdout rather than a file, because the app's sandbox container is not readable from outside without a privacy prompt.

### Live client check

`ios/scripts/live-client-e2e.sh <peer_id>` runs the app's own client code (RepowireKit, through `ios/LiveE2E`) against the live relay and daemon in `~/.repowire/config.yaml`, before every TestFlight build:

- `image`: uploads a JPEG the app's way (`POST /attachments`, then the ask with `attachments` and an `[Attachment: path]` line) and waits for the daemon's trace to show it delivered;
- `notify`: a notify is accepted;
- `roundtrip`: an ask is delivered, acked by the recipient and closed in the daemon's trace, which is what clears "Waiting for a reply" in the app; it also reports whether the message reached the recipient's transcript (a message that arrives mid-turn never does, so the app shows what it sent from its own record);
- `nudge`: an ask the echo peer leaves open (no `[e2e]` mark) shows open in the daemon's wire view, which the app reads for Sent, Delivered and Not answered yet; a nudge is accepted and a second one within 10 minutes is refused;
- `resync`: the live stream is cut mid-thread and a message is sent while it is down; the gap is recovered from `/events?since=` the last seen id, and the thread re-fetched and merged by turn id has no repeated turns and stays in order;
- `stream`: holds the app's live stream for 70 s (`E2E_STREAM_HOLD`) and reports how and when it ended, then checks a reopened stream delivers; a proxy in front of the relay may cut streams on a timer, which the app reopens quietly;
- `since`: a stream resumed from the 5th-newest event id replays only what followed it, not the daemon's whole window;
- `provenance`: every user turn in the target's transcript carries the daemon's `provenance`, with a count by sender kind and how many are verified;
- `messages`: the daemon's record of what the human sent the peer lists, and bodies read back;
- `paging`: transcript pages are each older than the last.
- `frontdoor` (rehearsal daemons only, named explicitly): `POST /conversation` refuses a send in the every agent view while there is no orchestrator (409), sends to an agent as the human's item with surface `app`, returns the first result marked `duplicate` for a retry with the same key, sends from the every agent view to the orchestrator, and answers an agent's open ask with a reply from that view;
- `forward` (rehearsal daemons only, named explicitly): `GET /conversations` offers `capabilities.forward`; an agent's open ask is forwarded to a second agent and comes back `delegated`, out of the inbox's needs-reply; a message of the human's own is forwarded and comes back `sent`, quoted ("Forwarded from") in the second agent's conversation, with its outbound `state` where the daemon offers it;
- `machines` (a rehearsal relay with two daemons only, never the hosted relay with a real key): the registry lists home first; another machine's agents load only through `X-Repowire-Machine`, with `circle_shared` false on a tmux session's circle; spawn config and `POST /spawn` reach that machine; an unknown machine is `machine_offline`; with `E2E_STOP_HOME` and `E2E_START_HOME` (commands that stop and restart home), home answers `home_offline` naming the online machines while the other machine's agents still load. Run it against a local relay (`repowire advanced relay start` with `REPOWIRE_RELAY_STATE_DB`, a key from `POST /api/v1/register`) and two daemons with different hostnames, for example containers: `repowire-e2e <relay> <key> none machines`;
- `conversation` (rehearsal daemons only, named explicitly): registers an agent of its own and holds its socket, has it ask the human, sends the human's notify and ask, answers the ask by a reply with `in_reply_to`, then reads `GET /conversation` at every zoom, `around`, `peer=*` and `GET /conversations`, checking placement, the answer folded under its ask, and that `open_asks` matches the inbox's `needs_reply`.
- `reply`: a notify that replies to the target's newest message carries `in_reply_to`, and the daemon's record keeps the link (schema 22).
- `share`: a read-only share link to the target's conversation through the daemon's `/shares` (as the app's Share link makes it), with its expiry, then revoked.

Point it at a disposable echo peer: spawn a session told to `reply` to every message that starts with `[e2e]`, run the check, then retire the peer. With `E2E_SELF_ACK=1` the check acks on the target's behalf, for a target that is your own session. Before a daemon switch, it can run straight at a rehearsal daemon instead of the relay: `E2E_URL=http://127.0.0.1:<port> E2E_BEARER_FILE=<that daemon's auth token file>` sends the token as `Authorization: Bearer`. Anything that sends as the human or answers the human belongs on a rehearsal daemon: against the live daemon, the human's real inbox and Telegram receive it, so run only read checks there. On a rehearsal daemon the target `standin` registers an agent of the check's own and holds it online for the run. Run `images notify roundtrip nudge stream since messages reply` against it with `E2E_SELF_ACK=1` (`image` waits for a delivery receipt, which only a real agent's hook sends); `ask` and `resync` need a real agent, `provenance`, `dump`, `order` and `paging` its transcript, and `share` the relay.

### CI and the full run

CI checks a PR in about five minutes: `.github/workflows/ios.yml` runs `check.sh --smoke` (lint, the app build, the RepowireKit tests and `SmokeTests`: launch, Chat, Agents) on every PR that touches `ios/`. The package tests run on the simulator through the `RepowireKitUnitTests` target, which builds `RepowireKit/Tests` in the app's project, so RepowireKit compiles once for the app and its tests. There is no build cache: a fresh checkout recompiles everything regardless, and restoring one cost minutes. The hosted macOS runner varies about twofold, so the check takes 6 to 12 minutes and the job stops at 20. The test step stops first, at 15 minutes (the full suite's at 165 of the full job's 180): GitHub keeps no log of a macOS job cut off at its own limit, while a step cut off at its limit keeps its log, and the result bundle upload after it still runs. A new push cancels the stale run. Each merge to main that touches `ios/` runs the same smoke check (the `smoke` job); a red one opens or comments on the issue "iOS smoke check fails on main".

The UI flows, the accessibility audit and the screenshot tour are not part of a PR's check. The same workflow runs `check.sh --full` on main nightly at 03:00 UTC (the `full` job, up to 180 minutes), after a small Linux job (`changed`) checks that `ios/` changed since main's last full run that ran; a quiet night spends no macOS minutes. It ran after every merge until about forty 90-minute full runs a week contended for the hosted runner. It keeps the contact sheet as the `ios-design-review` artifact. A red run on main opens the issue "iOS full check fails on main", or comments on it if it is open, with the run, every merge since the last green full run with a link to its PR, and its `FAILED` lines; to narrow the range, push a suspect merge to a branch (`git push origin <sha>:refs/heads/bisect-<sha>`) and dispatch a full run on it. A full run that no runner took (cancelled with no steps: macOS runner capacity, #1359) is not a red run: a small Linux job says so on the issue "iOS full check not run on main", and the next night's run, or `gh workflow run ios.yml --ref main`, tests the merges. The job stays on `macos-26`, a standard runner that is free on a public repo; a larger runner is billed even there. The runner has 7 GB, so after booting the simulator CI turns off the services the tests never use (`ios/scripts/trim-simulator.sh`: the wallpaper and widget hosts, Siri, Health, Mail, News and a few more) and reboots it, about 65 seconds. A service another one still calls stays on: with sleepd off, mobiletimerd and SpringBoard retried it in a tight loop that took 3.5 cores at idle, so the script fails if the rebooted simulator logs more than 50,000 lines in 20 seconds at rest, and names the loudest processes. That leaves about 1.8 GB in the simulator instead of 2.6 GB. The script fails if the wallpaper host still runs afterwards, which would mean a new runtime moved the jobs and the trim no longer takes. It catches a break up to a day after the merge, so run `check.sh --full` locally as well, and dispatch a full run on the PR's branch (`gh workflow run ios.yml --ref <branch>`) when it changes UI tests, `UIWait` or `Support.swift`, or list and scroll layout, or when a reviewer asks:

- before merging a PR that changes screens, with its result line (`N passed, N failed, N skipped`) and the contact sheet's path in the PR body. Under the result line, `FAILED` names each failing test, a timeout included. Account for every one of them: a hung test's log line reads "exceeded", not "failed". If the failing tests named don't add up to the count, or the run failed with none named, the check stops with `UNACCOUNTED` and the result bundle's path;
- before any TestFlight build, once with the defaults (iOS 27.2) and once with `IOS_SIM_OS=26.5 IOS_SIM_DEVICE="iPhone 17 Pro"`, the iOS CI's checks see.

Before each iOS release, start one full run on the shipping toolchain as well: `gh workflow run ios.yml -f toolchain=xcode-27` (the Xcode in `ios/Config/shipping-xcode`, 27.2 today; iPhone 17 on iOS 27.2, the `xcode-27` runner). It is not a gate: it opens no issue, and if no runner takes the job (it is cancelled with no steps after about 15 minutes), say so in the release notes rather than wait. CI's PR and merge checks run on an iPhone 17 Pro simulator on iOS 26.5, the newest release of the deployment target's line. Each test has a 300-second allowance (the tour asks for 1200) and the log prints every test as it starts and ends, so a stall fails within minutes. Judge the look from `ios/build/design-review/index.html`, since a "Designed for iPad" render on a Mac is not what an iPhone draws.

### Taste

Taste is reviewed against the contact sheet, not asserted in code. Score each screen 0 to 2 on every criterion. A screen passes at 14 of 16 with no zeros. Record scores and fixes in the PR.

| Criterion | 2 means |
| --- | --- |
| Purpose | The screen's main job is the most prominent thing on it. In Chat, what needs you comes first. |
| Hierarchy | Weight, size, and spacing make the reading order clear without help from color. |
| Restraint | One accent, used only for primary actions, selection, and links. Status colors only for status. |
| Rhythm | Spacing follows the 4pt grid. Related things are closer together than unrelated things. Edges line up. |
| Type | System text for prose, mono for identifiers. Large text wraps instead of truncating the important parts. |
| Feedback | Every action responds on press, shows progress while busy, and shows an inline error when it fails. |
| Wayfinding | You can tell where you are, what is tappable, and how to get back. Empty states say what to do next. |
| Platform | Native navigation, lists, search, and sheets. Nothing a native app would not do. Dark mode reads as warm dark, not inverted. |

## Onboarding mark

The onboarding screen shares the relay landing page's dotted R and its one-time orb-to-mark reveal (`Repowire/Design/RelayMark.swift`). The dots are generated from `relay-native/assets/landing.html`; after changing the landing mark, run `ios/scripts/mark-dots.py`. Until the Go relay is removed, copy the change to `daemon-go/relayserver/assets/landing.html` too; CI checks the two match.

## Push notifications

The daemon decides what deserves a push and the relay sends it. See [Relay](../operate/relay.md#push-notifications) for relay configuration. In the app, notifications are requested from Settings, not at launch, and APPROVAL and QUESTION notifications can be answered from the lock screen.
