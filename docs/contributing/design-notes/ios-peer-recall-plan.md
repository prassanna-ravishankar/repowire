# Native peer recall: first slice plan

Plan only, 2026-12-05. Source baseline `072b24fbd752f00d7a7f6aa8e7779e31a252646e` (Agents B merged). No implementation, native run, live human traffic or release change. Happy journey-map opportunity 1 motivates continuity of navigation, not a new search engine or design language.

## Recommendation

Add **Search history** to the existing pushed agent conversation's About screen, opening a native read-only history/search destination inside **AgentInfo's existing sheet NavigationStack**. AgentInfo already owns medium/large sheet detents; present recall at its large detent through normal presentation selection, not a new nested sheet or live-thread navigation rewrite. Reuse the current native List, searchable field, standard text detail and theme. Keep the peer's canonical name and machine visible. Do not add another Agents search field: its existing search filters agents/work, not transcript content.

The useful first question is “Where did this agent discuss this fix?” A submitted query searches that one peer on its owning machine using the existing daemon route. Selecting a result opens the exact returned full item in a read-only detail with role, date, session reference and available source context. Back returns to the retained query/results/selection, then AgentInfo; Close returns to the original live thread. No result resumes a session, sends, marks an inbox item read or changes the composer target/draft.

## Existing contracts and limits

- `daemon-go/hub/routes_history.go:43–47`: authenticated peer timeline, timeline/search and transcript routes already exist. `historyPeer` first resolves the registry peer, then optionally resolves a session binding. A removed peer returns 404 **before** durable binding lookup; a retained binding alone cannot make its history readable. The first slice exposes only currently addressable registered peers, including offline peers if the daemon still retains their record. It does not advertise archived/deleted-peer discovery.
- `routes_history.go:881–949`: timeline returns up to 100 latest items by default (max 500), with history status/backend/message and runtime/Repowire session metadata. Search uses the merged timeline, searches item text, returns newest matches (default 20, max 100), full item plus supplied snippet/cursor/target_id. There is no search pagination, total-match count or arbitrary target-neighborhood route. The UI says “Up to 20 matches”; it cannot say that every result or every machine was searched.
- Search may return live-window matches while local history is unavailable/unsupported. `degraded` and `history_status` distinguish this from complete history and from zero matches. Transport/auth/offline/machine-mismatch failures are not “No matches.” Unknown future history status is shown conservatively, not decoded as available.
- Timeline item `id`, `kind`, `source`, session_id, turn_id, event_ids and provenance are server facts. Runtime user-event/history deduplication is explicitly heuristic (`timeline` around line 751); preserving a row reference is not proof of native runtime message identity. `legacy` sessions and delta groups can lack meaningful runtime-turn anchors.
- Native `MeshService`/`RelayAPI` already support machine-scoped transcript reads, but not timeline/search. `TranscriptPage` currently drops history status metadata, so an empty current conversation is not sufficient availability evidence for recall. Add dedicated response types rather than infer search readiness from existing turns.
- Web `PeerView.tsx:350–432` submits peer-scoped search, pins returned text, switches session and anchors a turn. Native need not copy web's live-thread mutation. A read-only returned-item detail is the smaller honest anchor until native has an explicit arbitrary-session thread contract.

## Exact navigation and identity

Capture a value scope at entry: an explicit owning-machine case (`home` with nil relay header, or `remote(id)`), canonical wire peer_id, display snapshot, and optional confirmed binding/runtime evidence. Home must be positively resolved as home; a missing remote route is not nil/home. Resolve remote aliases using existing AppModel peer resolution; never split an address or route by friendly name. RelayAPI `.on(machine)` sets the existing machine header. An absent remote route is unavailable, not home fallback.

