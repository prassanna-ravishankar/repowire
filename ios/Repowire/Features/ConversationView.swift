import RepowireKit
import SwiftUI

/// Hashable navigation value for a conversation: a peer_id, never a name.
nonisolated struct ConversationLink: Hashable {
    let peerId: String
}

/// One conversation with a peer, built the way Messages is: the thread scrolls
/// under a floating composer, the keyboard goes away with a swipe or a tap, and
/// a button jumps back to the newest message. Home uses it for the orchestrator
/// (with its tab bar); Agents and Inbox push it (without).
struct ConversationView<Top: View>: View {
    @Environment(AppModel.self) private var model
    let peerId: String
    var isHome = false
    /// A question to bring into view, set by Home's "needs you" banner.
    var focus: Binding<String?> = .constant(nil)
    @ViewBuilder var top: Top
    @State private var turns: [TranscriptTurn] = []
    @State private var activityFocused = false
    @State private var older: String?
    @State private var loading = true
    @State private var loadingOlder = false
    @State private var loadError: MeshError?
    @State private var showInfo = false
    @State private var showTerminal = false
    /// What goes with the next message: owned here so a drop on the thread
    /// lands in the composer.
    @State private var attachments: [PendingAttachment] = []
    @State private var scroll = EndScrollPosition()
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @State private var atBottom = true
    /// You scrolled up yourself: stop following new messages until you return.
    @State private var reading = false
    /// The thread has landed on its newest message after opening.
    @State private var landed = false
    /// UI tests only: the thread's horizontal offset, read by the audit test.
    @State private var sidewaysProbe = ""
    /// New entries that arrived while scrolled up, shown on the jump button.
    @State private var unseen = 0
    @State private var olderFailed = false
    /// The composer's reply target, a quote, and the text sheet.
    @State private var replies = ThreadReplies()
    /// The row briefly outlined after the banner brought it into view.
    @State private var highlighted: String?
    /// Open questions for you whose rows are on screen now.
    @State private var visibleAsks: Set<String> = []

    private var peer: Peer? { model.peer(id: peerId) }
    /// Purely where you are: shown whenever you are up from the newest
    /// message, hidden there, every time (Prass, build 16).
    private var showJump: Bool { !atBottom && !loading }

    /// Whether the chip row above the composer shows.
    private func hasChips(_ peer: Peer) -> Bool { showJump || !unseenAsks(peer).isEmpty }

    /// The chip row's share of the bar's inset: the at-bottom check leaves it
    /// out, so showing the row never changes whether you are at the bottom
    /// (in the inset unaccounted, it fed back on itself in build 16).
    private func chipSlot(_ peer: Peer) -> CGFloat { hasChips(peer) ? Theme.Size.tapTarget + Theme.Space.xs : 0 }

    /// This agent's open questions for you that are off screen, newest first:
    /// in a long thread one scrolls away and is hard to find (Prass, build 18).
    private func unseenAsks(_ peer: Peer) -> [AppModel.NeedsYou] {
        guard !loading else { return [] }
        return model.needsYou(from: peer).filter { !visibleAsks.contains(Entry.questionId($0.correlationId)) }
    }

    var body: some View {
        Group {
            if let peer {
                content(peer)
            } else {
                ContentUnavailableView {
                    Label("Agent not connected", systemImage: "bolt.horizontal.circle")
                } description: {
                    Text("This agent left the mesh. Its conversation comes back when it reconnects.")
                }
            }
        }
        .toolbarVisibility(isHome ? .automatic : .hidden, for: .tabBar)
        .sheet(item: $replies.sheetText) { ReadTextSheet(item: $0) }
        .forwardSheet($replies)
        .sheet(isPresented: $replies.sharing) { if let peer { ShareConversationSheet(peer: peer) } }
        .sheet(item: $replies.replyTarget) { target in if let peer { ReplySheet(peer: peer, target: target) } }
    }

    private func content(_ peer: Peer) -> some View {
        let rows = Row.build(from: timeline(peer))
        return thread(peer, rows: rows)
            .animation(Theme.Motion.quick, value: unseen > 0)
            .topBar(top)
            .safeAreaBar(edge: .bottom) {
                // The chips get a row of their own above the composer, so they
                // never cover a message (build 18: floating over the thread, the
                // chip sat on the newest bubble). The row is part of the bar's
                // inset, which the at-bottom check leaves out (`chipSlot`).
                VStack(spacing: Theme.Space.xs) {
                    if hasChips(peer) {
                        HStack(spacing: Theme.Space.s) {
                            if let ask = unseenAsks(peer).first { waitingChip(ask, count: unseenAsks(peer).count) }
                            if showJump { jumpButton }
                        }
                        .frame(height: Theme.Size.tapTarget)
                    }
                    Composer(
                        peer: peer, focused: $replies.composing, attachments: $attachments, replyTo: replyTarget(peer),
                        dismissReply: { replies.dismissedReply = replyTarget(peer)?.correlationId }
                    ) {
                        withAnimation(Theme.Motion.standard) { scroll.scrollToLatest() }
                    }
                }
                .animation(Theme.Motion.quick, value: hasChips(peer))
            }
            .navigationTitle(model.name(peer))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar { toolbarItems(peer) }
            .fullScreenCover(isPresented: $showTerminal) { TerminalView(peer: peer) }
            #if DEBUG
                .task {
                    guard DesignTour.screen == .terminal, peer.name == DesignTour.peerName else { return }
                    try? await Task.sleep(for: .milliseconds(400))
                    showTerminal = true
                }
            #endif
            .sheet(isPresented: $showInfo) { AgentInfo(peer: peer) }
            .onChange(of: focus.wrappedValue) { _, cid in
                guard let cid else { return }
                focus.wrappedValue = nil
                bringIntoView(cid)
            }
            // A quoted reply's hint: the newest earlier message the quote opens.
            .onChange(of: replies.jumpToReply) { _, link in
                guard let link else { return }
                replies.jumpToReply = nil
                // By the daemon's link when there is one, else by the quote's text.
                let byId = link.messageId.flatMap { id in rows.last { rowIds($0).contains(id) } }
                let byText = rows.last { row in
                    rowTexts(row).contains { QuotedReply.split($0).quote == nil && QuotedReply.matches($0, quote: link.text) }
                }
                if let row = byId ?? byText { bringIntoView(id: row.id) }
            }
            // The map a linked reply reads its message from.
            .onChange(of: rows.map(\.id), initial: true) {
                var linked: [String: String] = [:]
                for row in rows {
                    if case .agentRun(_, let turns, _) = row {
                        for turn in turns { linked[turn.id] = turn.text }
                        continue
                    }
                    guard let text = rowTexts(row).first(where: { !$0.isEmpty }) else { continue }
                    for id in rowIds(row) where linked[id] == nil { linked[id] = QuotedReply.split(text).body }
                }
                replies.linked = linked
            }
            // A reply's link row: back to the question it answers.
            .onChange(of: replies.jumpTo) { _, cid in
                guard let cid else { return }
                replies.jumpTo = nil
                bringIntoView(cid)
            }
            // Only a new last row animates (a send, an arrival): not the first
            // load, not older pages above. None under Reduce Motion.
            .animation(reduceMotion || loading ? nil : Theme.Motion.standard, value: rows.last?.id)
            .sensoryFeedback(.success, trigger: model.needsYou(from: peer).count) { old, new in new < old }
            // A reply begun from the Inbox's long-press menu continues here.
            .task {
                guard let handoff = model.replyHandoff, model.peer(id: handoff.peerId)?.peerId == peer.peerId else { return }
                model.replyHandoff = nil
                replies.dismissedReply = nil
                if let target = handoff.target {
                    replies.replyTarget = target
                } else {
                    replies.chosenReply = handoff.chosenReply
                    replies.composing = true
                }
            }
            .task(id: model.activity[peer.peerId]) {
                await load(peer)
                await model.markRead(from: peer)
            }
            // An agent on another machine: its chat is on that machine's stream.
            .task(id: peer.peerId) { await model.follow(peer) }
            .onDisappear { activityFocused = false }
            .task {
                guard Self.tourScrollsToTop else { return }
                try? await Task.sleep(for: .seconds(1))
                scroll.position.scrollTo(edge: .top)
            }
    }

