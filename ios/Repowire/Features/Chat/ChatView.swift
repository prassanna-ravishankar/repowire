import RepowireKit
import SwiftUI

/// Home: one agent at a time, the orchestrator by default. Ask and reply,
/// with questions and approvals answered where they were asked. The title
/// switches agent and says who else needs you.
struct ChatView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.verticalSizeClass) private var verticalSize
    @Environment(\.scenePhase) private var scenePhase
    @State private var feed = ChatFeed()
    @State private var chat = ChatContext()
    @State private var follow = ThreadFollow()
    /// Never set to an edge: an edge position is applied again on every
    /// change of the room the composer leaves, and lands past the end of the
    /// thread (TestFlight 37). The end is an offset, from the thread's own
    /// geometry (`ThreadEnd`). The thread opens at its end by its initial-offset anchor.
    @State private var position = ScrollPosition()
    @State private var end = ThreadEnd()
    @State private var attachments: [PendingAttachment] = []
    @State private var switching = false
    @State private var settings = false
    /// Items marked read this session, so each is marked once.
    @State private var marked: Set<String> = []
    /// The rows on screen now, top first, for keeping place over older pages.
    @State private var visible: [String] = []
    /// The first page has landed at its newest message: until then nothing
    /// pages older or counts as seen (the lazy stack shows rows on its way down).
    @State private var landed = false
    /// The scroll view's visible height, for reading a message taller than it.
    @State private var viewport: CGFloat = 0
    /// The screen's height for the thread, bars included (`measuresRoom`).
    @Environment(\.askRoom) private var room
    /// An older page is going in above: the size-change anchor lets go, so
    /// the rows on screen stay where they are, even on a thread that fits.
    @State private var prepending = false
    @State private var place = ThreadPlace()
    /// The open ask the open pill went to last, so the next tap goes on.
    @State private var lastOpen: String?

    private var key: String? { model.chatKey }
    private var peer: Peer? { key.flatMap(model.peer(id:)) }
    /// The thread's content height and its open ask cards' spans, as drawn.
    @State private var contentHeight: CGFloat = 0
    @State private var askSpans: [ClosedRange<CGFloat>] = []
    /// Those and the viewport, taken together while nothing is pinned, the
    /// thread is not paging in and you are not typing: pinning takes the
    /// cards out of the thread and the strip takes from the viewport, so the
    /// last measure holds while they are pinned, until the room grows (#1347).
    @State private var askMeasure: AskMeasure?

    /// Resting at the thread's end, an open ask would sit across the top
    /// bar, its answers in view and its subject under the bar (a phone on its
    /// side): its open asks pin above the composer, where the strip shows
    /// each card whole, as Expanded's Needs you does.
    private var held: [ConversationItem] {
        // Resting at the end, the content's top edge in view: the top bar's
        // edge, as the viewport is the scroll view less its bars.
        guard let askMeasure else { return [] }
        let edge = askMeasure.height - askMeasure.viewport
        guard askMeasure.spans.contains(where: { $0.lowerBound < edge && edge < $0.upperBound }) else { return [] }
        return feed.items.openAsks
    }

    /// Measures the open asks while they are in the thread. Not while you
    /// type: the keyboard takes the room, and pinning then would move the
    /// thread under your typing, so the hold stays as it was, as Expanded's
    /// strip steps aside; the keyboard going gives the room back, and that
    /// measures again.
    private func measureAsks() {
        guard held.isEmpty, !prepending, !chat.composing else { return }
        askMeasure =
            askSpans.isEmpty || viewport <= 0 ? nil : AskMeasure(height: contentHeight, viewport: viewport, spans: askSpans)
    }

    /// The thread's items, less the asks held above the composer.
    private var threadItems: [ConversationItem] {
        let held = Set(held.map(\.id))
        return held.isEmpty ? feed.items : feed.items.filter { !held.contains($0.id) }
    }
    private var rows: [ThreadRow] { ThreadRow.build(threadItems, outgoing: key.map(model.outgoing(to:)) ?? []) }

    var body: some View {
        NavigationStack {
            thread
                .safeAreaBar(edge: .bottom) {
                    bottomBar
                }
                .onPreferenceChange(AskSpans.self) { spans in
                    MainActor.assumeIsolated {
                        askSpans = spans
                        measureAsks()
                    }
                }
                // More room (upright again, the keyboard away): measure again
                // from the thread, so a pin made for less room lets go.
                .onChange(of: room) { old, new in
                    if new > old { askMeasure = nil }
                }
                // The agent's Simplified view; Expanded opens its work.
                .safeAreaBar(edge: .top) {
                    VStack(spacing: 0) {
                        if verticalSize != .compact, let key, let peer = model.peer(id: key) {
                            ViewSwitch(current: .simplified) { _ in model.showAgent(peer.peerId) }
                        }
                        if openCount > 0 {
                            OpenPill(count: openCount) { nextOpen() }
                                .padding(.bottom, Theme.Space.xs)
                                .transition(.opacity)
                        }
                    }
                    .animation(Theme.Motion.quick, value: openCount)
                }
                .toolbar { toolbar }
                .navigationBarTitleDisplayMode(.inline)
                .sheet(isPresented: $switching) {
                    AgentSwitcher(selected: key) { picked in
                        switching = false
                        model.chatPeerId = picked
                    }
                }
                .sheet(isPresented: $settings) { SettingsView() }
                .sheet(item: $chat.reading) { ReadTextSheet(item: $0) }
        }
        .environment(chat)
        .task(id: "\(model.connectionGeneration)|\(key ?? "")") {
            feed.open(key)
            follow.reset()
            landed = false
            marked = []
            chat.reset()
            lastOpen = nil
            askMeasure = nil
            await feed.reload(model)
        }
        .onChange(of: model.conversationSignal) { Task { await feed.reload(model) } }
        // An agent on another machine: its chat is on that machine's stream.
        // Its machine is known once the roster loads, so that restarts it.
        .task(id: "\(key ?? "")|\(peer?.machineId ?? "")") { if let key { await model.follow(remote: key) } }
        // Back in front: what is on screen now counts as seen.
        .onChange(of: scenePhase) { _, phase in if phase == .active { markVisible() } }
    }

    // MARK: Thread

    private var thread: some View {
        ScrollView {
            ThreadStack(items: rows, spacing: Theme.Space.s, place: place) {
                if feed.older != nil, landed {
                    ProgressView()
                        .frame(maxWidth: .infinity, minHeight: Theme.Size.tapTarget)
                        .onAppear { loadOlder() }
                }
                placeholder
            } row: { row in
                ThreadRowView(row: row, feed: feed)
                    .modifier(ReadWhenSeen(row: row, marked: $marked, active: scenePhase == .active && landed, viewport: viewport))
            }
            .padding(.vertical, Theme.Space.s)
            // A thread shorter than its room sits at the bottom of it, its
            // newest message by the composer, as Messages does. Laid out here,
            // not by a bottom alignment anchor: that pads the top inset while
            // the thread is empty and keeps it for frames after the rows land,
            // so the thread read as scrolled up and the jump button flashed.
            .frame(minHeight: rows.isEmpty ? 0 : viewport, alignment: .bottom)
            .placeContent()
        }
        .contentMargins(.horizontal, Theme.Space.l, for: .scrollContent)
        .accessibilityIdentifier("list.thread")
        .scrollPosition($position)
        // Opens at the newest message.
        .defaultScrollAnchor(.bottom, for: .initialOffset)
        .defaultScrollAnchor(.top, for: .alignment)
        .keepsPlace(place, position: $position)
        .restsAtEnd(end, follow: $follow, position: $position) { prepending || place.holding || rows.isEmpty }
        .onScrollGeometryChange(for: CGFloat.self, of: \.containerSize.height) { _, height in
            viewport = height
            measureAsks()
        }
        .onScrollGeometryChange(for: CGFloat.self, of: \.contentSize.height) { _, height in
            contentHeight = height
            measureAsks()
        }
        .onScrollTargetVisibilityChange(idType: String.self) { visible = $0 }
        .onChange(of: rows.map(\.id)) { old, new in arrived(old: old, new: new) }
        // Over the thread, at the bottom of its safe area, so just above the
        // bar: in the bar, showing it took room from the thread, which moved
        // the thread off its end, which showed it again, round and round;
        // hung outside the bar, it took no taps.
        .overlay(alignment: .bottom) {
            if follow.showsJump {
                JumpButton(unseen: follow.unseen) {
                    follow.jumped()
                    scrollToBottom(animated: true)
                }
                .padding(.bottom, Theme.Space.s)
                .transition(.opacity.combined(with: .scale(scale: 0.8)))
            }
        }
        .animation(Theme.Motion.quick, value: follow.showsJump)
        .scrollDismissesKeyboard(.interactively)
        .scrollEdgeEffectStyle(.hard, for: [.top, .bottom])
        .background(Theme.Palette.page)
        .tint(Theme.Palette.accent)
        .attachmentDrop(into: $attachments)
        .simultaneousGesture(TapGesture().onEnded { chat.composing = false })
    }

    @ViewBuilder private var placeholder: some View {
        if feed.unsupported {
            ContentUnavailableView {
                Label("Needs a laptop update", systemImage: "arrow.down.circle")
            } description: {
                Text("Update the daemon on your computer to see conversations here.")
            }
            .accessibilityIdentifier("conversation.needsUpdate")
        } else if let error = feed.error, feed.items.isEmpty {
            ErrorNote(error: error) { Task { await feed.reload(model) } }
        } else if feed.items.isEmpty, rows.isEmpty, !feed.loading {
            CalmEmpty(title: key.map(model.name(key:)) ?? "No orchestrator", line: emptyLine)
                .containerRelativeFrame(.vertical) { height, _ in height * 0.6 }
                .accessibilityIdentifier("conversation.empty")
        }
    }

    private var emptyLine: String {
        guard let key else { return "Start an orchestrator, or pick an agent above." }
        return "What should \(model.name(key: key)) do?"
    }

    /// New rows at the end: follow them, or count them as unseen.
    private func arrived(old: [String], new: [String]) {
        guard let ids = ThreadFollow.added(old: old, new: new) else {
            // A first page or a different thread: land on its newest message.
            if !new.isEmpty, !landed { land() }
            return
        }
        let fresh = Set(ids)
        let added = rows.filter { fresh.contains($0.id) && $0.isMessage }
        guard !added.isEmpty else { return }
        let fromReader = added.contains(where: \.isYours)
        if follow.arrived(added.filter { !$0.isYours }.count + (fromReader ? 1 : 0), fromReader: fromReader) {
            scrollToBottom(animated: true)
        }
    }

    /// The first landing at the newest message, then reading starts.
    private func land() {
        scrollToBottom(animated: false)
        Task {
            try? await Task.sleep(for: .milliseconds(200))
            landed = true
            markVisible()
        }
    }

    /// Unread rows on screen now, marked once each (the app came to the
    /// front, or the thread landed under them).
    private func markVisible() {
        guard scenePhase == .active, landed else { return }
        let shown = Set(visible)
        for item in feed.items where shown.contains(item.id) && item.isUnreadForHuman && !marked.contains(item.id) {
            marked.insert(item.id)
            Task { await model.markRead(item) }
        }
    }

    private func scrollToBottom(animated: Bool) {
        guard !rows.isEmpty else { return }
        // A lazy stack estimates heights it has not drawn; once they settle,
        // the geometry handler lands it on the true end.
        withAnimation(animated ? Theme.Motion.standard : nil) { position.scrollTo(y: end.y) }
    }

    /// The page above, keeping the reader's place on the row they were reading.
    private func loadOlder() {
        prepending = true
        Task {
            defer { prepending = false }
            // The first row on screen as the page lands, else the first row
            // there is: never nothing.
            await feed.loadOlder(model) { land in place.keep(visible.first ?? rows.first?.id, land: land) }
        }
    }

    // MARK: Open asks

    /// Questions and approvals waiting on the human in this thread: in it,
    /// or pinned above the composer when older than the pages loaded.
    private var openCount: Int {
        Set(feed.items.openAsks.map(\.id)).union(feed.pinned.map(\.id)).count
    }

    /// The open pill's tap: the oldest open ask in the thread, then the
    /// next on each tap, round again after the newest. One pinned above the
    /// composer is already in view.
    private func nextOpen() {
        // A tap that once showed no effect on CI (#1384): the trace says
        // whether this ran, where it aimed, and how each re-aim went.
        #if DEBUG
            SpeechAudit.note("Open tapped")
        #endif
        guard let next = threadItems.nextOpenAsk(after: lastOpen) else {
            #if DEBUG
                SpeechAudit.note("Open: none in the thread")
            #endif
            return
        }
        #if DEBUG
            SpeechAudit.note("Open: going to \(next.id)")
        #endif
        lastOpen = next.id
        follow.jumpedBack()
        withAnimation(Theme.Motion.standard) { position.scrollTo(id: next.id, anchor: .top) }
        // The lazy stack aims by its estimates for rows it has not drawn,
        // and falls short at large text (frames: short by a screen, then by
        // a message). Each try draws the rows on the way, so it aims again
        // until the ask is the top row, a few times at most.
        Task {
            for _ in 0..<6 {
                try? await Task.sleep(for: .milliseconds(250))
                guard lastOpen == next.id, visible.first != next.id else {
                    #if DEBUG
                        SpeechAudit.note(lastOpen == next.id ? "Open: at its ask" : "Open: moved on")
                    #endif
                    return
                }
                #if DEBUG
                    SpeechAudit.note("Open: re-aimed, top \(visible.first ?? "none")")
                #endif
                position.scrollTo(id: next.id, anchor: .top)
            }
        }
    }

    // MARK: Bottom bar

    private var bottomBar: some View {
        VStack(spacing: Theme.Space.xs) {
            if !feed.pinned.isEmpty || !held.isEmpty {
                PinnedAsks(
                    title: !held.isEmpty
                        ? "Needs you" : feed.pinned.count == 1 ? "Earlier question" : "\(feed.pinned.count) earlier questions",
                    items: feed.pinned + held, feed: feed, identifier: "chat.pinned", room: room, restatesCards: !held.isEmpty
                )
            }
            if let key {
                Composer(
                    key: key, focused: $chat.composing, attachments: $attachments, replyTo: chat.replyTo,
                    dismissReply: { chat.dismissReply() }
                ) {
                    chat.replyTo = nil
                }
            }
        }
    }

    // MARK: Toolbar

    @ToolbarContentBuilder private var toolbar: some ToolbarContent {
        ToolbarItem(placement: .principal) {
            SwitcherTitle(key: key, elsewhere: model.needsYouElsewhere(than: key), unread: model.unreadElsewhere(than: key)) {
                switching = true
            }
        }
        if verticalSize == .compact, let key, let peer = model.peer(id: key) {
            ToolbarItem(placement: .topBarTrailing) {
                ViewSwitch(current: .simplified, inBar: true) { _ in model.showAgent(peer.peerId) }
            }
        }
        ToolbarItem(placement: .topBarTrailing) {
            Button("Settings", systemImage: "gearshape") { settings = true }
                .accessibilityIdentifier("chat.settings")
        }
    }
}

