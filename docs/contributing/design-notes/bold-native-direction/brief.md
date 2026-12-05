# A work-first canvas for Repowire

Proposal only. Base main `7a0266db`. No application, API, routing, analytics or release changes.

Prass asks for a stronger coherent direction, inspired by the recent ChatGPT redesign, beyond the subtle row refinements already shipped. The goal is clearer work, not more empty space or a copied navigation system.

## The direction

A generous reading canvas with a decisive foreground: strong native titles, flat compact rows, one quiet surface per task, and a persistent control area. Cobalt remains the action/selection tint; neutral ink carries the structure. Dark mode receives the same hierarchy. Native system type and labeled tab navigation are commitments, not shortcomings to decorate away.

- **Inbox / agent home:** identity, the actual question or message, then machine/status. Questions receive visual priority because they require a decision. The existing All / Needs you / Unread filters and agent directory remain recognizable; no invented ranking or global counts.
- **Conversation:** agent prose reads on the canvas instead of every turn becoming a large filled block. Your message retains a distinguishable bubble. A stable recipient line and composer establish the send boundary; viewing scope stays distinct. This presentation does not resolve draft ownership or alter routing; #929 remains independent.
- **Jobs:** the responsibility owns the title; its latest recorded run owns the body. Schedule metadata is compact, retained runs are selectable, and technical details remain secondary. Completion is a recorded agent report, not a quality guarantee. No analytics or inferred missing-run failures.

## Reference evidence

Official ChatGPT release notes identify the new mobile rollout on November 19, 2026. Current official help screenshots, retrieved December 5, show Home with restrained top chrome and a bottom composer, More with large labeled discovery tiles, and an expanded composer containing model context. Image creation dates are not supplied; these are current official illustrations of the new experience, not proven launch-day captures. No older Mobbin screenshot is presented as this rollout.

The transfer is stable access, deliberate hierarchy, and controls anchored to the task. Repowire keeps its four labeled destinations, multiple real agent/machine identities, question states and execution history. It does not gain a dot, pinning system, discovery platform, model picker or proactive suggestion engine by analogy.

## Proof and boundaries

Before images are real native fixture captures: row source `9e416b9a`, Jobs `2f48c082` in assembly `012a3d77`, conversation `8ade` production view. Relevant view blobs compare identical to this study's base. They are not an exact Build 30 tour. Conversation uses a fixed scroll fixture; proposed content is synthetic and cannot be compared as a matched density benchmark.

The HTML study demonstrates composition and local interactions only. Its dark/large-text previews are not native Dynamic Type, VoiceOver, keyboard, scrolling or navigation validation. No live messages or requests occur.

## Small first slice after design acceptance

First establish shared title/chrome/surface hierarchy in isolated presentation code, retaining current controls and density. Then apply the conversation prose/composer treatment after the actual recipient/draft boundary is settled by its owner. Jobs is the third use of the shared grammar. Do not bundle a redesign into the current behavior fix. Any implementation needs separate scope and proportional native evidence.