    /// Scrolls an ask into view, open or answered (one id for both), and
    /// outlines it for a moment.
    private func bringIntoView(_ cid: String) { bringIntoView(id: Entry.questionId(cid)) }

    /// The daemon's ids for what a row shows, for finding a linked message.
    private func rowIds(_ row: Row) -> [String] {
        switch row {
        case .entry(.command), .separator: []
        case .agentRun(_, let turns, _): turns.map(\.id)
        case .entry(.turn(let turn)): [turn.id, turn.envelope?.messageId, turn.provenance?.messageId].compactMap(\.self)
        case .entry(.message(let item)): [item.id, item.correlationId].compactMap(\.self)
        case .entry(.sent(let sent)): [sent.correlationId]
        case .entry(.received(let message)): [message.messageId, message.correlationId].compactMap(\.self)
        case .entry(.question(let item)): [item.correlationId, item.itemId].compactMap(\.self)
        }
    }

    /// The texts a row shows, for finding a quoted message.
    private func rowTexts(_ row: Row) -> [String] {
        switch row {
        case .entry(.command), .separator: []
        case .agentRun(_, let turns, _): turns.map(\.text)
        case .entry(.turn(let turn)): [turn.envelope?.body ?? turn.text]
        case .entry(.message(let item)): [item.text]
        case .entry(.sent(let sent)): [sent.text]
        case .entry(.received(let message)): [message.text ?? ""]
        case .entry(.question(let item)): [item.text]
        }
    }

    private func bringIntoView(id: String) {
        reading = true
        withAnimation(Theme.Motion.standard) { scroll.position.scrollTo(id: id, anchor: .center) }
        Task {
            withAnimation(Theme.Motion.quick) { highlighted = id }
            try? await Task.sleep(for: .seconds(1.5))
            withAnimation(Theme.Motion.standard) { highlighted = nil }
        }
    }

    /// The newest open ask from this agent that takes a written answer
    /// (approvals take their chips), unless you dismissed it.
    private func replyTarget(_ peer: Peer) -> AppModel.NeedsYou? {
        let open = model.needsYou(from: peer).filter { !$0.isApproval && $0.correlationId != replies.dismissedReply }
        return open.first { $0.correlationId == replies.chosenReply } ?? open.first
    }

    /// The messages themselves, scrolling, with what drives the scroll.
    private func thread(_ peer: Peer, rows: [Row]) -> some View {
        ScrollView {
            LazyVStack(alignment: .leading, spacing: Theme.Space.s) {
                if older != nil {
                    // Like Messages: earlier history loads as you reach the top.
                    Group {
                        if olderFailed {
                            Button("Couldn't load earlier messages. Try again", systemImage: "arrow.clockwise") {
                                Task { await loadOlder(peer) }
                            }
                            .font(.footnote)
                        } else {
                            ProgressView().onAppear { Task { await loadOlder(peer) } }
                        }
                    }
                    .frame(maxWidth: .infinity)
                    .padding(.vertical, Theme.Space.s)
                }
                if loading && turns.isEmpty {
                    PlaceholderThread()
                } else if let loadError, turns.isEmpty {
                    ErrorNote(error: loadError) { Task { await load(peer) } }
                } else if rows.isEmpty {
                    EmptyThread(peer: peer, isHome: isHome)
                }
                let ask = model.waiting(on: peer).first
                // The status sits under the message it is about, as Messages
                // shows Delivered; at the end if that message is not shown.
                let anchor = ask.flatMap { ask in rows.last { row in if case .entry(let e) = row { e.carries(ask) } else { false } }?.id }
                ForEach(rows) { row in
                    // One view per row (Apple's swiftui-specialist, foreach).
                    VStack(alignment: .leading, spacing: Theme.Space.s) {
                        rowView(row, peer: peer)
                        if let ask, row.id == anchor { AskStatusLine(ask: ask, status: model.status(of: ask, on: peer), peer: peer) }
                    }
                }
                if let failure = model.commandActivityError(for: peer) {
                    VStack(alignment: .leading, spacing: Theme.Space.xs) {
                        Text(failure).font(.footnote).accessibilityIdentifier("activity.readError")
                        Button("Retry retained activity", systemImage: "arrow.clockwise") {
                            Task { await model.retryCommandActivity(for: peer) }
                        }
                        .font(.footnote).accessibilityIdentifier("activity.retry")
                    }
                }
                if let ask, anchor == nil {
                    AskStatusLine(ask: ask, status: model.status(of: ask, on: peer), peer: peer)
                }
            }
            .padding(.vertical, Theme.Space.s)
            .scrollTargetLayout()
        }
        // The side inset is the scroll view's own margin, not padding on the
        // stack: scrolling a row into view (the audit's, VoiceOver's) aligned
        // its leading edge with the screen's and left the thread 16 pt to the
        // side, the padding's width (CI, #872: x offset 16, no element
        // overflowing at any text size).
        .contentMargins(.horizontal, Theme.Space.l, for: .scrollContent)
        .scrollPosition($scroll.position)
        // UI tests read the thread's sideways offset (whole points): the audit
        // checks it is 0 afterwards.
        .onScrollGeometryChange(for: Int.self) { geometry in
            Theme.Motion.still ? Int(geometry.contentOffset.x.rounded()) : 0
        } action: { _, x in
            sidewaysProbe = "\(x)"
        }
        .overlay(alignment: .topLeading) {
            if Theme.Motion.still {
                Color.clear.frame(width: Theme.Stroke.hairline, height: Theme.Stroke.hairline)
                    .accessibilityElement()
                    .accessibilityIdentifier("conversation.sideways")
                    .accessibilityValue(sidewaysProbe)
            }
        }
        .environment(replies)
        .environment(\.offersShareLink, !model.isRemote(peer))
        // Links in messages keep the accent; only the chrome is monochrome.
        .tint(Theme.Palette.accent)
        // Open at the newest message and stay pinned there as messages arrive,
        // unless you have scrolled up to read.
        .defaultScrollAnchor(.bottom, for: .initialOffset)
        // Pinned to the newest message only while you are there; reading higher
        // up, new messages must not move the text under your eyes.
        .defaultScrollAnchor(reading ? nil : .bottom, for: .sizeChanges)
        .scrollDismissesKeyboard(.interactively)
        // A hard top edge, as Messages has: with the soft one, the thread's text
        // showed through the title and toolbar on a phone (build 8 screenshot).
        // Hard at the bottom too: with the soft edge, text read through the
        // composer pill and around the minimized tab bar (build 15 screenshot).
        .scrollEdgeEffectStyle(.hard, for: [.top, .bottom])
        // At the newest message when the bottom of what shows above the bar
        // reaches the end of the content (a marker's visibility proved
        // unreliable on a phone under the glass). containerSize already
        // leaves out the insets, so it is the visible rect less the bottom
        // inset: subtracting the inset from containerSize again read false at
        // the newest message (CI probe: offset -59, container 509, insets
        // 179/184, content 630).
        .onScrollGeometryChange(for: EndScrollPosition.Edge.self) { [slot = chipSlot(peer)] geometry in
            EndScrollPosition.Edge(geometry, slot: slot)
        } action: { previous, edge in
            scroll.measurement = edge.measurement
            // Fit/inset changes publish target facts without changing the
            // existing Bool observer's reading/unseen transition semantics.
            guard previous.atEnd != edge.atEnd else { return }
            atBottom = edge.atEnd
            if edge.atEnd {
                unseen = 0
                reading = false
            }
        }
        // Only your own scroll stops the follow; content settling after load
        // does not. A touch that ends at the bottom follows again: before,
        // the flag stayed set, a streaming reply grew past the edge and the
        // chip came up while you sat at the bottom.
        .onScrollPhaseChange { _, phase in
            if phase == .interacting {
                reading = true
            } else if phase == .idle, atBottom {
                reading = false
                unseen = 0
            }
        }
        .onChange(of: rows.count) { old, new in
            if reading && !atBottom && new > old { unseen += new - old }
        }
        .simultaneousGesture(TapGesture().onEnded { replies.composing = false })
        .background(Theme.Palette.page)
        // Photos and files dragged onto the thread join the next message.
        .attachmentDrop(into: $attachments)
    }

