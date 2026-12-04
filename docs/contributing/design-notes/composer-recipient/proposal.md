# Keep the actual destination visible while writing

Planning only. Source pin: `4a7baf9a` (main when this artifact worktree was created). No app, routing, picker, API, scroll or #923 row changes. The accompanying [interactive study](study.html) is a source-informed design illustration, not a SwiftUI capture, usability result or accessibility certification.

## The decision the person needs to make

Before pressing Send: **who receives these words?** The Conversation header answers a different question: **whose activity am I reading?** “Every agent” is an aggregate viewing scope. It is not broadcast delivery. Today the only ordinary-composition destination cue is an empty-field placeholder, which disappears while typing. Source establishes that loss of visible context; no observed mis-send is claimed.

Use the existing native visual language: warm paper/true-black surfaces, cobalt primary send, system text, the existing glass composer and native navigation. Keep the header/picker and Direct / Chatter / All unchanged. Do not import Slack's channel layout or its broader-distribution checkbox.

## Smallest proposed UI

Add one persistent, read-only destination line immediately above the existing input pill, within `Composer`'s current bottom safe-area content. Use a footnote text style, muted “To”, medium-weight readable agent name, and canonical machine context when remote or needed to disambiguate. Example: **To Orchestrator** or **To Backend · build-box**. It stays visible when the field is empty, typed into, focused, growing to six lines, or carrying files. No chevron, new tap target, avatar, target menu or status dot.

For a written answer to an open question, reuse the current reply-context row rather than stack a second identity line: **Reply to Docs · build-box**, with the existing dismiss action. For attachments that switch the effective branch back to a message, the line must say **To Docs**, not claim it is answering the question. Preserve the selected question/dismiss semantics; an implementation must make any existing reply-caption text agree with the effective branch. A quote reply sheet keeps its existing Reply navigation and original-message preview, and gains **To [the resolved sheet peer]** above the field. Quote/thread association is distinct from recipient identity.

At accessibility sizes the destination wraps naturally, with the machine on a second line if needed. Do not squeeze it into a one-line ellipsis or invent a fixed-height inset. Expose the full destination as one text accessibility element before the input; retain separate Attach, existing reply dismiss and Send elements. This adds no focusable control or announcement on each keystroke. An actual target identity change may merit one concise announcement after focus/context behavior is verified, not a stream of notifications.

## Destination truth: source contract

| Situation | Existing resolution / action | What the proposed line may say |
| --- | --- | --- |
| Every agent, Direct or Chatter | `ConversationTab.recipient` uses `model.orchestrator` | To the **resolved** orchestrator's readable name; never “To Every agent” or “Send to all”. |
| One agent selected | `model.peer(id: feed.peer)` becomes `Composer.peer` | To that resolved peer, with needed machine/name discriminator. |
| Pushed agent thread | `ConversationView` supplies that peer | To the peer passed to the composer. The navigation title is not a substitute while the keyboard is open. |
| Open-question written answer, no quote/files | `Composer.replying` is true; `model.answer(replyTo, text:)` uses item/correlation identity | Reply to the question's origin, using existing readable naming/remote identity. Do not label a normal message endpoint as the answer endpoint. |
| Files on that same draft | `replying` becomes false; `model.send(..., to: peer, attachments:)` | To the composer peer. Do not keep a mode label that claims the question was answered. |
| Quoted reply from aggregate view | `ConversationTab.replyPeer` first resolves the item's peer; then the current recipient fallback. `ReplySheet` passes its resolved peer to Composer | To the **resolved sheet peer**, not the aggregate header or the quoted author's name inferred from text. Preserve current fallback/link semantics; do not silently “correct” routing. |
| Inbox Reply | Existing handoff opens the originating peer's conversation / reply sheet | Follow the peer actually passed after the handoff, not the Inbox's viewing filter. |
| More than one orchestrator | `model.orchestrator` uses a saved matching peer ID, otherwise the first roster-ordered candidate. `orchestratorNeedsChoice` does not guard ConversationTab composition | Show the actual selected/fallback candidate. Do not add a new choice requirement or claim the aggregate composer waits for a pick. |
| Offline peer | Composer still permits sends; existing text says it waits until the peer returns | Keep destination and existing waiting sentence. Offline is not a reason to hide identity, promise delivery now, or introduce a new disabled-send rule. |
| Remote peer | Address is `peer.address`, or the daemon's remote mapping; machine context uses `machineName`, not a hostname assembled into an address | Name + canonical machine. Do not expose `remote:` keys/UUIDs or derive addresses from display names. |
| Known remote identity, missing address | Existing delivery fails loudly as unaddressable; this proposal changes no validation or Send eligibility | Keep the known destination. Reuse a truthful missing-address warning/error; do not substitute home/orchestrator or imply the draft can be delivered. |
| Missing name, known remote mapping | Existing naming yields “an agent on [machine]” | Preserve that honest fallback, not a fabricated name or peer ID. |
| Roster not read yet | `model.hasReadPeers` is false; a nil recipient is not evidence that no orchestrator exists | Keep input absent. During an active initial read, an optional explanation may say “Resolving recipient…”; if the read fails, retain the existing connection error rather than presenting endless progress. No new load state or polling. |
| No orchestrator after a successful roster read, or selected peer unavailable | Current recipient is nil and no Composer is mounted | Proposed small passive explanation in the existing bottom region: “No orchestrator available. Choose an agent above to write.” For a vanished selected peer: “This agent is unavailable.” No fabricated disabled input or new recipient picker. |
| All zoom | ConversationTab mounts no Composer | Keep it read-only. Do not add an input or destination line to suggest a send action exists. |

