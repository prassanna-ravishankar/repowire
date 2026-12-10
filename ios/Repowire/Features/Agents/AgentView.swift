import RepowireKit
import SwiftUI

/// Navigation value for an agent: a peer_id, never a name.
nonisolated struct AgentLink: Hashable {
    let peerId: String
    /// A turn to open at (`session_id:turn_id`), from Chat's turn line.
    var turn: String?
}

/// One agent's work: each turn's prompt, its tool calls with their state, and
/// the subagents those calls started, as the daemon groups them (#965). Live:
/// each chat turn event reads the timeline again, at the depth loaded, so
/// older work paged in stays (TimelineWindow). Message opens its Chat.
struct AgentView: View {
    @Environment(AppModel.self) private var model
    let peerId: String
    /// A turn to open at (`session_id:turn_id`), from Chat's turn line.
    var turn: String?
    /// The turn it opened at, marked for a moment; and whether the view
    /// still rests there, until the reader scrolls (the end rule waits).
    @State private var opened: String?
    @State private var placed = false
    /// The keyboard is up: Needs you steps aside. Set once it has shown and
    /// cleared once it has hidden, so the bar never changes with the keyboard in
    /// one layout (that left a blank band the strip's height, 1 run in 4).
    @State private var typing = false
    /// The screen's height for the work, bars included: the Needs you strip
    /// takes a share.
    @State private var room: CGFloat = 0
    @State private var window = TimelineWindow()
    @State private var loaded = false
    @State private var loadingOlder = false
    @State private var keep = Keep()
    /// What the reader opened in the rows, and the tool call whose sheet is
    /// up: the thread's, so a row rebuilt under them keeps them (#1007).
    @State private var reading = ThreadReading()
    @State private var openedCall: OpenedCall?
    @State private var error: MeshError?
    @State private var olderError: MeshError?
    @State private var info = false
    @State private var terminal = false
    // Not tracking ids: a tracked row is re-aligned on every content change,
    // which fights keeping the reader's row in place.
    @State private var position = ScrollPosition()
    @State private var refetch = TimelineRefetch()
    @State private var follow = ThreadFollow()
    @State private var end = ThreadEnd()
    /// Its conversation, read as Chat reads it, for the ask a send answers.
    @State private var feed = ChatFeed()
    @State private var chat = ChatContext()
    @State private var attachments: [PendingAttachment] = []

    private var peer: Peer? { model.peer(id: peerId) }

    var body: some View {
        Group {
            if let peer {
                work(peer)
            } else {
                ContentUnavailableView {
                    Label("Agent not connected", systemImage: "bolt.horizontal.circle")
                } description: {
                    Text("This agent left the mesh.")
                }
            }
        }
        .background(Theme.Palette.page)
        .navigationBarTitleDisplayMode(.inline)
    }

