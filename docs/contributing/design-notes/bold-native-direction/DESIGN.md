---
name: Repowire work-first canvas — proposal study
description: Artifact-specific record of the built three-screen direction; pending user acceptance, not shipped app policy.
colors:
  page: "#fcfbfa"
  surface: "#f0efed"
  ink: "#171716"
  muted: "#64615a"
  line: "#dedcd7"
  accent: "#2c54dd"
  selection: "#edf1ff"
  success: "#1a7349"
  danger: "#b83528"
  dark-page: "#080809"
  dark-surface: "#232325"
  dark-ink: "#f4f3ef"
  dark-muted: "#b1afa9"
  dark-line: "#353536"
  dark-accent: "#9cafff"
  dark-selection: "#242c45"
  dark-success: "#65c494"
  dark-danger: "#ee8d83"
typography:
  headline:
    fontFamily: '-apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif'
    fontSize: "38px"
    fontWeight: 730
    lineHeight: 1.1
    letterSpacing: "-1.35px"
  body:
    fontFamily: '-apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif'
    fontSize: "16px"
    lineHeight: 1.54
    letterSpacing: "-0.12px"
rounded:
  control: "9px"
  run: "12px"
  question: "16px"
  composer: "18px"
spacing:
  compact: "8px"
  control: "12px"
  surface: "16px"
  reading-inset: "22px"
components:
  decisive-action:
    backgroundColor: "{colors.ink}"
    textColor: "{colors.page}"
    height: "44px"
  selected-run:
    backgroundColor: "{colors.selection}"
    rounded: "{rounded.run}"
  composer:
    backgroundColor: "{colors.surface}"
    rounded: "{rounded.composer}"
    padding: "12px 9px 7px"
---

# Design record: proposed work-first canvas

## Overview

**Creative North Star: “A work-first canvas.”**

This records the implemented local [study](study.html), not a canonical design system for the shipping app. Tokens describe this artifact only; they are not permission to migrate native components. The direction remains pending user acceptance. Root PRODUCT.md and application files remain outside this record's scope.

The bolder change is composition: actual questions lead Inbox, agent prose reads directly on the conversation canvas, and Jobs puts recorded outcomes before technical metadata. Strong native titles, compact identity rows, quiet tonal controls and a persistent composer make the three screens related without turning them into identical card layouts. System typography is an intentional native constraint.

Source authority: [brief](brief.md), [direction contract](direction-contract.md), [README](README.md), [provenance](provenance.json), and built study.html/study.css/study.js. Base is `7a0266db`. Official rollout notes identify November 19, 2026; current official Home, More and expanded-composer illustrations were retrieved December 5, 2026. Their creation dates are unknown, so they are not proven launch-day captures. These dated observations motivate anchored controls and labeled destinations, not copied capabilities or tabs.

Two visual QA rounds are complete. The independent finish assessment reported ACCEPT after all three accessibility/feedback fixes were resolved; the image-date qualification is visible. That is the supplied artifact finish status, not native validation or user acceptance. This documentation pass adds no QA or polish.

## Colors

**The Ink Leads Rule.** Ink supplies titles, content and decisive action fills; cobalt identifies actions and selection. It does not become a decorative page wash. Soft selection distinguishes the chosen recorded run; subtle lines organize compact rows and disclosure boundaries.

Warm page and quiet surface neutrals distinguish reading space from questions, human messages and controls. The dark palette preserves those roles with a near-black canvas and lighter action tint rather than merely inverting an image. Green and red accompany explicit state words and symbols; neither independently establishes success, failure or identity. The neutral study-board surround is presentation scaffolding, not proposed app chrome.

## Typography

The frontmatter records the default Inbox title and agent-prose roles. Conversation's identity title is smaller (25px, line height 1.2, tracking −0.7px); Jobs' responsibility title is prominent (36px, weight 680, line height 1.03). Inbox decision text (21px, weight 650) and run output (21px, line height 1.35) sit between titles and body. Identity names are compact and strong; secondary machine/state/time captions usually use 11–12px in this HTML study.

**The Native Type Rule.** Retain system typography and role hierarchy when interpreting this proposal for iOS. The browser font stack and pixel sizes are observations, not a SwiftUI text-style specification. The larger-text toggle scales selected reading roles by 1.23; it does not scale every caption or prove Dynamic Type support. Long identity names wrap; the larger message-preview treatment removes its default two-line clamp.

## Layout