Load the latest timeline once on entry. The initial request sends no session_id. Only when that unrequested response supplies both a concrete Repowire binding ID and runtime session ID can subsequent requests freeze that returned binding/runtime pair and carry session_id. `firstHistorySession` returns a binding runtime or the requested fallback, so an echoed requested ID is not confirmation. `loadHistory` can use peer metadata while top-level runtime_session_id stays nil: retain unknown/mixed per-item sessions rather than infer a current session from the first item. Validate canonical response peer, history backend and the returned binding/runtime pair against the captured scope; explicit-session lookup can fall back by backend/path and does not by itself prove peer ownership. A response lacking the previously confirmed pair cannot silently keep claiming the old scope; on a change, show that the session changed and offer an explicit refresh into a new scope. If session identity is unknown, label it unknown and preserve per-item session facts. Do not invent a session picker or claim all historical sessions are covered. The existing backend's session selection remains authoritative.

Search runs on submit or explicit retry, not on every keystroke and never on a timer. Local request generation is keyed by machine/peer/session/query; cancel on scope change and discard late results by the same key. This is a small view-owned loading fence, not a cache/search framework. Preserve a prior response only with its original query and scope clearly associated; never relabel stale results as the new query.

A result reference retains scope + server item.id + source/kind/session/turn/event IDs. Use server IDs as opaque values, not the web DOM target_id. Reject duplicate/empty item IDs as ambiguous rather than firstMatch or display-name joins. A result detail's selected full item comes directly from the search response, so even a match older than the recent 100 items can be read without synthesizing a transcript cursor.

Only if captured machine/peer, session, item.id, source/kind, turn/event/provenance facts **and the returned text/tool payload** match, show the neighboring captured rows under “Recent context” and anchor the selected row by its exact ID. A reused item ID with evolved text/delta content is not a coherent join: omit neighbors and label the snapshot discrepancy. For an absent target show **“This match is outside the recent context shown here”** and the full matching item, with no fake neighbors or “jumped to conversation” claim. Do not construct base64 `before` cursors or page repeatedly hoping to find a target. The detail/back anchor belongs to this read-only recall navigation; live ConversationView scroll/follow/keyboard state stays untouched. No animation timer or delayed scroll repair is needed.

Display the supplied snippet as text. Do not interpret match.start/end as Swift UTF-16 ranges: the existing daemon computes byte-oriented positions and Unicode transformations need their own contract before exact highlighting can be claimed. Missing role/date/source/session are presented as unknown, never filled from another result. Tool output stays read-only and can reuse existing safe text presentation; no terminal execution, path fetching or HTML rendering.

Query and full result bodies live only in view-owned ephemeral memory. No UserDefaults, global index/cache, analytics, raw query/message/path logging, automatic clipboard or export. Dismissal releases this state; errors retain only safe actionable metadata. Fixtures are synthetic. This exposes no capability beyond the authenticated existing routes.

## States and coverage

| State | Native behavior |
| --- | --- |
| Available history, matches | Exact scoped results, role/time and snippet; open full returned item |
| Available history, no matches | “No matches in this agent's available history” |
| Degraded with matches | Keep useful matches plus daemon history-unavailable/unsupported explanation |
| Degraded without matches | “No matches in the available data”; retain the history limitation |
| Peer removed / route absent | Explicit unavailable message; no detached-history promise or auto-rebind |
| Remote offline / wrong machine / auth / timeout | Existing actionable MeshError copy, explicit Retry; never empty-success |
| Session changes / late prior query | Reject obsolete publication; explicit refresh, preserve original scope facts |
| Match outside latest context | Full exact match readable, adjacent context explicitly unavailable |

There is no mesh-wide fan-out in this slice, hence no fabricated global completeness. Machine-specific partial history is exposed. A future cross-machine index must separately define per-machine coverage and deleted-peer access.

## Proposed owned files