    private func work(_ peer: Peer) -> some View {
        ScrollView {
            ThreadStack(items: shown, spacing: Theme.Space.l) {
                // Older work on request, as on the web: the row in view stays put.
                if window.older != nil {
                    VStack(spacing: Theme.Space.xxs) {
                        Button(loadingOlder ? "Loading" : "Load older") { loadOlder(peer) }
                            .font(.footnote.weight(.medium))
                            .disabled(loadingOlder)
                            .frame(minHeight: Theme.Size.tapTarget)
                            .accessibilityIdentifier("agent.older")
                        if let olderError {
                            Text(olderError.localizedDescription)
                                .font(.caption)
                                .foregroundStyle(Theme.Palette.danger)
                        }
                    }
                    .frame(maxWidth: .infinity)
                }
                if let error, window.items.isEmpty {
                    ErrorNote(error: error) { Task { await reload(peer) } }
                } else if loaded, shown.isEmpty {
                    CalmEmpty(title: "No turns yet", line: "What \(model.name(peer)) does shows here as it works.")
                        .containerRelativeFrame(.vertical) { height, _ in height * 0.6 }
                } else if !loaded {
                    ProgressView().frame(maxWidth: .infinity, minHeight: Theme.Size.tapTarget)
                }
            } row: { item in
                TurnView(turn: item.turn, row: item.id)
                    // Marked a little past its edges, so the tint frames the text.
                    .background {
                        RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous)
                            .fill(opened == item.id ? Theme.Palette.accent.opacity(0.12) : .clear)
                            .padding(-Theme.Space.s)
                    }
                    .animation(Theme.Motion.standard, value: opened)
                    .modifier(KeepPlace(id: item.id, first: item.id == shown.first?.id, keep: keep, position: $position))
            }
            .padding(.vertical, Theme.Space.m)
        }
        .contentMargins(.horizontal, Theme.Space.l, for: .scrollContent)
        .environment(\.toolCallReader, reader(peer))
        .environment(\.reading, $reading)
        .environment(\.openedCall, $openedCall)
        .sheet(item: $openedCall) { ToolCallSheet(opened: $0).environment(\.toolCallReader, reader(peer)) }
        // Only for the work still loaded.
        .onChange(of: window.items.map(\.id)) { _, ids in reading.keep(rows: ids) }
        .scrollPosition($position)
        .defaultScrollAnchor(.bottomLeading, for: .initialOffset)
        .defaultScrollAnchor(.topLeading, for: .alignment)
        // At the bottom, stay there as the work grows, the text size changes
        // or the composer and keyboard take room, as Chat does; scrolled up,
        // stay put. Not while older work lands above the reader's row.
        .restsAtEnd(end, follow: $follow, position: $position) { keep.held != nil || shown.isEmpty || placed }
        .onChange(of: follow.moving) { if follow.moving { placed = false } }
        .onScrollGeometryChange(for: CGFloat.self) { geometry in
            geometry.contentOffset.y + geometry.contentInsets.top
        } action: { _, offset in
            keep.offset = offset
        }
        .refreshable {
            refetch.read(at: .now)
            await reload(peer)
        }
        // Its Expanded view; Simplified opens its conversation in Chat.
        .safeAreaBar(edge: .top) {
            ViewSwitch(current: .expanded) { _ in model.showChat(model.conversationKey(peer)) }
        }
        // Chat's composer: a plain send unless a question's Reply attached
        // it. A send brings the reader to the newest work, where it lands as
        // a prompt. Above it: each question or approval waiting on you, as
        // Chat's card, answered by its chips or Reply; it leaves once answered. While
        // you type it steps aside: with the keyboard up it would leave the
        // work no room at large text.
        .safeAreaBar(edge: .bottom) {
            VStack(spacing: Theme.Space.xs) {
                if !feed.needsYou.isEmpty && !typing {
                    PinnedAsks(title: "Needs you", items: feed.needsYou, feed: feed, identifier: "agent.needsYou", room: room)
                }
                Composer(
                    key: model.conversationKey(peer), focused: $chat.composing, attachments: $attachments,
                    replyTo: chat.replyTo, dismissReply: { chat.dismissReply() }
                ) {
                    chat.replyTo = nil
                    follow.jumped()
                    position.scrollTo(y: end.y)
                }
            }
            .environment(chat)
        }
        // Measured outside the bars: inside, the strip's own height took
        // from the room it is a share of, and it shrank with each layout.
        .onGeometryChange(for: CGFloat.self, of: \.size.height) { room = $0 }
        .sheet(item: $chat.reading) { ReadTextSheet(item: $0) }
        .scrollDismissesKeyboard(.interactively)
        .attachmentDrop(into: $attachments)
        .simultaneousGesture(TapGesture().onEnded { chat.composing = false })
        .onReceive(NotificationCenter.default.publisher(for: UIResponder.keyboardDidShowNotification)) { _ in typing = true }
        .onReceive(NotificationCenter.default.publisher(for: UIResponder.keyboardDidHideNotification)) { _ in typing = false }
        .toolbar {
            ToolbarItem(placement: .principal) {
                VStack(spacing: 0) {
                    ExactText(model.name(peer)).font(.headline).lineLimit(1)
                    HStack(spacing: Theme.Space.xs) {
                        PeerActivity(peer: peer)
                        Text(peer.activityLabel)
                    }
                    .font(.caption2)
                    .foregroundStyle(Theme.Palette.muted)
                    .lineLimit(1)
                }
                .accessibilityElement(children: .combine)
            }
            // Its pane, for an agent that runs in one (not ACP), once the
            // daemon redacts panes (#665).
            if model.showsTerminal, peer.paneId != nil {
                ToolbarItem(placement: .topBarTrailing) {
                    Button("Terminal", systemImage: "apple.terminal") { terminal = true }
                        .accessibilityIdentifier("agent.terminal")
                }
            }
            ToolbarItem(placement: .topBarTrailing) {
                Button("About", systemImage: "info.circle") { info = true }
                    .accessibilityIdentifier("agent.info")
            }
        }
        .navigationDestination(isPresented: $terminal) { TerminalView(peer: peer) }
        .sheet(isPresented: $info) { AgentInfo(peer: peer) }
        .task {
            refetch.read(at: .now)
            await reload(peer, around: turn)
            if let turn { open(at: turn) }
        }
        // Each chat turn event reads it again, coalesced as the web does
        // (TimelineRefetch): trailing, a second apart, never starved by a burst.
        .onTurn(of: peer.peerId) {
            guard let wait = refetch.event(at: .now) else { return }
            Task {
                try? await Task.sleep(for: .seconds(wait))
                refetch.read(at: .now)
                await reload(peer)
            }
        }
        // An agent on another machine: its turns are on that machine's stream.
        .task { await model.follow(remote: model.conversationKey(peer)) }
        .task(id: "\(model.connectionGeneration)|\(model.conversationKey(peer))") {
            feed.open(model.conversationKey(peer))
            chat.reset()
            await feed.reload(model)
        }
        .onChange(of: model.conversationSignal) { Task { await feed.reload(model) } }
    }

    /// What reads as work: prompts and turns, not recalled memory or the
    /// runtime's own notes, and not an empty turn with nothing to show.
    private func reader(_ peer: Peer) -> ToolCallReader {
        ToolCallReader { id, session in try await model.toolCall(id, of: peer, session: session) }
    }

    private var shown: [RecallItem] {
        window.items.filter { item in
            let turn = item.turn
            if turn.role == "user" {
                let kind = turn.envelope?.kind
                return kind != .recall && kind != .system
            }
            return !turn.text.isEmpty || !(turn.toolCalls ?? []).isEmpty
        }
    }

    /// The newest work, read at the depth loaded and laid over it; `around`
    /// a turn, from just before it. A turn the daemon no longer holds in the
    /// newest 500 items, or a daemon without `around`, reads the newest.
    private func reload(_ peer: Peer, around: String? = nil) async {
        do {
            var page: TimelinePage?
            if let around {
                do {
                    page = try await model.timeline(of: peer, limit: window.readLimit, before: nil, around: around)
                } catch MeshError.server(let status, _) where status == 404 || status == 400 {
                    page = nil
                }
            }
            // An older page landing meanwhile is kept: the read joins below it.
            if page == nil { page = try await model.timeline(of: peer, limit: window.readLimit, before: nil) }
            if let page { window.reread(page) }
            error = nil
        } catch is CancellationError {
            return
        } catch {
            self.error = error as? MeshError ?? .server(status: 0, message: error.localizedDescription)
        }
        loaded = true
    }

    /// Shows the turn opened from Chat at the top, marked for a moment. It
    /// stays there until the reader scrolls; a turn not loaded leaves the
    /// newest work in view.
    private func open(at turn: String) {
        guard let item = shown.first(where: { "\($0.sessionId ?? ""):\($0.turnId ?? "")" == turn }) else { return }
        placed = true
        opened = item.id
        position.scrollTo(id: item.id, anchor: .topLeading)
        Task {
            try? await Task.sleep(for: .seconds(2))
            opened = nil
        }
    }

    /// The page before what is loaded goes above it; the rows in view stay
    /// where they are.
    private func loadOlder(_ peer: Peer) {
        guard let cursor = window.older, !loadingOlder else { return }
        loadingOlder = true
        Task {
            defer { loadingOlder = false }
            olderError = nil
            do {
                let page = try await model.timeline(of: peer, limit: TimelineWindow.page, before: cursor)
                guard window.older == cursor else { return }
                // The row first loaded is the one under the control, where
                // the reader is: it goes back to the top it had.
                let held = keep.first
                keep.held = held
                window.prepend(page)
                loadingOlder = false
                // The row lets go once it is back (KeepPlace); this only
                // covers a row that never reports again.
                try? await Task.sleep(for: .seconds(2))
                if keep.held?.id == held?.id { keep.held = nil }
            } catch is CancellationError {
                return
            } catch {
                olderError = error as? MeshError ?? .server(status: 0, message: error.localizedDescription)
            }
        }
    }
}