    private func subtitle(_ peer: Peer) -> String {
        if peer.status == .offline, let seen = peer.lastSeenDate {
            return "Last seen \(seen.ago())"
        }
        guard isHome else { return peer.activityLabel }
        let working = model.workingPeers.count
        return working == 0 ? peer.activityLabel : "\(peer.activityLabel) · \(working) other \(working == 1 ? "agent" : "agents") busy"
    }

    /// Design tours can scroll to the start, the way a reader would.
    private static var tourScrollsToTop: Bool {
        #if DEBUG
            UserDefaults.standard.string(forKey: "tourAnchor") == "top"
        #else
            false
        #endif
    }

    private func timeline(_ peer: Peer) -> [Entry] {
        let fromTranscript = turns.map { Entry.turn($0) }
        let fromInbox = model.messages(from: peer).map { Entry.message($0) }
        // The human's messages: the transcript's when it has them; else the
        // daemon's record (any surface, and messages that reached the agent
        // mid-turn); else this phone's own record of what it sent.
        let normalized = { (text: String) in text.trimmingCharacters(in: .whitespacesAndNewlines) }
        // Each transcript turn that delivered one of your messages is its echo:
        // a verified one names the message's id, any other only its words and
        // time (EchoMatch: within a second, so "ok" sent twice stays twice).
        let echoes = turns.compactMap { turn -> EchoMatch.Echo? in
            guard let envelope = turn.envelope, envelope.isFromHuman else { return nil }
            return EchoMatch.Echo(
                messageId: envelope.verified ? envelope.messageId : nil, text: EchoMatch.normalized(envelope.body), date: turn.date)
        }
        // An answer's record can keep the daemon's frame; compare its words.
        let daemonWords = { (message: PeerMessage) in message.text.map { MessageEnvelope.answerFrame($0)?.body ?? $0 } ?? "" }
        let daemon = EchoMatch.unmatched(
            // Only a msg- id is the one a transcript turn names (the inb- record's own is not).
            model.humanMessages[peer.peerId] ?? [], id: { $0.messageId.hasPrefix("msg-") ? $0.messageId : nil }, text: daemonWords,
            date: \.date, echoes: echoes, window: EchoMatch.delivered)
        let fromDaemon = daemon.records
        // A message this phone sent shows once: as the transcript's echo or
        // the daemon's record of it, whichever has it.
        let recorded =
            daemon.echoes
            + (model.humanMessages[peer.peerId] ?? []).map {
                EchoMatch.Echo(messageId: nil, text: EchoMatch.normalized(daemonWords($0)), date: $0.date)
            }
        let daemonAsks = Set(fromDaemon.compactMap(\.correlationId))
        // An answer the agent's own thread already shows (its user turn for
        // the ack, as the web reads it): not drawn twice.
        let carried = Set(
            turns.flatMap { turn -> [String] in
                var ids = [turn.provenance?.correlationId, turn.envelope?.answers].compactMap(\.self)
                for marker in ["[ack #", "[declined #"] {
                    for part in turn.text.components(separatedBy: marker).dropFirst() {
                        if let id = part.split(whereSeparator: { $0 == " " || $0 == "]" }).first { ids.append(String(id)) }
                    }
                }
                return ids
            })
        let phoneSent = model.sent(to: peer).filter { $0.answers.map { !carried.contains($0) } ?? true }
        // Answers never reach the transcript, so no echo stands for them.
        let phoneAnswers = phoneSent.filter { $0.answers != nil }
        // A send the daemon recorded, or the agent's transcript shows, shares
        // its correlation id (a transcript turn's beyond the daemon's page). Only an older
        // daemon, whose records name no message id, leaves words to match.
        let daemonRecords = model.humanMessages[peer.peerId] ?? []
        let recordedIds = Set(daemonRecords.compactMap(\.correlationId) + turns.compactMap(\.envelope?.correlationId)).union(daemonAsks)
        let unrecorded = phoneSent.filter { $0.answers == nil && !recordedIds.contains($0.correlationId) }
        let phoneMessages =
            daemonRecords.contains { $0.messageId.hasPrefix("msg-") }
            ? unrecorded
            : EchoMatch.unmatched(
                unrecorded, id: { _ in nil }, text: \.text, date: \.sentAt, echoes: recorded, window: EchoMatch.recorded
            ).records
        let fromPhone = (phoneMessages + phoneAnswers).map { Entry.sent($0) }
        // Your answers to its asks, from any surface, in the daemon's record;
        // this phone's own record covers an older daemon and the moment before.
        let answeredHere = Set(model.sent(to: peer).compactMap(\.answers))
        // A reply that answered the ask (the daemon takes a reply to a message
        // linked to an open ask as its answer, #734) already shows as your
        // message: its words are not drawn a second time.
        let yourWords = Set(
            model.sent(to: peer).map { normalized($0.text) } + fromDaemon.compactMap { $0.text.map(normalized) })
        let answers = model.inboxItems
            .filter { model.names($0.fromPeerId, peer) && $0.kind == "ask" && $0.replyText != nil }
            .compactMap { item -> Entry? in
                guard let cid = item.correlationId, !answeredHere.contains(cid), !carried.contains(cid), let text = item.replyText,
                    !yourWords.contains(normalized(text))
                else { return nil }
                return .sent(
                    AppModel.SentAsk(
                        correlationId: "answer-\(cid)", peerId: peer.peerId, text: text,
                        sentAt: item.repliedDate ?? item.date ?? .now, closed: true, answers: cid, question: item.text))
            }
        let questions = model.needsYou(from: peer).map { Entry.question($0) }
        // One ordering rule: every kind of entry sorts by its own time.
        // The daemon's record of an answer the thread already shows.
        let received = fromDaemon.filter { !($0.correlationId.map(carried.contains) ?? false) }.map { Entry.received($0) }
        let commands = model.commandActivity(for: peer).map { Entry.command($0) }
        return (fromTranscript + fromInbox + received + fromPhone + answers + questions + commands)
            .map { ($0.date ?? .distantPast, $0) }
            .sorted { $0.0 < $1.0 }.map(\.1)
    }