The line should be derived at the Composer action boundary from the same effective `replying`/`replyTo`/`peer` values used by `send()`, not by duplicating the aggregate view's recipient resolver. Prefer a small local presentation calculation; no routing abstraction or new state machine is justified. Missing identity must remain honest. API acceptance, attachment upload progress, offline waiting and eventual work success are separate facts; this text promises none of them.

## Typing and drafts: unresolved behavior, not a design promise

`Composer.draftKey` is `draft.[peer.peerId]`; text is loaded in `onAppear`, then saved on text changes. ConversationTab can change its resolved peer without an explicit `.id(peer.peerId)` reset on Composer; attachments are held by the parent. Source review therefore does **not** establish that changing scope, a roster fallback, or an orchestrator choice while typing preserves destination-bound text/files correctly. A UI line must reflect the current actual send destination even then. Freezing the old name while Send uses a new peer would be false.

Do not quietly fix draft lifetime, freeze routing, move attachments, clear a real draft, add a confirmation/picker, or promise safe retargeting in this slice. Before implementation is called ready, exercise the existing transition with a throwaway fixture and inspect both payload destination and text/files. If it reveals a routing/draft correctness defect, split that owning-layer issue and review the scope rather than disguising it in recipient copy. Existing #911 reading/keyboard semantics, #916 restore/retry semantics, and Reply handoff remain authoritative.

## Reference evidence and what transfers

The UX owner inspected returned Mobbin sequence previews for [Slack's four-screen thread-reply flow](https://mobbin.com/flows/b5eaf7fb-fb4b-4e2e-aeeb-c18903a98aff?tab=screens): [Reply action sheet](https://mobbin.com/screens/512c983c-9998-43d2-acbe-aa852485ee79), [typed thread draft](https://mobbin.com/screens/98614fda-5468-4e32-a175-50bf0728f9c4) under Thread / #product-updates with unchecked “Also send to #product-updates”, and [posted reply](https://mobbin.com/screens/b15bdfac-ad73-4ea4-afc5-67d71fd4df08) beneath its parent. Those are peer-supplied observed sequence states, not new firsthand/live interactions in this lane; notification recipients and all intermediate taps were not established.

Transfer the durable distinction between **where I am reading** and **where this draft goes**, and keep destination context near the act of writing. Do not transfer channel distribution options, a sidebar, a target picker, broadcast semantics or a requirement to choose an agent. Gmail's [documented To field](https://support.google.com/mail/answer/2819488?co=GENIE.Platform%3DiOS) is a useful address-cue comparison, not a reason to turn this into an email form. Repowire already has one resolved destination; the proposed text reveals it.

## Implementation boundary and later proof

Likely native scope: `Composer` presentation (one effective destination line, replacing duplicate reply identity), plus a passive nil-recipient explanation at the existing ConversationTab mounting boundary if approved. No header changes, new picker, new endpoint/field, target resolver, draft policy, offline send rule, shared scroll policy or #923 row work. A new line changes intrinsic composer height; preserve its current safe-area ownership instead of compensating with offsets, timers or scrolling. Scope the future rendered checks to ordinary typing, remote/duplicate names, reply/attachment branch, offline/missing recipient, long names and largest text, plus visible short content through keyboard appearance. Existing accepted tests should be selected proportionately, not automatically repeated in full.

Before a later native dispatch, freeze the approved implementation, independently review source, compile app/UI targets, then agree one consolidated affected selection. Any payload checks use FixtureMesh or rehearsal only, never live human traffic. No native run, app edit, merge or upload was performed for this proposal.

Source anchors at `4a7baf9a`: `ios/Repowire/Features/ConversationTab.swift` (`recipient`, `replyPeer`, composer mounting); `Composer.swift` (`replying`, `send`, `draftKey`, placeholder and offline sentence); `ConversationView.swift` (`replyTarget`); `MessageMenu.swift` (`ThreadReplies`, `ReplySheet`); `App/AppModel.swift` (`orchestrator`, naming, remote address, `answer`/`send`); `Design/Theme.swift` (incumbent native visual authority).