/// This agent's open asks older than the loaded pages, pinned above the
/// composer and answerable there: the counts say they need you, so they are
/// never off screen. Paging up to one moves it into the thread.
/// Open asks above the composer, as the thread's cards: Chat's earlier
/// questions, Expanded's Needs you. Each leaves once answered.
struct PinnedAsks: View {
    let title: String
    let items: [ConversationItem]
    let feed: ChatFeed
    let identifier: String
    /// The screen's height for the thread, bars included. The strip takes a
    /// third of it at every size and on either side: its cards' bodies give
    /// way to fit, down to a line, and their chips always show.
    let room: CGFloat
    /// The title says only what each card's own header does (Needs you over
    /// Approval needed or Question): on a phone on its side, where a line is
    /// an eighth of the height, it gives way (#1203).
    var restatesCards = false
    @Environment(\.verticalSizeClass) private var verticalSize
    /// Grows with the text size; only until the room is measured.
    @ScaledMetric(relativeTo: .body) private var maxHeight = Theme.Size.pinnedAsks
    @State private var titleHeight: CGFloat = 0
    /// The first card, whole: the strip never cuts it, however short the room.
    @State private var firstHeight: CGFloat = 0

    private var showsTitle: Bool { !(restatesCards && verticalSize == .compact) }