    private func load(_ peer: Peer) async {
        let generation = model.connectionGeneration
        var activityPage: TranscriptPage?
        // The daemon's record of the human's messages loads alongside.
        Task { await model.loadHumanMessages(for: peer) }
        do {
            let page = try await model.transcript(for: peer)
            guard generation == model.connectionGeneration, !Task.isCancelled else { return }
            activityPage = page
            // Keep pages already loaded above the newest one.
            let newest = Set(page.turns.map(\.id))
            let oldestNew = page.turns.first?.date ?? .distantPast
            turns = turns.filter { !newest.contains($0.id) && ($0.date ?? .distantPast) < oldestNew } + page.turns
            if older == nil || turns.count <= page.turns.count { older = page.nextBefore }
            loadError = nil
            Task { await model.loadMessageTexts(for: page.turns, peer: peer) }
        } catch is HomeOffline {
            guard generation == model.connectionGeneration else { return }
            // The banner says it, in the one sentence: no second panel.
            loadError = nil
        } catch {
            guard generation == model.connectionGeneration else { return }
            loadError = (error as? MeshError) ?? .server(status: 0, message: error.localizedDescription)
        }
        loading = false
        // Opening the thread: tall bubbles (full text, markdown) settle after
        // the lazy stack's first height estimate, which left it short of the
        // newest message (build 25 CI: the bubble 85 pt below the screen).
        // Land on it once, right after the first load, whatever it returned;
        // later arrivals follow the bottom anchor, and a scroll up stays where
        // you put it (a later jump moved the thread under a long-press).
        if !landed {
            landed = true
            try? await Task.sleep(for: .milliseconds(50))
            if !reading { scroll.scrollToLatest() }
        }
        guard generation == model.connectionGeneration, !Task.isCancelled else { return }
        if let activityPage {
            let reconcile = !activityFocused
            activityFocused = true
            await model.prepareCommandActivity(for: peer, transcript: activityPage, generation: generation, reconcile: reconcile)
        }
    }

    private func loadOlder(_ peer: Peer) async {
        guard let cursor = older, !loadingOlder else { return }
        loadingOlder = true
        defer { loadingOlder = false }
        do {
            let page = try await model.transcript(for: peer, before: cursor)
            let known = Set(turns.map(\.id))
            turns = page.turns.filter { !known.contains($0.id) } + turns
            older = page.nextBefore
            olderFailed = false
            Task { await model.loadMessageTexts(for: page.turns, peer: peer) }
        } catch {
            olderFailed = true
        }
    }
    @ToolbarContentBuilder private func toolbarItems(_ peer: Peer) -> some ToolbarContent {
        // Name and live status, as Messages shows a contact under the notch.
        ToolbarItem(placement: .principal) {
            VStack(spacing: Theme.Space.xxs) {
                Text(model.name(peer)).font(.headline).lineLimit(1)
                HStack(spacing: Theme.Space.xs) {
                    PeerActivity(peer: peer)
                    Text(subtitle(peer)).font(.caption).foregroundStyle(Theme.Palette.muted).lineLimit(1)
                }
            }
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("conversation.title")
        }
        ToolbarItem(placement: .topBarTrailing) {
            Button("Terminal", systemImage: "terminal") { showTerminal = true }
                .fontWeight(.light)
                .accessibilityIdentifier("conversation.terminal")
        }
        ToolbarItem(placement: .topBarTrailing) {
            // A bare glyph: a circled one inside the glass circle read heavy.
            Button("About \(model.name(peer))", systemImage: "info") { showInfo = true }
                .fontWeight(.light)
                .accessibilityIdentifier("conversation.info")
        }
    }

    @ViewBuilder private func rowView(_ row: Row, peer: Peer) -> some View {
        Group {
            switch row {
            case .separator(_, let date): DateSeparator(date: date)
            case .entry(let entry): EntryView(entry: entry, peer: peer)
            case .agentRun(_, let turns, let started): AgentRun(turns: turns, started: started, peer: peer)
            }
        }
        .overlay {
            if row.id == highlighted {
                RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous)
                    .strokeBorder(Theme.Palette.accent, lineWidth: Theme.Stroke.focus)
                    .transition(.opacity)
            }
        }
        .transition(Self.arrival(of: row))
        .modifier(AskVisibility(id: row.id, tracked: row.id.hasPrefix("q:"), visible: $visibleAsks))
    }

    /// A question for you that has scrolled out of view: one tap brings it
    /// back and outlines it. Accent, as it is state: something waits on you.
    private func waitingChip(_ ask: AppModel.NeedsYou, count: Int) -> some View {
        Button {
            bringIntoView(ask.correlationId)
        } label: {
            Label(
                count == 1 ? "Needs you" : "\(count) need you",
                systemImage: ask.isApproval ? "hand.raised" : "questionmark.bubble"
            )
            .font(.subheadline.weight(.medium))
            .foregroundStyle(Theme.Palette.accent)
            .padding(.horizontal, Theme.Space.m)
            .frame(height: Theme.Size.roundButton)
            .glassEffect(.regular.interactive(), in: .capsule)
            .frame(minHeight: Theme.Size.tapTarget)
            .contentShape(.capsule)
        }
        .buttonStyle(.plain)
        .accessibilityHint("Shows the question")
        .transition(.opacity)
        .accessibilityIdentifier("conversation.waiting.jump")
    }

    /// Your message rises out of the composer, as in Messages; everything
    /// else arriving fades in.
    private static func arrival(of row: Row) -> AnyTransition {
        if case .entry(.sent) = row { return .move(edge: .bottom).combined(with: .opacity) }
        return .opacity
    }

    /// Back to the newest message, as ChatGPT and Messages do it: a small
    /// round glass chip with a chevron, centred above the composer (Oura, Otter, ChatGPT). A dot
    /// marks messages that arrived while you read; VoiceOver hears the count.
    private var jumpButton: some View {
        Button {
            // The scroll view's edge, which respects the composer's inset.
            // Only scrolls: arriving at the bottom hides the chip, and scrolling
            // up again brings it back.
            reading = false
            unseen = 0
            withAnimation(Theme.Motion.standard) { scroll.scrollToLatest() }
        } label: {
            Image(systemName: "chevron.down")
                .font(.subheadline.weight(.medium))
                .foregroundStyle(.primary)
                .frame(width: Theme.Size.roundButton, height: Theme.Size.roundButton)
                .glassEffect(.regular.interactive(), in: .circle)
                .overlay(alignment: .topTrailing) {
                    if unseen > 0 {
                        Circle()
                            .fill(Theme.Palette.accent)
                            .frame(width: Theme.Size.statusDot, height: Theme.Size.statusDot)
                            .transition(.opacity)
                    }
                }
                // A full tap target around the smaller chip; with the padding
                // under it this leaves about 12 pt between chip and composer.
                .frame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                .contentShape(.circle)
        }
        .buttonStyle(.plain)
        .accessibilityLabel("Jump to latest")
        .accessibilityValue(unseen > 0 ? "\(unseen) new" : "")
        .transition(.opacity)
        .accessibilityIdentifier("conversation.jump")
    }
}

/// Tracks whether an open question's row is on screen, for the waiting chip.
/// Only question rows pay for the visibility observer.
private struct AskVisibility: ViewModifier {
    let id: String
    let tracked: Bool
    @Binding var visible: Set<String>

    func body(content: Content) -> some View {
        if tracked {
            content
                .onScrollVisibilityChange(threshold: 0.3) { shown in
                    if shown { visible.insert(id) } else { visible.remove(id) }
                }
                .onDisappear { visible.remove(id) }
        } else {
            content
        }
    }
}

extension View {
    /// A top bar only when there is something to put in it: an empty
    /// `safeAreaBar` still claims an inset and throws scrolling off.
    @ViewBuilder
    fileprivate func topBar<Content: View>(_ content: Content) -> some View {
        if Content.self == EmptyView.self {
            self
        } else {
            safeAreaBar(edge: .top) { content }
        }
    }
}

extension ConversationView where Top == EmptyView {
    init(peerId: String) {
        self.init(peerId: peerId, isHome: false) { EmptyView() }
    }
}

// MARK: Timeline