/// Keeps the reader's row where it was while an older page lands above it,
/// as the web's keep() does: by that row's own top on screen, since the
/// content's height counts estimates for rows not yet drawn. Kept outside the
/// view's state, so scrolling never redraws the screen.
private final class Keep {
    /// The scroll offset from the content's top.
    var offset: CGFloat = 0
    /// The first loaded row and its top on screen.
    var first: (id: String, top: CGFloat)?
    /// The row an older page keeps in place while it lands.
    var held: (id: String, top: CGFloat)?
}

/// Reports the first row's top, and moves the scroll by however far the held
/// row is from where it was.
private struct KeepPlace: ViewModifier {
    let id: String
    let first: Bool
    let keep: Keep
    @Binding var position: ScrollPosition

    func body(content: Content) -> some View {
        content.onGeometryChange(for: CGFloat.self) {
            $0.frame(in: .scrollView).minY
        } action: { top in
            if let held = keep.held, held.id == id {
                // Rows above settle their heights over a few layouts, and a
                // scroll lands a layout or more later: correct until it is
                // back, then let go.
                if abs(top - held.top) > 0.5 {
                    position.scrollTo(y: keep.offset + top - held.top)
                } else {
                    keep.held = nil
                }
            } else if first, keep.held == nil {
                keep.first = (id, top)
            }
        }
    }
}