    /// The room for its cards: a third of the room, less its title.
    private var cardRoom: CGFloat {
        guard room > 0 else { return min(maxHeight, Theme.Size.pinnedAsksMax) }
        return room / 3 - (showsTitle ? titleHeight + Theme.Space.xs : 0)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            if showsTitle {
                Text(title)
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(Theme.Palette.muted)
                    .padding(.horizontal, Theme.Space.xs)
                    .onGeometryChange(for: CGFloat.self, of: \.size.height) { titleHeight = $0 }
            }
            // As tall as its cards (a scroll view's ideal height), scrolling
            // only past its room; never shorter than the first card.
            ScrollView {
                VStack(spacing: Theme.Space.s) {
                    ForEach(items) { item in
                        AskCard(item: item, text: feed.body(of: item), compact: true, fits: cardRoom)
                            .onGeometryChange(for: CGFloat.self, of: \.size.height) { if item.id == items.first?.id { firstHeight = $0 } }
                    }
                }
            }
            .scrollBounceBehavior(.basedOnSize)
            .frame(maxHeight: max(cardRoom, firstHeight))
            .fixedSize(horizontal: false, vertical: true)
        }
        .padding(.horizontal, Theme.Space.m)
        // A third of the screen holds a card's header, a few lines and its
        // chips only up to the first accessibility size; past it, the card
        // would be its chips alone. A tap on the body reads it at any size.
        .dynamicTypeSize(...DynamicTypeSize.accessibility1)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier(identifier)
    }
}