/// A transcript turn, a reply or note the peer sent the human, or a message
/// this phone sent that the transcript does not hold.
// Identity types are nonisolated: SwiftUI's lazy stack reads ids while
// rendering off the main thread, and a main-actor function inside an id
// trapped there (build 18's crash, `_dispatch_assert_queue_fail` under
// `Entry.id`). See docs/contributing/ios-app.md.
nonisolated enum Entry: Identifiable {
    case command(CommandActivityRow)
    case turn(TranscriptTurn)
    case message(InboxItem)
    case sent(AppModel.SentAsk)
    case received(PeerMessage)
    /// An open question for you, at the time it was asked.
    case question(AppModel.NeedsYou)

    var id: String {
        switch self {
        case .command(let row): row.viewId
        case .turn(let turn): "t:\(turn.id)"
        // An ask keeps its id when answered, so a link to it still finds it.
        case .message(let item):
            if item.kind == "ask", let cid = item.correlationId { Self.questionId(cid) } else { "m:\(item.id)" }
        case .sent(let sent): "p:\(sent.id)"
        case .received(let message): "d:\(message.id)"
        case .question(let item): Self.questionId(item.correlationId)
        }
    }

    var date: Date? {
        switch self {
        case .command(let row): row.date
        case .turn(let turn): turn.date
        case .message(let item): item.date
        case .sent(let sent): sent.sentAt
        case .received(let message): message.date
        case .question(let item): item.askedAt
        }
    }

    static func questionId(_ correlationId: String) -> String { "q:\(correlationId)" }

    /// Whether this entry is the message a sent ask carried, so its status
    /// (Delivered, Working, Not answered yet) sits under it.
    func carries(_ ask: AppModel.SentAsk) -> Bool {
        let normalized = { (text: String) in text.trimmingCharacters(in: .whitespacesAndNewlines) }
        switch self {
        case .sent(let sent): return sent.id == ask.id
        case .received(let message):
            return message.correlationId == ask.correlationId || message.text.map(normalized) == normalized(ask.text)
        case .turn(let turn):
            guard let envelope = turn.envelope, envelope.isFromHuman else { return false }
            return normalized(envelope.body) == normalized(ask.text)
        case .message, .question, .command: return false
        }
    }
}

/// What the thread shows. Agent turns between two of your messages become one
/// run, shown as its final words with the steps before it folded away (as
/// ChatGPT's "Worked for 59s"). Time shows only where the conversation paused,
/// as Messages does. Memory recalls are the agent's context, not conversation,
/// and are left out.
nonisolated enum Row: Identifiable {
    case separator(id: String, date: Date)
    case entry(Entry)
    case agentRun(id: String, turns: [TranscriptTurn], started: Date?)

    var id: String {
        switch self {
        case .separator(let id, _): id
        case .entry(let entry): entry.id
        case .agentRun(let id, _, _): id
        }
    }

    static let pause: TimeInterval = 10 * 60

    static func build(from entries: [Entry]) -> [Row] {
        var rows: [Row] = []
        var previous: Date?
        var run: [TranscriptTurn] = []
        var runStarted: Date?
        func separate(_ date: Date?, _ id: String) {
            if let date, previous.map({ date.timeIntervalSince($0) > pause }) ?? true {
                rows.append(.separator(id: "s:\(id)", date: date))
            }
            previous = date ?? previous
        }
        func flush() {
            guard let first = run.first else { return }
            rows.append(.agentRun(id: "r:\(first.id)", turns: run, started: runStarted ?? first.date))
            previous = run.last?.date ?? previous
            run = []
        }
        for entry in entries {
            if case .turn(let turn) = entry, turn.envelope == nil {
                if run.isEmpty {
                    runStarted = previous
                    separate(turn.date, "t:\(turn.id)")
                    runStarted = runStarted ?? turn.date
                }
                run.append(turn)
                continue
            }
            if case .turn(let turn) = entry, turn.envelope?.isHidden == true { continue }
            flush()
            separate(entry.date, entry.id)
            rows.append(.entry(entry))
        }
        flush()
        return rows
    }
}

/// An agent's run of turns: its last words in plain text, as Claude and ChatGPT
/// show answers, and the work before them behind one quiet line.
private struct AgentRun: View {
    @Environment(AppModel.self) private var model
    let turns: [TranscriptTurn]
    let started: Date?
    let peer: Peer
    @State private var open = false

    private var last: TranscriptTurn? { turns.last }
    private var earlier: [TranscriptTurn] { Array(turns.dropLast()) }
    private var tools: [TranscriptTurn.ToolCall] { turns.flatMap { $0.toolCalls ?? [] } }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            if !earlier.isEmpty || !tools.isEmpty {
                Button {
                    withAnimation(Theme.Motion.standard) { open.toggle() }
                } label: {
                    HStack(spacing: Theme.Space.xs) {
                        Text(summary)
                        Image(systemName: "chevron.right")
                            .font(.caption2.weight(.semibold))
                            .rotationEffect(.degrees(open ? 90 : 0))
                            .accessibilityHidden(true)
                    }
                    .font(.footnote)
                    .foregroundStyle(Theme.Palette.muted)
                    // A full-size touch area without taking a full row of space.
                    .frame(minHeight: Theme.Size.tapTarget)
                    .contentShape(.rect)
                    .padding(.vertical, -Theme.Space.m)
                }
                .buttonStyle(.plain)
                .accessibilityValue(open ? "Expanded" : "Collapsed")
                .sensoryFeedback(.selection, trigger: open)
                if open {
                    VStack(alignment: .leading, spacing: Theme.Space.s) {
                        ForEach(earlier) { turn in
                            MarkdownBody(turn.text)
                                .font(.subheadline)
                                .foregroundStyle(Theme.Palette.muted)
                        }
                        if !tools.isEmpty {
                            Text(toolLine)
                                .font(Theme.Typeface.mono(.caption))
                                .foregroundStyle(Theme.Palette.muted)
                        }
                    }
                    .padding(.leading, Theme.Space.m)
                    .overlay(alignment: .leading) {
                        Rectangle().fill(Theme.Palette.border).frame(width: Theme.Stroke.hairline)
                    }
                    .transition(.opacity)
                }
            }
            // The agent's words in a grey bubble beside your blue ones, as in
            // Prass's reference (ChatGPT's agent chat, true black behind).
            if let last, !last.text.isEmpty {
                let reply = QuotedReply.split(last.text)
                if let quote = reply.quote { ReplyHint(quoted: quote, mine: false) }
                MarkdownBody(reply.body)
                    .font(.body)
                    .foregroundStyle(Theme.Palette.foreground)
                    .padding(.horizontal, Theme.Space.m)
                    .padding(.vertical, Theme.Space.s + Theme.Space.xxs)
                    .background(Theme.Palette.agentBubble, in: .rect(cornerRadius: Theme.Radius.bubble, style: .continuous))
                    .padding(.trailing, Theme.Space.xxl)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .contentShape(.contextMenuPreview, .rect(cornerRadius: Theme.Radius.bubble, style: .continuous))
                    .contextMenu { MessageMenu(text: last.text, date: last.date, messageId: last.id) }
            }
        }
        .accessibilityElement(children: .contain)
        .accessibilityLabel("\(model.name(peer)): \(last?.text ?? "")")
    }

    /// "Worked for 2 min", from your message to its last turn.
    private var summary: String {
        guard let started, let end = last?.date, end > started else { return "Worked through \(turns.count) steps" }
        let seconds = end.timeIntervalSince(started)
        if seconds < 60 { return "Worked for \(Int(seconds)) s" }
        let minutes = Int((seconds / 60).rounded())
        return minutes < 60 ? "Worked for \(minutes) min" : "Worked for \(minutes / 60) h \(minutes % 60) min"
    }

    /// "Bash ×3 · Read · Edit": what it used, counted.
    private var toolLine: String {
        var order: [String] = []
        var counts: [String: Int] = [:]
        for tool in tools {
            if counts[tool.name] == nil { order.append(tool.name) }
            counts[tool.name, default: 0] += 1
        }
        return order.map { counts[$0, default: 0] > 1 ? "\($0) ×\(counts[$0, default: 0])" : $0 }.joined(separator: " · ")
    }
}