Inside each phone, fixed identity/navigation/control regions frame an independently scrollable content area. Typical content insets are 22–23px; question interiors use 16px and related controls use compact 7–12px gaps. Dense identity and metadata remain subordinate without being removed. Primary interactive controls generally provide a 44px minimum browser target; that expresses a 44-point native intent rather than certifying native targets.

Inbox flows from connection and title through All / Needs you / Unread filters, questions, messages and directory access. Conversation separates identity, viewing scope, prose, actual recipient and draft. Jobs flows from responsibility and compact next-schedule context to latest or selected recorded run, newest-first retained history and disclosure.

The presentation board compares three columns with 30px gaps, tightening below 1050px. At 760px and below it shows one phone with an explicit preview-screen switch. Phone frames are normally 790px tall, 800px at the intermediate breakpoint and 840px on wide boards. These frame sizes and breakpoints serve comparison, not native device layout requirements. Bottom navigation retains four labeled destinations: Inbox, Conversation, Jobs and Agents; Agents is represented by a local directory dialog rather than a fourth designed screen.

## Elevation & Depth

**The Content Plane Rule.** Agent prose and routine rows stay on the page. Tonal surfaces contain a decision, human message, selected control or composer; borders separate history and metadata. No decorative glass, gradients or stacked page-wide cards establish hierarchy.

The phone's soft external shadow belongs to the study board. The local dialog and transient notice use stronger shadows to separate temporary overlays. Those browser overlays illustrate inspection and feedback; they do not prescribe a native sheet implementation.

## Shapes

Soft rounded rectangles distinguish grouped work and controls. Questions use the question radius; the composer uses the larger composer radius. Human bubbles use 15px corners; compact answer buttons use 10px corners. Avatars are initial-bearing rounded squares, not portraits. Circular icon targets and the circular send anchor contrast with the horizontal composer. Phone-frame corners are illustrative device framing, not an app surface token.

## Components

**The Recipient Boundary Rule.** Viewing scope sits above reading content; the actual recipient sits immediately above the draft. In this example both name Orchestrator, but they remain different concepts. Recipient inspection is read-only. Authoritative peer/machine identity, attachment ownership, draft behavior and routing remain independent work under #929.

Inbox filters expose pressed state and switch local synthetic question/message groups. Proceed and Hold return an explicit prototype-only notice; they send and approve nothing. Directory inspection keeps name, machine and textual state together. Connection and status examples are illustrative, not live presence.

Conversation distinguishes a filled human message from unboxed agent prose, with quiet progress context and copy affordance. Copy and attachment controls explain their local boundary. Submitting the draft preserves it and reports that no message was sent; an empty draft receives different feedback. No clipboard, upload, routing or send capability is exercised.

Jobs exposes Running, Completed and Failed selections with pressed state, words and symbols. Selecting a retained run updates its date, state, report qualifier and details; older selection changes the heading to “Selected recorded run.” Completed means an illustrative agent final report, not independent verification. Equal history-item spacing conveys neither elapsed time nor missing runs. Retention, attempts, opaque pagination cursors, lazy results, cron/UTC semantics and identifiers keep their existing meaning. “Load older” explains the boundary without fetching.

Selected navigation/filter/run controls have explicit semantic state. Browser focus uses a visible 3px cobalt outline with 3px offset. The dialog has a labeled title and close action; notices use a polite status region and expire after 6.5 seconds. Switching preview screens clears old notices. Only panel appearance animates (180ms ease-out) when reduced motion permits. None of this establishes native VoiceOver, keyboard, scrolling or navigation correctness.

If accepted, the small implementation sequence is shared native title/chrome/surface/control hierarchy first; conversation reading and composer treatment after the recipient/draft boundary is settled by its owner; then Jobs as another use of the grammar. Preserve existing identities, actions, status and retained-history semantics. Each implementation slice needs separate scope and proportional native evidence.

## Do's and Don'ts

- Do give questions, readable work and recorded outcomes the strongest hierarchy.
- Do keep real agent identity, machine context, recipient and textual state legible.
- Do preserve four labeled native destinations, native system type and existing semantics.
- Do treat dark and larger-text modes as illustrative previews requiring later native validation.
- Don't infer proactive suggestions, model selection, pinning, analytics or a discovery platform from ChatGPT references.
- Don't collapse viewing scope into send destination or bundle #929 behavior work into this visual proposal.
- Don't present retained history as a complete execution ledger or completion as verified quality.
- Don't describe synthetic content as live data or compare fixture captures as a matched-data density benchmark.
- Don't treat this artifact, its finish acceptance or its tokens as approval to change or ship the app.