/// One turn: what the agent was asked, or what it did and said.
private struct TurnView: View {
    let turn: TranscriptTurn
    /// Its row in the thread, which keeps what the reader opened in it.
    let row: String

    var body: some View {
        if turn.role == "user" {
            Prompt(turn: turn, row: row)
        } else {
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                if let calls = turn.toolCalls, !calls.isEmpty {
                    // Counted as Chat's turn line counts: its own calls, and
                    // the calls that started a subagent (TurnSummary).
                    if let counts = TurnSummary.counts(tools: calls.count, subagents: calls.count { $0.subagent != nil }) {
                        Text(counts)
                            .font(.caption.monospacedDigit())
                            .foregroundStyle(Theme.Palette.muted)
                            .accessibilityIdentifier("turn.counts")
                    }
                    CallList(calls: calls, depth: 0, session: turn.sessionId, row: row, path: "")
                }
                if !turn.text.isEmpty {
                    MarkdownBody(turn.text)
                        .font(.body)
                        .foregroundStyle(Theme.Palette.foreground)
                        .textSelection(.enabled)
                }
                if let date = turn.date {
                    Text(date, format: .dateTime.hour().minute())
                        .font(.caption)
                        .foregroundStyle(Theme.Palette.muted)
                }
            }
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier("turn.\(turn.turnId)")
        }
    }
}

/// What the agent was asked: who asked, and the start of it.
private struct Prompt: View {
    @Environment(\.reading) private var reading
    let turn: TranscriptTurn
    let row: String