private struct DateSeparator: View {
    let date: Date

    var body: some View {
        Text(
            date,
            format: Calendar.current.isDateInToday(date) ? .dateTime.hour().minute() : .dateTime.weekday().day().month().hour().minute()
        )
        .font(.caption2.weight(.medium))
        .foregroundStyle(Theme.Palette.muted)
        .frame(maxWidth: .infinity)
        .padding(.top, Theme.Space.s)
        .accessibilityAddTraits(.isHeader)
    }
}

// MARK: Entries

private struct EntryView: View {
    @Environment(AppModel.self) private var model
    @Environment(ThreadReplies.self) private var replies: ThreadReplies?
    let entry: Entry
    let peer: Peer

    var body: some View {
        switch entry {
        case .command(let row): ToolActivityView(row: row, clipped: model.commandActivityClipped)
        case .turn(let turn):
            if let envelope = turn.envelope {
                let body = text(of: envelope)
                switch envelope.sender {
                case _ where envelope.isHidden:
                    EmptyView()
                case .peer(let name):
                    PeerMessageRow(name: envelope.verified ? name : "\(name), unverified", envelope: envelope, text: body)
                        .contextMenu {
                            MessageMenu(text: body, date: turn.date, original: turn.text, messageId: envelope.messageId ?? turn.id)
                        }
                case .unknown:
                    PeerMessageRow(name: "Unknown sender", envelope: envelope, text: body)
                        .contextMenu {
                            MessageMenu(text: body, date: turn.date, original: turn.text, messageId: envelope.messageId ?? turn.id)
                        }
                default:
                    // Your answer to one of its asks: once, without the
                    // daemon's frame, under a hint back to the question.
                    VStack(alignment: .trailing, spacing: Theme.Space.xs) {
                        if let cid = envelope.answers {
                            ReplyHint(quoted: question(cid) ?? "A question", askId: cid)
                        }
                        Bubble(
                            text: body, style: .mine, sender: "You", caption: caption(envelope), date: turn.date,
                            menu: MessageMenu(text: body, date: turn.date, original: turn.text, messageId: envelope.messageId ?? turn.id),
                            inReplyTo: envelope.answers == nil ? turn.provenance?.inReplyTo : nil)
                    }
                }
            } else {
                Bubble(
                    text: turn.text, style: .agent, sender: model.name(peer), date: turn.date, tools: turn.toolCalls ?? [],
                    messageId: turn.id)
            }
        case .question(let item):
            // What this agent needs from you, in its own thread (Happy, Claude),
            // at the time it asked.
            AskBubble(item: item, sender: model.name(peer))
        case .received(let message):
            Bubble(
                text: message.text ?? "", style: .mine, sender: "You", caption: message.kind == "notify" ? "Notified" : nil,
                date: message.date,
                menu: MessageMenu(text: message.text ?? "", date: message.date, original: message.body, messageId: message.messageId),
                inReplyTo: message.inReplyTo
            )
        case .sent(let sent):
            VStack(alignment: .trailing, spacing: Theme.Space.xs) {
                if let cid = sent.answers, let question = sent.question { ReplyHint(quoted: question, askId: cid) }
                Bubble(
                    text: sent.text, style: .mine, sender: "You", caption: caption(sent), date: sent.sentAt, inReplyTo: sent.inReplyTo,
                    messageId: sent.answers == nil && sent.delivery == nil ? sent.correlationId : nil
                )
                .opacity(sent.delivery == .sending ? 0.7 : 1)
                switch model.sendRecovery(sent.localId) {
                case .retry:
                    Button("Delivery not confirmed. Try again", systemImage: "exclamationmark.circle") { model.retry(sent) }
                        .font(.caption.weight(.semibold))
                        .foregroundStyle(Theme.Palette.danger)
                        .frame(minHeight: Theme.Size.tapTarget)
                        .accessibilityIdentifier("conversation.retry")
                case .review:
                    Text("Delivery not confirmed")
                        .font(.caption)
                        .foregroundStyle(Theme.Palette.danger)
                    Button("Review saved message", systemImage: "doc.text.magnifyingglass") {
                        guard let review = model.savedSendReview(sent.localId) else { return }
                        replies?.sheetText = ReadText(title: "Saved message", text: review.details, copyText: review.copy)
                    }
                    .font(.caption.weight(.semibold))
                    .frame(minHeight: Theme.Size.tapTarget)
                    .accessibilityIdentifier("conversation.reviewSaved.\(sent.localId ?? "")")
                case .unavailable:
                    EmptyView()
                }
            }
        case .message(let item):
            // A settled ask stays where it was asked, as the agent's message,
            // with the same word the Inbox uses for it (InboxItem.askState).
            let isAsk = item.askState != nil
            Bubble(
                text: item.text, style: isAsk ? .agent : .toYou, sender: model.name(peer),
                caption: isAsk ? nil : item.kind == "answer" ? "Reply to you" : "Note to you",
                tag: item.settledTag(name: { model.name(id: $0, fallback: $0) }), date: item.date,
                inReplyTo: item.inReplyTo, messageId: item.id
            )
        }
    }

    private func caption(_ envelope: MessageEnvelope) -> String? {
        let place: String? =
            switch envelope.sender {
            case .human(let surface) where surface == "telegram": "From Telegram"
            case .human(let surface) where surface == "slack": "From Slack"
            case .terminal: "In the terminal"
            default: nil
            }
        // The daemon could not match it to a message it sent: say so.
        guard !envelope.verified, case .human = envelope.sender else { return place }
        return [place, "unverified"].compactMap(\.self).joined(separator: ", ")
    }

    private func caption(_ sent: AppModel.SentAsk) -> String? {
        switch sent.delivery {
        case .sending: sent.step ?? "Sending…"
        case .failed: sent.step
        case nil: sent.notify == true ? "Notified" : nil
        }
    }

    /// The question an answer replies to, from the daemon's inbox.
    private func question(_ cid: String) -> String? {
        model.inboxItems.first { $0.correlationId == cid }?.text
    }

    /// A nudged message's text is behind its id; the turn holds only the pointer.
    private func text(of envelope: MessageEnvelope) -> String {
        guard envelope.nudged, envelope.verified, let id = envelope.messageId else { return envelope.body }
        return model.messageText(id) ?? envelope.body
    }

}

/// The row over your answer: what it answers, in grey, on your side. A tap
/// brings the question back into view (ChatGPT's reply hint).
private struct ReplyHint: View {
    @Environment(ThreadReplies.self) private var replies: ThreadReplies?
    /// What it answers or quotes, shown as its first words.
    let quoted: String
    /// The ask it answers; without one, the original is found by its id
    /// (in_reply_to), else by its text.
    var askId: String?
    var replyId: String?
    var mine = true

    var body: some View {
        Button {
            if let askId {
                replies?.jumpTo = askId
            } else {
                replies?.jumpToReply = ReplyTarget(text: quoted, messageId: replyId)
            }
        } label: {
            Label("\u{201C}\(quoted.replacingOccurrences(of: "\n", with: " "))\u{201D}", systemImage: "arrowshape.turn.up.left")
                .font(.caption)
                .foregroundStyle(Theme.Palette.muted)
                .lineLimit(1)
                .truncationMode(.tail)
        }
        .buttonStyle(.plain)
        .frame(maxWidth: .infinity, alignment: mine ? .trailing : .leading)
        .padding(mine ? .leading : .trailing, Theme.Space.xxl)
        .accessibilityLabel("In reply to: \(quoted)")
        .accessibilityHint("Shows the original")
        .accessibilityIdentifier("conversation.replyHint")
    }
}