- New `RepowireKit/PeerRecall.swift`: response/item/reference value models preserving metadata, source/status and optional fields; no shared activity identity schema.
- `MeshService.swift`, `RelayAPI.swift`: two read-only machine-scoped timeline/search methods, URLQueryItem encoding and existing authentication/machine header. Default protocol compatibility may explicitly report unsupported, never return a silent empty successful search.
- `AppModel.swift`: only a narrow read facade resolving canonical peer/machine; no global recall state, refresh changes, send or draft changes.
- New `Features/PeerRecallView.swift`: view-owned scope/request state, native search/results/detail/back. Small local enum for states, no general projection framework.
- Existing `AgentInfo` in `ConversationView.swift:1347`: one navigation entry within its own sheet NavigationStack; do not crowd the Terminal/Info toolbar or change live thread IDs, landing/follow or routing. A mechanical extraction of the About body is optional only if required to keep its owner clear.
- `FixtureMesh.swift`: default-off deterministic per-peer recall response fixtures and explicit unsupported/offline cases. Preserve existing compact recipient, Agents/jobs arguments and records.
- New Kit transport/model tests and dedicated `PeerRecallTests.swift`; docs/use/features/ios-app.md and contributing guide describing coverage boundaries.

610 confirms main072b has Inbox/Conversation/Agents tabs and existing peer ConversationLink destinations unchanged. Their active status work touches no conversation route. Coordinate again on exact assembly if main changes. The shared activity-adapter researcher receives the opaque existing references/status contract; no parallel universal ID model is introduced here.

## Meaningful evidence before integration

Fast tests must verify actual URL query encoding (Unicode/reserved characters), owning-machine header and canonical peer path; model decoding of available/degraded/unknown metadata; empty versus failed response; duplicate-ID rejection; same peer/turn IDs on different machines; scope/session/query generation fences rejecting a deliberately late response; explicit requested-session versus returned binding mismatch; metadata-known but top-level-session-nil; and evolved same-ID payloads that must not inherit captured neighbors. These validate real boundaries, not copied getter logic.

Default-off fixture coverage should include: two same-friendly-name peers on different machines with colliding turn IDs; a search hit outside the latest 100-item window; a full long item with a stable exact ID and an in-window neighbor case; degraded live-only matches and zero matches; registered-but-history-unavailable, missing peer, remote offline and session replacement. No fixture constructor sends messages or reads a live daemon.

After source review, package/style/design and generic app/UI compilation, propose one proportional serial native gate (not yet authorized):

1. Open a real pushed peer → About → Search history; submit; select exact hit; verify full selected text and captured-neighbor anchor; Back retains query/selected row and returns to original peer without draft mutation.
2. Same-name remote peer, outside-window hit and long Unicode query/text; exact machine/session/item facts, explicit context limit, readable detail at named Accessibility size/dark appearance; do not claim whole content fits one viewport.
3. Availability fixture paths: degraded-match warning versus degraded-zero, then explicit offline/missing-peer failure and obsolete-response fence. Use deterministic stub completions, no sleeps/poll loops, no auto-refresh or fallback.

Native assertions require actual visible/hittable controls and result/detail identity before interaction, preserve screenshots/facts before failure, and keep read-only navigation separate from transport unit evidence. No live human messaging, session resume, attachment upload, service restart or simulator repair. Build31/status delivery remains independent. No implementation or dispatch follows from this plan alone.

## Deliberate omissions

No global search, new daemon engine/index, removed-peer recovery, arbitrary-session picker, guessed path/message joins, live-thread scroll mutation, resume/send action, copied Happy UI/code, broad design-language replacement or global history cache. A later Recent work surface must first establish durable detached-history access; it is not disguised as this small peer-recall slice.

## Independent plan critique disposition

Reviewer 6ce accepted the proportionate slice and required the session-confirmation, complete context identity/version join, explicit home scope and ephemeral-retention boundaries now recorded above. Source anchors: historyPeer backend/path fallback at routes_history.go:65–72; metadata selection in loadHistory:114–118; firstHistorySession:975. No implementation authorization follows from this plan review. Native Back uses retained navigation state; long content remains normally scrollable, never required to fit one viewport or repaired by offsets.