/// Marks an unread item read once at least half of it has been on screen
/// with the app in front: the web's rule, so counts agree everywhere. A
/// message taller than two screens counts once it fills the screen.
private struct ReadWhenSeen: ViewModifier {
    @Environment(AppModel.self) private var model
    let row: ThreadRow
    @Binding var marked: Set<String>
    let active: Bool
    let viewport: CGFloat
    @State private var height: CGFloat = 0

    func body(content: Content) -> some View {
        if case .item(let item) = row, item.isUnreadForHuman, !marked.contains(item.id) {
            content
                .onGeometryChange(for: CGFloat.self, of: \.size.height) { height = $0 }
                .onScrollVisibilityChange(threshold: ThreadFollow.readThreshold(viewport: viewport, height: height)) { shown in
                    guard shown, active, !marked.contains(item.id) else { return }
                    marked.insert(item.id)
                    Task { await model.markRead(item) }
                }
        } else {
            content
        }
    }
}

/// Back to the newest message: a round glass chip, with how many arrived
/// while you read.
/// "2 open": the questions and approvals waiting on you in this thread. A
/// tap goes to the next one.
private struct OpenPill: View {
    let count: Int
    let action: () -> Void

    var body: some View {
        Button(action: action) {
            Label("\(count) open", systemImage: "questionmark.bubble")
                .font(.footnote.weight(.semibold))
                .monospacedDigit()
                .contentTransition(.numericText())
                .foregroundStyle(Theme.Palette.onAccent)
                .padding(.horizontal, Theme.Space.m)
                .padding(.vertical, Theme.Space.xs)
                .background(Theme.Palette.accentFill, in: .capsule)
                .frame(minHeight: Theme.Size.tapTarget)
                .contentShape(.capsule)
        }
        .buttonStyle(.plain)
        // Chrome beside the view switch: at the largest sizes it would take
        // a third of the thread.
        .dynamicTypeSize(...DynamicTypeSize.accessibility1)
        .accessibilityLabel("\(count) open")
        .accessibilityHint("Goes to the next question waiting on you")
        .accessibilityIdentifier("conversation.open")
        .animation(Theme.Motion.quick, value: count)
    }
}