extension InboxItem {
    /// How a settled item reads, the same in the thread and the Inbox: an ask
    /// answered, withdrawn or closed; a note its sender resolved. Nil while
    /// open (an open ask is drawn as a question) and for ordinary notes.
    /// `name` turns the daemon's peer id into the name the app shows.
    func settledTag(name: @escaping (String) -> String) -> Bubble.Tag? {
        let who = { (id: String?) in id.map { $0 == "operator" ? "the operator" : name($0) } ?? "its sender" }
        if let by = resolvedNote {
            return .settled("resolved", "Resolved by \(who(by))")
        }
        switch askState {
        case nil, .open: return nil
        case .answered: return .settled("answered", "Answered")
        case .withdrawn(let by): return .settled("withdrawn", "Withdrawn by \(who(by))")
        // The same words as the web and Telegram.
        case .expired: return .settled("expired", "Expired")
        case .lost: return .settled("lost", "Lost")
        // A close with no stated reason, in the web's and Telegram's word (re-audit N10).
        case .closed: return .settled("closed", "Closed")
        }
    }
}

struct Bubble: View {
    enum Style { case mine, agent, toYou }

    /// A small label over an agent's bubble: "Needs you", "Answered".
    struct Tag {
        var text: String
        var symbol: String
        var tint: Color

        /// How a settled item reads, one symbol per state on every screen.
        static func settled(_ state: String, _ text: String) -> Tag {
            let symbol =
                switch state {
                case "answered": "checkmark"
                case "resolved": "checkmark.circle"
                case "withdrawn": "arrow.uturn.backward"
                case "expired": "clock"
                default: "minus.circle"  // lost, closed, declined
                }
            return Tag(text: text, symbol: symbol, tint: Theme.Palette.muted)
        }
    }

    let text: String
    let style: Style
    let sender: String
    var caption: String?
    var tag: Tag?
    let date: Date?
    var tools: [TranscriptTurn.ToolCall] = []
    /// The long-press menu; Copy, Select text, Reply and Share by default.
    var menu: MessageMenu?
    /// The message this one replies to (in_reply_to), for its hint row.
    var inReplyTo: String?
    /// This message's own id, for a reply to it to link to.
    var messageId: String?

    private var mine: Bool { style == .mine }

    @Environment(ThreadReplies.self) private var replies: ThreadReplies?

    var body: some View {
        let reply = QuotedReply.split(text)
        // A reply carries just its words and links by id; an older one quoted.
        // Only a linked bubble reads the thread's map.
        let quoted = reply.quote ?? inReplyTo.flatMap { replies?.linked[$0] }
        let parts = Attachments.split(reply.body)
        HStack {
            if mine { Spacer(minLength: Theme.Space.xxl) }
            VStack(alignment: mine ? .trailing : .leading, spacing: Theme.Space.xs) {
                if let quoted { ReplyHint(quoted: quoted, replyId: inReplyTo, mine: mine) }
                if let tag {
                    Label(tag.text, systemImage: tag.symbol)
                        .font(.caption.weight(.semibold))
                        .foregroundStyle(tag.tint)
                } else if style == .toYou, let caption {
                    Label(caption, systemImage: "arrowshape.turn.up.left.fill")
                        .font(.caption.weight(.semibold))
                        .foregroundStyle(Theme.Palette.accent)
                }
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    if !parts.text.isEmpty {
                        MarkdownBody(parts.text)
                            .font(.body)
                            .foregroundStyle(mine ? Theme.Palette.onBubble : Theme.Palette.foreground)
                    }
                    ForEach(parts.files, id: \.self) { file in
                        Label((file as NSString).lastPathComponent, systemImage: "paperclip")
                            .font(.subheadline.weight(.medium))
                            .foregroundStyle(mine ? Theme.Palette.onBubble : Theme.Palette.foreground)
                    }
                    if !tools.isEmpty { FlowTools(tools: tools) }
                }
                .padding(.horizontal, Theme.Space.m)
                .padding(.vertical, Theme.Space.s + Theme.Space.xxs)
                .background(fill, in: .rect(cornerRadius: Theme.Radius.bubble, style: .continuous))
                // Only the bubble lifts on a long press, its own shape, while
                // the thread blurs behind it (ChatGPT, Messages).
                .contentShape(.contextMenuPreview, .rect(cornerRadius: Theme.Radius.bubble, style: .continuous))
                .contextMenu { menu ?? MessageMenu(text: text, date: date, messageId: messageId) }
                if mine, let caption {
                    Text(caption).font(.caption2).foregroundStyle(Theme.Palette.muted)
                }
            }
            if !mine { Spacer(minLength: Theme.Space.xxl) }
        }
        .accessibilityElement(children: .combine)
        .accessibilityLabel("\((tag?.text ?? caption).map { "\(sender), \($0)" } ?? sender): \(text)")
        .accessibilityValue(date.map { $0.formatted(.relative(presentation: .named)) } ?? "")
    }

    private var fill: Color {
        switch style {
        case .mine: Theme.Palette.bubble
        case .agent: Theme.Palette.agentBubble
        case .toYou: Theme.Palette.accentSoft
        }
    }
}

/// `[Attachment: <path>]` lines, the daemon's convention for a file sent with a
/// message, become paperclip rows instead of raw paths.
enum Attachments {
    static func split(_ text: String) -> (text: String, files: [String]) {
        var files: [String] = []
        let kept = text.components(separatedBy: "\n").filter { line in
            let trimmed = line.trimmingCharacters(in: .whitespaces)
            guard trimmed.hasPrefix("[Attachment: "), trimmed.hasSuffix("]") else { return true }
            files.append(String(trimmed.dropFirst("[Attachment: ".count).dropLast()))
            return false
        }
        return (kept.joined(separator: "\n").trimmingCharacters(in: .whitespacesAndNewlines), files)
    }
}

/// A message from another agent: quieter than the conversation itself.
private struct PeerMessageRow: View {
    let name: String
    let envelope: MessageEnvelope
    /// The message's text: the envelope's body, or a nudged message's own text.
    let text: String

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            Label("\(name) \(verb)", systemImage: envelope.kind == .ask ? "questionmark.bubble" : "arrow.down.left")
                .font(.caption.weight(.semibold))
                .foregroundStyle(Theme.Palette.muted)
            MarkdownBody(text)
                .font(.subheadline)
                .foregroundStyle(Theme.Palette.foreground)
        }
        .padding(Theme.Space.m)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Theme.Palette.sunken, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
        .contentShape(.contextMenuPreview, .rect(cornerRadius: Theme.Radius.card, style: .continuous))
        .accessibilityElement(children: .combine)
    }

    private var verb: String {
        switch envelope.kind {
        case .ask: "asked"
        case .broadcast: "broadcast"
        default: "wrote"
        }
    }
}

/// Under your open ask: where it stands, as the daemon reports it. Only a
/// running turn breathes (ChatGPT's dot); every other state is still text, as
/// Messages says Delivered.
private struct AskStatusLine: View {
    @Environment(AppModel.self) private var model
    let ask: AppModel.SentAsk
    let status: AppModel.AskStatus
    let peer: Peer
    @State private var nudging = false
    @State private var nudged = 0
    @State private var error: String?

