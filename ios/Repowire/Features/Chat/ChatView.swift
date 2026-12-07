import RepowireKit
import SwiftUI

/// Home: one agent at a time, the orchestrator by default. Ask and reply,
/// with questions and approvals answered where they were asked. The title
/// switches agent and says who else needs you.
struct ChatView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.scenePhase) private var scenePhase
    @State private var feed = ChatFeed()
    @State private var chat = ChatContext()
    @State private var follow = ThreadFollow()
    /// Never set to an edge: an edge position is applied again on every
    /// change of the room the composer leaves, and lands past the end of the
    /// thread (TestFlight 37). The end is an offset, from the thread's own
    /// geometry (`End`). The thread opens at its end by its initial-offset anchor.
    @State private var position = ScrollPosition()
    @State private var end = End()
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
    /// An older page is going in above: the size-change anchor lets go, so
    /// the rows on screen stay where they are, even on a thread that fits.
    @State private var prepending = false

    private var key: String? { model.chatKey }
    private var peer: Peer? { key.flatMap(model.peer(id:)) }
    private var rows: [ThreadRow] { ThreadRow.build(feed.items, outgoing: key.map(model.outgoing(to:)) ?? []) }

    /// The newest open ask from this agent that takes a written answer.
    private var openAsk: ConversationItem? {
        feed.items.last { $0.isOpenAsk && !$0.isApproval && $0.id != chat.dismissedAsk }
    }

    /// What the next send replies to: the message chosen, else the open ask.
    private var replyTarget: ConversationItem? { chat.replyTo ?? openAsk }

    var body: some View {
        NavigationStack {
            thread
                .safeAreaBar(edge: .bottom) { bottomBar }
                // The agent's Simplified view; Expanded opens its work.
                .safeAreaBar(edge: .top) {
                    if let key, let peer = model.peer(id: key) {
                        ViewSwitch(current: .simplified) { _ in model.showAgent(peer.peerId) }
                    }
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
            chat.replyTo = nil
            chat.dismissedAsk = nil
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
            LazyVStack(alignment: .leading, spacing: Theme.Space.s) {
                if feed.older != nil, landed {
                    ProgressView()
                        .frame(maxWidth: .infinity, minHeight: Theme.Size.tapTarget)
                        .onAppear { loadOlder() }
                }
                placeholder
                ForEach(rows) { row in
                    ThreadRowView(row: row, feed: feed)
                        .modifier(ReadWhenSeen(row: row, marked: $marked, active: scenePhase == .active && landed, viewport: viewport))
                }
            }
            .padding(.vertical, Theme.Space.s)
            .scrollTargetLayout()
        }
        .contentMargins(.horizontal, Theme.Space.l, for: .scrollContent)
        .scrollPosition($position)
        // Opens at the newest message; a thread shorter than the screen sits
        // at the top, and grows down from there.
        .defaultScrollAnchor(.bottom, for: .initialOffset)
        .defaultScrollAnchor(.top, for: .alignment)
        // At rest the thread sits at its end: never past it, held or not,
        // and until the reader takes hold, never short of it, as the thread
        // or the room for it changes (the keyboard, a growing draft, a
        // message growing). Re-pinned in each layout, never by a scroll
        // after it (that moves text mid-read). Not a size-change anchor: it
        // moved the offset past the end on each change to the composer, and
        // the screen went blank (TestFlight 37). SwiftUI also moves a
        // resting offset by itself after a layout, a top inset past the end
        // or part of a row short of it (#1002). Watches the whole geometry,
        // offset included: a change reported alone was missed when it came
        // with a scroll. Not while the reader's scroll moves (a flick's
        // bounce) or one of ours animates (the jump button's).
        .onScrollGeometryChange(for: ScrollGeometry.self, of: { $0 }) { _, new in
            let room = End.Room(new)
            end.room = room
            end.past = End.past(new)
            guard !follow.moving, !end.animating, !prepending, !rows.isEmpty else { return }
            guard end.past > 1 || (!follow.holding && end.past < -1) else { return }
            position.scrollTo(y: room.end)
        }
        .onScrollGeometryChange(for: CGFloat.self, of: \.containerSize.height) { _, height in viewport = height }
        .onScrollGeometryChange(for: Edge.self, of: Edge.init) { _, edge in
            follow.measured(atBottom: edge.atBottom, fits: edge.fits)
        }
        .onScrollPhaseChange { _, phase in
            end.animating = phase == .animating
            follow.reader(moving: phase == .tracking || phase == .interacting || phase == .decelerating)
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
        withAnimation(animated ? Theme.Motion.standard : nil) { position.scrollTo(y: end.room.end) }
    }

    /// The page above, keeping the reader's place on the row they were reading.
    private func loadOlder() {
        // The first row on screen, else the first row there is: never nothing.
        let anchor = visible.first ?? rows.first?.id
        prepending = true
        Task {
            defer { prepending = false }
            await feed.loadOlder(model)
            if let anchor { position.scrollTo(id: anchor, anchor: .top) }
        }
    }

    // MARK: Bottom bar

    private var bottomBar: some View {
        VStack(spacing: Theme.Space.xs) {
            if !feed.pinned.isEmpty { PinnedAsks(items: feed.pinned, feed: feed) }
            if let key {
                Composer(
                    key: key, focused: $chat.composing, attachments: $attachments, replyTo: replyTarget,
                    dismissReply: {
                        if chat.replyTo != nil { chat.replyTo = nil } else { chat.dismissedAsk = openAsk?.id }
                    }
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
        ToolbarItem(placement: .topBarTrailing) {
            Button("Settings", systemImage: "gearshape") { settings = true }
                .accessibilityIdentifier("chat.settings")
        }
    }

    /// The scroll view's facts the follow rules read.
    nonisolated struct Edge: Equatable {
        var atBottom: Bool
        var fits: Bool

        init(_ geometry: ScrollGeometry) {
            // containerSize already leaves out the insets; the visible rect
            // reaches under the composer, so its inset comes off the bottom.
            let visibleBottom = geometry.visibleRect.maxY - geometry.contentInsets.bottom
            atBottom = visibleBottom >= geometry.contentSize.height - Theme.Size.tapTarget
            fits = geometry.contentSize.height <= geometry.containerSize.height
        }
    }
}

/// Where the thread ends, from its newest geometry. Scrolls to the newest
/// go to this offset: scrolling to the last row by id landed elsewhere when
/// that row was taller than the room (the largest text), and depended on the
/// lazy stack's estimates for rows not yet drawn. Kept outside the view's
/// state, so a scroll never redraws the screen.
private final class End {
    var room = Room()
    /// How far past its end the thread sits; negative short of it.
    var past: CGFloat = 0
    /// A scroll of ours is animating (the jump button's).
    var animating = false

    /// The thread's height, and the room it has between the bars.
    nonisolated struct Room: Equatable {
        var content: CGFloat = 0
        var container: CGFloat = 0
        var inset: CGFloat = 0

        init() {}

        init(_ geometry: ScrollGeometry) {
            content = geometry.contentSize.height
            container = geometry.containerSize.height
            inset = geometry.contentInsets.bottom
        }

        /// The offset (`scrollTo(y:)`, from the content's top) that puts the
        /// end of the thread at the bottom of the room; the top for a thread
        /// that fits.
        var end: CGFloat { max(0, content - container) }
    }

    /// How far past its end the thread sits, negative short of it. A
    /// thread that fits ends at the top.
    static func past(_ geometry: ScrollGeometry) -> CGFloat {
        geometry.contentOffset.y + geometry.contentInsets.top + geometry.containerSize.height
            - max(geometry.contentSize.height, geometry.containerSize.height)
    }
}

/// This agent's open asks older than the loaded pages, pinned above the
/// composer and answerable there: the counts say they need you, so they are
/// never off screen. Paging up to one moves it into the thread.
private struct PinnedAsks: View {
    let items: [ConversationItem]
    let feed: ChatFeed
    /// Grows with the text size, so a pinned card is not clipped to a line.
    @ScaledMetric(relativeTo: .body) private var maxHeight = Theme.Size.pinnedAsks

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            Text(items.count == 1 ? "Earlier question" : "\(items.count) earlier questions")
                .font(.caption.weight(.semibold))
                .foregroundStyle(Theme.Palette.muted)
                .padding(.horizontal, Theme.Space.xs)
            ScrollView {
                VStack(spacing: Theme.Space.s) {
                    ForEach(items) { AskCard(item: $0, text: feed.body(of: $0)) }
                }
            }
            .scrollBounceBehavior(.basedOnSize)
            .frame(maxHeight: min(maxHeight, Theme.Size.pinnedAsksMax))
        }
        .padding(.horizontal, Theme.Space.m)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("chat.pinned")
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

/// A failure in plain words, with a retry.
struct ErrorNote: View {
    let error: MeshError
    let retry: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            Label(error.errorDescription ?? "Something went wrong.", systemImage: "exclamationmark.triangle")
                .font(.subheadline)
                .foregroundStyle(Theme.Palette.danger)
            Button("Try again", action: retry)
                .font(.subheadline.weight(.medium))
            if let detail = error.detail {
                Text(detail).font(Theme.Typeface.mono(.caption)).foregroundStyle(Theme.Palette.muted).textSelection(.enabled)
            }
        }
        .padding(Theme.Space.m)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Theme.Palette.danger.opacity(0.08), in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
    }
}