    private var open: Bool {
        get { reading.wrappedValue[row: row, part: "prompt"] ?? false }
        nonmutating set { reading.wrappedValue[row: row, part: "prompt"] = newValue }
    }

    private var envelope: MessageEnvelope? { turn.envelope }

    private var from: String {
        switch envelope?.sender {
        case .human: "You"
        case .peer(let name): "@\(name)"
        case .terminal: "You"
        default: "Prompt"
        }
    }

    /// Where your own words came from, when not this app or the web.
    private var source: String? {
        if case .terminal = envelope?.sender { return "typed in terminal" }
        return nil
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
            HStack(spacing: Theme.Space.xs) {
                Image(systemName: "arrow.turn.down.right")
                ExactText(from).fontWeight(.semibold)
                if let source { ExactText("· \(source)") }
                if let date = turn.date {
                    Text(date, format: .dateTime.hour().minute())
                }
            }
            .font(.caption)
            .foregroundStyle(Theme.Palette.muted)
            Text(envelope?.body ?? turn.text)
                .font(.subheadline)
                .foregroundStyle(Theme.Palette.foreground)
                .lineLimit(open ? nil : 3)
                .accessibilityIdentifier("turn.prompt")
        }
        .padding(Theme.Space.m)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Theme.Palette.sunken, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
        .contentShape(.rect)
        .onTapGesture { withAnimation(Theme.Motion.quick) { open.toggle() } }
        .accessibilityElement(children: .combine)
        .accessibilityAddTraits(.isButton)
        .accessibilityHint(open ? "Shows less" : "Shows all of it")
        .accessibilityIdentifier("turn.\(turn.turnId)")
    }
}

/// A turn's calls, or a subagent's. A long run folds its earlier calls.
private struct CallList: View {
    @Environment(\.reading) private var reading
    let calls: [TranscriptTurn.ToolCall]
    let depth: Int
    /// The session they ran in, for reading one whole.
    let session: String?
    let row: String
    /// Where the run is in its turn: "" for the turn's own, a subagent's
    /// call path for its run.
    let path: String

    private var all: Bool {
        get { reading.wrappedValue[row: row, part: "all\(path)"] ?? false }
        nonmutating set { reading.wrappedValue[row: row, part: "all\(path)"] = newValue }
    }

    private static let shown = 6

    var body: some View {
        let hidden = all ? 0 : max(0, calls.count - Self.shown)
        VStack(alignment: .leading, spacing: 0) {
            if hidden > 0 {
                Button("\(hidden) earlier \(hidden == 1 ? "call" : "calls")") { withAnimation(Theme.Motion.quick) { all = true } }
                    .font(.caption.weight(.medium))
                    .frame(minHeight: Theme.Size.tapTarget)
                    .accessibilityIdentifier("calls.earlier")
            }
            // By the call's id, so a row keeps its state (a subagent opened)
            // when earlier calls unfold above it; an older daemon sends no
            // ids, and its rows go by position in the whole run.
            ForEach(calls.indices.dropFirst(hidden).map { Listed(call: calls[$0], index: $0) }) { listed in
                CallRow(call: listed.call, depth: depth, session: session, row: row, path: "\(path)/\(listed.id)")
            }
        }
    }
}

/// A call in its run, known by the daemon's id, else by its place in the run.
nonisolated private struct Listed: Identifiable {
    let call: TranscriptTurn.ToolCall
    let index: Int
    var id: String { call.id ?? "#\(index)" }
}

/// Runs action on each chat turn of one agent. Its own view reads the
/// turn signals, which every agent's turn changes: read in AgentView's body,
/// any agent's turn redrew the open Expanded view (#713).
private struct OnTurn: ViewModifier {
    @Environment(AppModel.self) private var model
    let peerId: String
    let action: () -> Void

    func body(content: Content) -> some View {
        content.onChange(of: model.turnSignal[peerId] ?? 0) { action() }
    }
}

extension EnvironmentValues {
    /// The thread's ThreadReading, for its rows to read and change.
    @Entry var reading: Binding<ThreadReading> = .constant(ThreadReading())
    /// The tool call whose sheet the thread shows.
    @Entry var openedCall: Binding<OpenedCall?> = .constant(nil)
}