private struct JumpButton: View {
    let unseen: Int
    let action: () -> Void

    var body: some View {
        Button(action: action) {
            HStack(spacing: Theme.Space.xs) {
                Image(systemName: "arrow.down")
                    .font(.subheadline.weight(.semibold))
                if unseen > 0 {
                    Text("\(unseen) new")
                        .font(.footnote.weight(.semibold))
                        .monospacedDigit()
                        .contentTransition(.numericText())
                }
            }
            .foregroundStyle(unseen > 0 ? Theme.Palette.onAccent : Theme.Palette.foreground)
            .padding(.horizontal, unseen > 0 ? Theme.Space.m : 0)
            .frame(minWidth: Theme.Size.roundButton, minHeight: Theme.Size.roundButton)
            .background {
                if unseen > 0 { Capsule().fill(Theme.Palette.accentFill) }
            }
            .glassEffect(.regular.interactive(), in: .capsule)
            .frame(minHeight: Theme.Size.tapTarget)
            .contentShape(.capsule)
        }
        .buttonStyle(.plain)
        .accessibilityLabel("Jump to latest")
        .accessibilityValue(unseen > 0 ? "\(unseen) new" : "")
        .accessibilityIdentifier("conversation.jump")
        .animation(Theme.Motion.quick, value: unseen)
    }
}

/// A failure in plain words, with a retry. Not for a refused key: a retry
/// can't fix that, and the connection banner already says it, with the fix.
struct ErrorNote: View {
    let error: MeshError
    let retry: () -> Void

    var body: some View {
        if error != .unauthorized { note }
    }

    private var note: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            Label(error.errorDescription ?? "Something went wrong.", systemImage: "exclamationmark.triangle")
                .font(.subheadline)
                .foregroundStyle(Theme.Palette.danger)
            Button("Try again", action: retry)
                .font(.subheadline.weight(.medium))
            if let detail = error.detail {
                ExactText(detail).font(Theme.Typeface.mono(.caption)).foregroundStyle(Theme.Palette.muted).textSelection(.enabled)
            }
        }
        .padding(Theme.Space.m)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Theme.Palette.danger.opacity(0.08), in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
    }
}

/// The thread's height, its viewport and where its open ask cards sit in
/// it, taken together, for Chat's pin.
nonisolated struct AskMeasure: Equatable {
    let height: CGFloat
    let viewport: CGFloat
    let spans: [ClosedRange<CGFloat>]
}