    var body: some View {
        Group {
            switch status {
            case .working:
                ThinkingOrb(preset: .large)
                    .frame(maxWidth: .infinity, minHeight: Theme.Size.tapTarget, alignment: .leading)
                    .padding(.vertical, -Theme.Space.s)
                    .accessibilityElement()
                    .accessibilityLabel("\(model.name(peer)) is working on it")
            case .unanswered(let since):
                HStack(spacing: Theme.Space.s) {
                    TimelineView(.periodic(from: .now, by: 60)) { context in
                        Text("Not answered yet, sent \(since.ago(relativeTo: context.date))")
                    }
                    Spacer(minLength: Theme.Space.s)
                    if !model.isRemote(peer) {
                        Button(nudged > 0 ? "Nudged" : "Nudge", action: nudge)
                            .font(.footnote.weight(.semibold))
                            .disabled(nudging || nudged > 0)
                            .accessibilityIdentifier("conversation.nudge")
                    }
                }
                .frame(maxWidth: .infinity)
            default:
                Text(caption).frame(maxWidth: .infinity, alignment: .trailing)
            }
            if let error {
                Text(error).foregroundStyle(Theme.Palette.danger).frame(maxWidth: .infinity, alignment: .trailing)
            }
        }
        .font(.footnote)
        .foregroundStyle(status == .failed ? Theme.Palette.danger : Theme.Palette.muted)
        .accessibilityIdentifier("conversation.waiting")
        .sensoryFeedback(.impact(weight: .light), trigger: nudged)
        .animation(Theme.Motion.quick, value: status)
    }

    private var caption: String {
        switch status {
        case .sent: "Sent"
        case .delivered: "Delivered"
        case .offline: "Waits until \(model.name(peer)) is back"
        case .failed: "Not delivered"
        case .working, .unanswered: ""
        }
    }

    private func nudge() {
        nudging = true
        error = nil
        Task {
            do {
                try await model.nudge(ask)
                nudged += 1
            } catch {
                self.error = (error as? MeshError)?.errorDescription ?? error.localizedDescription
            }
            nudging = false
        }
    }

}

/// A thread with nothing in it yet: a greeting and one quiet question, centred,
/// as ChatGPT's home greets you ("Afternoon / What's on your list?").
private struct EmptyThread: View {
    @Environment(AppModel.self) private var model
    let peer: Peer
    let isHome: Bool

    var body: some View {
        CalmEmpty(
            title: isHome ? CalmEmpty.greeting(at: .now) : model.name(peer),
            line: isHome ? "What should your agents do?" : "What should \(model.name(peer)) do?"
        )
        .containerRelativeFrame(.vertical) { height, _ in height * 0.6 }
        .accessibilityIdentifier("conversation.empty")
    }
}

/// Grey bubbles while the first page loads, instead of a bare spinner.
private struct PlaceholderThread: View {
    var body: some View {
        VStack(spacing: Theme.Space.s) {
            ForEach(0..<4, id: \.self) { index in
                Bubble(
                    text: String(repeating: "Loading the conversation ", count: index % 2 == 0 ? 3 : 1), style: index == 2 ? .mine : .agent,
                    sender: "", date: nil)
            }
        }
        .redacted(reason: .placeholder)
        .accessibilityLabel("Loading the conversation")
    }
}

/// Tool calls as quiet chips: what the agent touched, not the full input.
struct FlowTools: View {
    let tools: [TranscriptTurn.ToolCall]

    var body: some View {
        ViewThatFits(in: .horizontal) {
            HStack(spacing: Theme.Space.xs) { chips }
            VStack(alignment: .leading, spacing: Theme.Space.xs) { chips }
        }
    }

    private var chips: some View {
        ForEach(Array(tools.prefix(4).enumerated()), id: \.offset) { _, tool in
            Text(tool.name)
                .font(Theme.Typeface.mono(.caption2, weight: .medium))
                .foregroundStyle(Theme.Palette.muted)
                .padding(.horizontal, Theme.Space.s)
                .padding(.vertical, Theme.Space.xxs)
                .background(Theme.Palette.page.opacity(0.6), in: .capsule)
        }
    }
}

// MARK: Sheets

/// Who the agent is and where it runs: tapping a contact's name in Messages.
struct AgentInfo: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    let peer: Peer
    var files: (() -> FilesEvidenceView)? = nil
    @State private var sharing = false
    @State private var detent = PresentationDetent.medium

    var body: some View {
        NavigationStack {
            List {
                Section {
                    LabeledContent("Status", value: peer.activityLabel)
                    if let focus = peer.description {
                        LabeledContent("Focus") { Text(focus).multilineTextAlignment(.trailing) }
                    }
                }
                Section {
                    // Where it runs (rfcs/machines.md): the machine, its kind and version.
                    if let id = model.machineName(peer) {
                        let machine = model.machines.first { $0.id == id }
                        LabeledContent("Machine", value: machine?.isHome == true ? "\(id) (home)" : id)
                            .accessibilityIdentifier("info.machine")
                        if let kind = machine?.kind, kind != "daemon" { LabeledContent("Kind", value: kind) }
                        if let version = machine?.version { LabeledContent("Repowire", value: version) }
                    }
                    if let path = peer.path {
                        LabeledContent("Folder") { Text(path).font(Theme.Typeface.mono(.footnote)).textSelection(.enabled) }
                    }
                    if let circle = peer.circle {
                        LabeledContent(
                            "Circle", value: peer.circleShared == false ? "\(CircleGroup(circle: circle).title), local only" : circle)
                    }
                }
                Section {
                    // The name agents and the CLI address it by.
                    LabeledContent("Address") {
                        // The daemon's address as given; an older daemon gives none.
                        Text(peer.address ?? "@\(peer.wireName)").font(
                            Theme.Typeface.mono(.footnote)
                        ).textSelection(.enabled)
                    }
                    if let backend = peer.backend { LabeledContent("Runtime", value: backend) }
                    if let runtimeModel = peer.model { LabeledContent("Model", value: runtimeModel) }
                    LabeledContent("Peer ID") { Text(peer.peerId).font(Theme.Typeface.mono(.footnote)).textSelection(.enabled) }
                }
                Section {
                    NavigationLink {
                        PeerRecallView(
                            peer: peer, machine: model.recallMachine(for: peer), machineLabel: model.machineName(peer) ?? "Home machine"
                        )
                        .onAppear { detent = .large }
                    } label: {
                        Label("Search history", systemImage: "magnifyingglass")
                    }
                    .accessibilityIdentifier("info.searchHistory")
                }
                if let files {
                    Section {
                        NavigationLink("Files in loaded messages") { files() }
                            .accessibilityIdentifier("info.files")
                    }
                }
                // Repowire's own read-only link, as `repowire share` makes it; a
                // link belongs to the agent's machine, so only home offers it here.
                if !model.isRemote(peer) {
                    Section {
                        Button("Share a link to this conversation", systemImage: "link") { sharing = true }
                            .accessibilityIdentifier("info.share")
                    }
                }
            }
            .sheet(isPresented: $sharing) { ShareConversationSheet(peer: peer) }
            .navigationTitle(model.name(peer))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) { Button(role: .close) { dismiss() } }
            }
        }
        .presentationDetents([.medium, .large], selection: $detent)
    }
}

// MARK: Errors

/// A failure in plain words, with a retry and the raw reason one tap away.
struct ErrorNote: View {
    let error: MeshError
    let retry: () -> Void
    @State private var details = false

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            Label(error.errorDescription ?? "Something went wrong.", systemImage: "exclamationmark.triangle")
                .font(.subheadline)
                .foregroundStyle(Theme.Palette.danger)
            HStack(spacing: Theme.Space.l) {
                Button("Try again", action: retry)
                if error.detail != nil {
                    Button(details ? "Hide details" : "Details") { details.toggle() }
                }
            }
            .font(.subheadline.weight(.medium))
            if details, let detail = error.detail {
                Text(detail).font(Theme.Typeface.mono(.caption)).foregroundStyle(Theme.Palette.muted).textSelection(.enabled)
            }
        }
        .padding(Theme.Space.m)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Theme.Palette.danger.opacity(0.08), in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
    }
}

extension Peer {
    /// Status in words, never colour alone.
    var activityLabel: String {
        if turnState == "awaiting_input" { return "Waiting for input" }
        if isWorking { return "Working" }
        return status.label
    }
}