extension View {
    fileprivate func onTurn(of peerId: String, _ action: @escaping () -> Void) -> some View {
        modifier(OnTurn(peerId: peerId, action: action))
    }
}

/// One tool call: its state, name and what it acted on, its time; a tap
/// opens what it did (ToolCallSheet). A subagent's run nests under it, and a
/// tap unfolds it in place.
private struct CallRow: View {
    @Environment(\.dynamicTypeSize) private var typeSize
    @Environment(\.reading) private var reading
    @Environment(\.openedCall) private var opened
    let call: TranscriptTurn.ToolCall
    let depth: Int
    let session: String?
    let row: String
    /// The call's place in its turn, through any subagents' runs.
    let path: String

    /// Whether the reader opened or closed a subagent's work; nil until then.
    private var open: Bool? {
        get { reading.wrappedValue[row: row, part: "open\(path)"] }
        nonmutating set { reading.wrappedValue[row: row, part: "open\(path)"] = newValue }
    }
    /// When the row appeared: a still screen (UI tests) shows the time then.
    @State private var shownAt = Date.now

    /// A running subagent starts open, so its work is in view.
    private var expanded: Bool { open ?? (call.subagent != nil && call.isRunning) }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
            Button {
                if call.subagent == nil {
                    opened.wrappedValue = OpenedCall(call: call, sessionId: session)
                } else {
                    withAnimation(Theme.Motion.quick) { open = !expanded }
                }
            } label: {
                // At accessibility sizes the summary and time take their own
                // line, so a name is never broken a letter at a time.
                Group {
                    if typeSize.isAccessibilitySize {
                        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                                CallState(call: call)
                                titleText
                                Spacer(minLength: Theme.Space.xs)
                                chevron
                            }
                            if let server = tool.server { serverText(server) }
                            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                                summaryText.lineLimit(1)
                                Spacer(minLength: Theme.Space.xs)
                                durationText
                            }
                        }
                    } else {
                        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                            CallState(call: call)
                            titleText
                            if let server = tool.server { serverText(server) }
                            summaryText.lineLimit(1)
                            Spacer(minLength: Theme.Space.xs)
                            durationText
                            chevron
                        }
                    }
                }
                .frame(minHeight: Theme.Size.tapTarget)
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityLabel("\(title)\(tool.server.map { ", \($0)" } ?? ""), \(stateWord). \(summary)")
            .accessibilityValue(call.elapsed(at: .now).map(Self.format) ?? "")
            .accessibilityHint(call.subagent == nil ? "Shows what it did" : expanded ? "Hides its work" : "Shows its work")
            .accessibilityIdentifier("call.\(call.id ?? call.name)")

            if call.state == .failed, let error = call.error, !expanded {
                Text(error)
                    .font(Theme.Typeface.mono(.caption))
                    .foregroundStyle(Theme.Palette.danger)
                    .lineLimit(1)
                    .padding(.leading, Theme.Space.l + Theme.Space.s)
            }
            if expanded { details }
        }
    }

    private var details: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            if let error = call.error {
                Text(error)
                    .font(Theme.Typeface.mono(.caption))
                    .foregroundStyle(Theme.Palette.danger)
                    .textSelection(.enabled)
            }
            if let subagent = call.subagent {
                if let calls = subagent.toolCalls, !calls.isEmpty {
                    CallList(calls: calls, depth: depth + 1, session: session, row: row, path: path)
                }
                if let text = subagent.text, !text.isEmpty {
                    MarkdownBody(text)
                        .font(.subheadline)
                        .foregroundStyle(Theme.Palette.foreground)
                        .textSelection(.enabled)
                }
            }
        }
        .padding(.leading, Theme.Space.l + Theme.Space.s)
        .overlay(alignment: .leading) {
            // The thread of a subagent's work: a hairline down from its call.
            if call.subagent != nil {
                Rectangle()
                    .fill(Theme.Palette.border)
                    .frame(width: Theme.Stroke.hairline)
                    .padding(.leading, Theme.Space.s)
            }
        }
    }

    /// A tool's icon beside its name: a spanner, tinted by its MCP server,
    /// plain for a built-in tool. A subagent's row has none.
    private var titleText: some View {
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.xs) {
            if call.subagent == nil {
                Image(systemName: "wrench.adjustable")
                    .font(.caption)
                    .foregroundStyle(tool.server.map(Theme.Palette.server) ?? Theme.Palette.subtle)
                    .accessibilityHidden(true)
            }
            ExactText(title)
                .font(.subheadline.weight(.semibold))
                .foregroundStyle(Theme.Palette.foreground)
        }
        // A name stays whole on its line: the summary gives way first.
        .fixedSize(horizontal: !typeSize.isAccessibilitySize, vertical: false)
    }

    /// The MCP server a tool came from, small beside its name.
    private func serverText(_ server: String) -> some View {
        ExactText(server)
            .font(Theme.Typeface.mono(.caption2))
            .foregroundStyle(Theme.Palette.subtle)
            .lineLimit(1)
            // The summary gives way before the server's name.
            .layoutPriority(1)
    }

    private var tool: ToolName { call.toolName }

    private var summaryText: some View {
        Text(summary)
            .font(Theme.Typeface.mono(.caption))
            .foregroundStyle(Theme.Palette.muted)
            .truncationMode(.middle)
    }

    /// Its time; a running call's counts up once a second. The row is lazy,
    /// so the clock only runs while it is on screen.
    @ViewBuilder private var durationText: some View {
        // UI tests keep the screen still for the audit and screenshots.
        if call.duration == nil, call.elapsed(at: .now) != nil, !Theme.Motion.still {
            TimelineView(.periodic(from: .now, by: 1)) { context in
                time(call.elapsed(at: context.date) ?? 0)
            }
        } else if let elapsed = call.elapsed(at: shownAt) {
            time(elapsed)
        }
    }

    private func time(_ seconds: TimeInterval) -> some View {
        Text(Self.format(seconds))
            .font(.caption)
            .monospacedDigit()
            .foregroundStyle(Theme.Palette.muted)
    }

    private var chevron: some View {
        Image(systemName: "chevron.right")
            .font(.caption2.weight(.semibold))
            .foregroundStyle(Theme.Palette.muted)
            .rotationEffect(.degrees(expanded ? 90 : 0))
    }

    /// A subagent reads by its role; any other call by its tool, in words.
    private var title: String {
        guard let subagent = call.subagent else { return tool.title }
        return subagent.type?.nilIfEmpty ?? "Subagent"
    }

    private var summary: String {
        if let description = call.subagent?.description?.nilIfEmpty { return description }
        return ToolInput.summary(call.input)
    }

    private var stateWord: String {
        switch call.state {
        case .running: "running"
        case .failed: "failed"
        case .done: "done"
        }
    }

    static func format(_ seconds: TimeInterval) -> String {
        if seconds < 1 { return "<1s" }
        if seconds < 60 { return "\(Int(seconds))s" }
        let minutes = Int(seconds / 60)
        return minutes < 60 ? "\(minutes)m \(Int(seconds) % 60)s" : "\(minutes / 60)h \(minutes % 60)m"
    }
}

/// Running, done or failed, at a glance.
private struct CallState: View {
    let call: TranscriptTurn.ToolCall
    @ScaledMetric(relativeTo: .footnote) private var width = Theme.Space.l

    var body: some View {
        Group {
            switch call.state {
            // A ProgressView has no baseline: centre it on the title's first
            // line, where the check marks sit.
            case .running:
                ProgressView().controlSize(.mini)
                    .alignmentGuide(.firstTextBaseline) { $0[VerticalAlignment.center] + $0.height / 3 }
            case .failed: Image(systemName: "xmark.circle.fill").foregroundStyle(Theme.Palette.danger)
            case .done: Image(systemName: "checkmark.circle").foregroundStyle(Theme.Palette.muted)
            }
        }
        .font(.footnote)
        // Grows with the text, so a large symbol never touches the title.
        .frame(width: width)
        .accessibilityHidden(true)
    }
}

/// The one thing a call acted on, from its JSON input: the command, the
/// file, the pattern, the address. Otherwise the input as it came.
enum ToolInput {
    static let keys = ["command", "cmd", "file_path", "path", "pattern", "url", "query", "description", "prompt", "peer_name"]

    static func summary(_ input: String) -> String {
        guard let data = input.data(using: .utf8), let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any]
        else { return MarkdownBlocks.plainLine(input) }
        for key in keys {
            if let value = object[key] as? String, !value.isEmpty { return MarkdownBlocks.plainLine(value) }
        }
        return MarkdownBlocks.plainLine(input)
    }
}

/// Where an agent runs and how to address it.
private struct AgentInfo: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    let peer: Peer
    /// Tools its session runs without asking: the human's "for this session".
    @State private var grants: [ApprovalGrant] = []

    private func revoke(_ grant: ApprovalGrant) async {
        do {
            try await model.revoke(grant, of: peer)
        } catch {
            model.lastError = (error as? MeshError)?.said ?? error.localizedDescription
        }
        grants = (try? await model.approvalGrants(of: peer)) ?? grants.filter { $0.id != grant.id }
    }

    var body: some View {
        NavigationStack {
            List {
                Section {
                    LabeledContent("Status") {
                        HStack(spacing: Theme.Space.xs) {
                            PeerActivity(peer: peer)
                            Text(peer.activityLabel)
                        }
                    }
                    if let focus = peer.description {
                        LabeledContent("Focus") { Text(focus).multilineTextAlignment(.trailing) }
                    }
                }
                Section {
                    if let id = model.machineName(peer) {
                        let machine = model.machines.first { $0.id == id }
                        LabeledContent("Machine") { ExactText(machine?.isHome == true ? "\(id) (home)" : id) }
                            .accessibilityIdentifier("info.machine")
                    }
                    if let path = peer.path {
                        LabeledContent("Folder") { ExactText(path).font(Theme.Typeface.mono(.footnote)).textSelection(.enabled) }
                    }
                    if let circle = peer.circle {
                        LabeledContent("Circle") {
                            ExactText(peer.circleShared == false ? "\(CircleGroup(circle: circle).title), local only" : circle)
                        }
                    }
                    if let runtime = peer.runtimeName { LabeledContent("Runtime") { ExactText(runtime) } }
                    if let runtimeModel = peer.model { LabeledContent("Model") { ExactText(runtimeModel) } }
                    LabeledContent("Address") {
                        ExactText(peer.address ?? "@\(peer.wireName)").font(Theme.Typeface.mono(.footnote)).textSelection(.enabled)
                    }
                }
                if !grants.isEmpty {
                    Section {
                        ForEach(grants) { grant in
                            LabeledContent {
                                Button("Revoke", role: .destructive) { Task { await revoke(grant) } }
                                    .buttonStyle(.borderless)
                                    .foregroundStyle(Theme.Palette.danger)
                                    .accessibilityIdentifier("grant.revoke.\(grant.tool)")
                            } label: {
                                ExactText(grant.tool).font(Theme.Typeface.mono(.body)).accessibilityIdentifier("grant.\(grant.tool)")
                                if let date = grant.grantedDate { Text("Since \(date.formatted(date: .omitted, time: .shortened))") }
                            }
                        }
                    } header: {
                        Text("Allowed this session")
                    } footer: {
                        Text("It runs these without asking you until its session ends.")
                    }
                }
            }
            .task { grants = (try? await model.approvalGrants(of: peer)) ?? [] }
            .pageBackground()
            .navigationTitle(model.name(peer))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) { Button(role: .close) { dismiss() } }
            }
        }
        .presentationDetents([.medium, .large])
    }
}
