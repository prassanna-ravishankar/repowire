import RepowireKit
import SwiftUI

/// Hashable navigation value for a conversation: a peer_id, never a name.
struct ConversationLink: Hashable {
    let peerId: String
}

/// One conversation with a peer, used by Home (the orchestrator) and by Agents.
/// Merges the peer's transcript with the replies and notes it sent the human,
/// and shows asks from this phone that are still waiting.
struct ConversationView: View {
    @Environment(AppModel.self) private var model
    let peerId: String
    @State private var turns: [TranscriptTurn] = []
    @State private var older: String?
    @State private var loading = true
    @State private var loadingOlder = false
    @State private var loadError: MeshError?
    @State private var original: String?

    private var peer: Peer? { model.peer(id: peerId) }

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
        .sheet(item: Binding(get: { original.map(OriginalText.init) }, set: { original = $0?.text })) { OriginalSheet(text: $0.text) }
    }

    private func content(_ peer: Peer) -> some View {
        let entries = timeline(peer)
        return ScrollViewReader { proxy in
            ScrollView {
                LazyVStack(alignment: .leading, spacing: Theme.Space.m) {
                    if older != nil {
                        Button(action: { Task { await loadOlder(peer) } }) {
                            Label(loadingOlder ? "Loading" : "Earlier messages", systemImage: "arrow.up")
                                .font(.subheadline.weight(.medium))
                                .frame(maxWidth: .infinity, minHeight: Theme.Size.tapTarget)
                        }
                        .disabled(loadingOlder)
                    }
                    if loading && turns.isEmpty {
                        ProgressView().frame(maxWidth: .infinity).padding(Theme.Space.xl)
                    } else if let loadError, turns.isEmpty {
                        ErrorNote(error: loadError) { Task { await load(peer) } }
                    } else if entries.isEmpty {
                        Text("No messages yet. Write the first one below.")
                            .font(.subheadline)
                            .foregroundStyle(Theme.Palette.muted)
                            .frame(maxWidth: .infinity)
                            .padding(.vertical, Theme.Space.xl)
                    }
                    ForEach(entries) { entry in
                        EntryView(entry: entry, peer: peer) { original = $0 }
                            .id(entry.id)
                    }
                    ForEach(model.waiting(on: peer)) { ask in
                        WaitingRow(ask: ask, peer: peer).id(ask.id)
                    }
                }
                .padding(.horizontal, Theme.Space.l)
                .padding(.vertical, Theme.Space.m)
            }
            .defaultScrollAnchor(Self.anchor)
            .background(Theme.Palette.page)
            .safeAreaInset(edge: .top, spacing: 0) { StatusStrip(peer: peer) }
            .safeAreaInset(edge: .bottom, spacing: 0) { Composer(peer: peer) }
            .onChange(of: entries.last?.id) { _, id in
                guard let id, Self.anchor == .bottom else { return }
                withAnimation(Theme.Motion.standard) { proxy.scrollTo(id, anchor: .bottom) }
            }
        }
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            ToolbarItem(placement: .principal) { TitleView(peer: peer) }
        }
        .task(id: model.activity[peer.peerId]) { await load(peer) }
        .refreshable { await load(peer) }
    }

    /// Opens at the newest message; design tours can ask for the top.
    private static var anchor: UnitPoint {
        #if DEBUG
            UserDefaults.standard.string(forKey: "tourAnchor") == "top" ? .top : .bottom
        #else
            .bottom
        #endif
    }

    private func timeline(_ peer: Peer) -> [Entry] {
        let fromTranscript = turns.map { Entry.turn($0) }
        let fromInbox = model.messages(from: peer).map { Entry.message($0) }
        return (fromTranscript + fromInbox).sorted { ($0.date ?? .distantPast) < ($1.date ?? .distantPast) }
    }

    private func load(_ peer: Peer) async {
        do {
            let page = try await model.transcript(for: peer)
            // Keep pages already loaded above the newest one.
            let newest = Set(page.turns.map(\.id))
            turns =
                turns.filter { !newest.contains($0.id) && ($0.date ?? .distantPast) < (page.turns.first?.date ?? .distantPast) }
                + page.turns
            if older == nil || turns.count <= page.turns.count { older = page.nextBefore }
            loadError = nil
        } catch {
            loadError = (error as? MeshError) ?? .server(status: 0, message: error.localizedDescription)
        }
        loading = false
    }

    private func loadOlder(_ peer: Peer) async {
        guard let cursor = older else { return }
        loadingOlder = true
        defer { loadingOlder = false }
        if let page = try? await model.transcript(for: peer, before: cursor) {
            let known = Set(turns.map(\.id))
            turns = page.turns.filter { !known.contains($0.id) } + turns
            older = page.nextBefore
        }
    }
}

/// A transcript turn, or a reply or note the peer sent the human.
enum Entry: Identifiable {
    case turn(TranscriptTurn)
    case message(InboxItem)

    var id: String {
        switch self {
        case .turn(let turn): "t:\(turn.id)"
        case .message(let item): "m:\(item.id)"
        }
    }

    var date: Date? {
        switch self {
        case .turn(let turn): turn.date
        case .message(let item): item.date
        }
    }
}

private struct OriginalText: Identifiable {
    let text: String
    var id: String { text }
}

// MARK: Header

/// Name and live status in the navigation bar.
private struct TitleView: View {
    let peer: Peer

    var body: some View {
        VStack(spacing: Theme.Space.xxs) {
            Text(peer.label)
                .font(.headline)
                .foregroundStyle(Theme.Palette.foreground)
                .lineLimit(1)
            HStack(spacing: Theme.Space.xs) {
                PeerActivity(peer: peer)
                Text(peer.activityLabel)
                    .font(.caption)
                    .foregroundStyle(Theme.Palette.muted)
            }
        }
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("peer.header")
    }
}

/// What the peer says it is doing, pinned under the bar; tap for where it runs.
private struct StatusStrip: View {
    let peer: Peer
    @State private var expanded = false

    var body: some View {
        if peer.description != nil || peer.path != nil {
            Button {
                withAnimation(Theme.Motion.quick) { expanded.toggle() }
            } label: {
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                        Text(peer.description ?? "No focus set")
                            .font(.subheadline)
                            .foregroundStyle(peer.description == nil ? Theme.Palette.subtle : Theme.Palette.foreground)
                            .lineLimit(expanded ? nil : 1)
                            .multilineTextAlignment(.leading)
                        Spacer(minLength: 0)
                        Image(systemName: "chevron.down")
                            .font(.caption.weight(.semibold))
                            .foregroundStyle(Theme.Palette.subtle)
                            .rotationEffect(.degrees(expanded ? 180 : 0))
                            .accessibilityHidden(true)
                    }
                    if expanded {
                        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                            if let path = peer.path {
                                Text([peer.machine, path].compactMap(\.self).joined(separator: ":"))
                                    .font(Theme.Typeface.mono(.caption))
                                    .textSelection(.enabled)
                            }
                            Text(
                                [peer.backend, peer.model, peer.circle.map { "circle \($0)" }].compactMap(\.self).joined(separator: " · ")
                            )
                            .font(.caption)
                        }
                        .foregroundStyle(Theme.Palette.muted)
                        .transition(.opacity)
                    }
                }
                .padding(.horizontal, Theme.Space.l)
                .padding(.vertical, Theme.Space.s)
                .frame(maxWidth: .infinity, alignment: .leading)
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .background(.bar)
            .accessibilityLabel("Focus: \(peer.description ?? "none")")
            .accessibilityHint(expanded ? "Hides where it runs" : "Shows where it runs")
        }
    }
}

// MARK: Entries

private struct EntryView: View {
    let entry: Entry
    let peer: Peer
    let showOriginal: (String) -> Void

    var body: some View {
        switch entry {
        case .turn(let turn):
            if let envelope = turn.envelope {
                switch (envelope.kind, envelope.sender) {
                case (.recall, _):
                    RecallRow(body: envelope.body, date: turn.date)
                case (_, .peer(let name)):
                    PeerMessageRow(name: name, envelope: envelope, date: turn.date)
                        .contextMenu {
                            copy(envelope.body)
                            original(turn.text)
                        }
                default:
                    Bubble(text: envelope.body, date: turn.date, style: .mine, caption: caption(envelope.sender))
                        .contextMenu {
                            copy(envelope.body)
                            original(turn.text)
                        }
                }
            } else {
                Bubble(text: turn.text, date: turn.date, style: .agent, tools: turn.toolCalls ?? [])
                    .contextMenu { copy(turn.text) }
            }
        case .message(let item):
            Bubble(text: item.text, date: item.date, style: .toYou, caption: item.kind == "answer" ? "Reply to you" : "Note to you")
                .contextMenu { copy(item.text) }
        }
    }

    private func caption(_ sender: MessageEnvelope.Sender) -> String? {
        switch sender {
        case .human(let surface) where surface == "telegram": "You, from Telegram"
        case .human(let surface) where surface == "slack": "You, from Slack"
        case .terminal: "In the terminal"
        default: nil
        }
    }

    private func copy(_ text: String) -> some View {
        Button("Copy", systemImage: "doc.on.doc") { UIPasteboard.general.string = text }
    }

    private func original(_ text: String) -> some View {
        Button("View original", systemImage: "text.alignleft") { showOriginal(text) }
    }
}

private struct Bubble: View {
    enum Style { case mine, agent, toYou }

    let text: String
    let date: Date?
    let style: Style
    var caption: String?
    var tools: [TranscriptTurn.ToolCall] = []

    private var mine: Bool { style == .mine }

    var body: some View {
        HStack {
            if mine { Spacer(minLength: Theme.Space.xxl) }
            VStack(alignment: mine ? .trailing : .leading, spacing: Theme.Space.xs) {
                if style == .toYou, let caption {
                    Label(caption, systemImage: "arrowshape.turn.up.left")
                        .font(.caption.weight(.semibold))
                        .foregroundStyle(Theme.Palette.accent)
                }
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    Text(markdown: text)
                        .font(.body)
                        .foregroundStyle(mine ? Theme.Palette.onAccent : Theme.Palette.foreground)
                        .textSelection(.enabled)
                    if !tools.isEmpty { FlowTools(tools: tools) }
                }
                .padding(.horizontal, Theme.Space.m)
                .padding(.vertical, Theme.Space.s + Theme.Space.xxs)
                .background(RoundedRectangle(cornerRadius: Theme.Radius.bubble, style: .continuous).fill(fill))
                .overlay(
                    RoundedRectangle(cornerRadius: Theme.Radius.bubble, style: .continuous)
                        .strokeBorder(style == .agent ? Theme.Palette.border : .clear, lineWidth: Theme.Stroke.hairline))
                HStack(spacing: Theme.Space.xs) {
                    if mine, let caption {
                        Text(caption).font(.caption2).foregroundStyle(Theme.Palette.subtle)
                    }
                    Timestamp(date: date)
                }
            }
            if !mine { Spacer(minLength: Theme.Space.xxl) }
        }
        .accessibilityElement(children: .combine)
        .accessibilityLabel(accessibilityText)
    }

    private var fill: Color {
        switch style {
        case .mine: Theme.Palette.accentFill
        case .agent: Theme.Palette.surface
        case .toYou: Theme.Palette.accentSoft
        }
    }

    private var accessibilityText: String {
        switch style {
        case .mine: "You\(caption.map { ", \($0)" } ?? ""): \(text)"
        case .agent: "Agent: \(text)"
        case .toYou: "\(caption ?? "Message"): \(text)"
        }
    }
}

/// A message from another agent: quieter than the conversation itself.
private struct PeerMessageRow: View {
    let name: String
    let envelope: MessageEnvelope
    let date: Date?

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            HStack(spacing: Theme.Space.xs) {
                Image(systemName: envelope.kind == .ask ? "questionmark.bubble" : "arrow.down.left")
                    .accessibilityHidden(true)
                Text("\(name) \(verb)")
                    .font(.caption.weight(.semibold))
                Spacer(minLength: 0)
                Timestamp(date: date)
            }
            .foregroundStyle(Theme.Palette.muted)
            Text(markdown: envelope.body)
                .font(.subheadline)
                .foregroundStyle(Theme.Palette.foreground)
                .textSelection(.enabled)
        }
        .padding(Theme.Space.m)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous).fill(Theme.Palette.sunken))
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

/// Memory the daemon recalled for the agent: folded, one line, expandable.
private struct RecallRow: View {
    let recalled: String
    let date: Date?
    @State private var open = false

    init(body: String, date: Date?) {
        recalled = body
        self.date = date
    }

    private var notes: Int { recalled.split(separator: "\n").filter { $0.hasPrefix("- ") }.count }

    var body: some View {
        DisclosureGroup(isExpanded: $open) {
            Text(recalled)
                .font(.footnote)
                .foregroundStyle(Theme.Palette.muted)
                .textSelection(.enabled)
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(.top, Theme.Space.xs)
        } label: {
            Label(notes > 0 ? "Recalled \(notes) \(notes == 1 ? "memory" : "memories")" : "Recalled memory", systemImage: "brain")
                .font(.caption.weight(.medium))
                .foregroundStyle(Theme.Palette.subtle)
        }
        .tint(Theme.Palette.subtle)
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.xs)
    }
}

/// An ask from this phone with no reply yet.
private struct WaitingRow: View {
    let ask: AppModel.SentAsk
    let peer: Peer

    var body: some View {
        HStack(spacing: Theme.Space.s) {
            ThinkingOrb(tint: Theme.Palette.accent)
            Text("Waiting for \(peer.label) to reply")
                .font(.footnote)
                .foregroundStyle(Theme.Palette.muted)
            Spacer(minLength: 0)
            Timestamp(date: ask.sentAt)
        }
        .padding(.horizontal, Theme.Space.xs)
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("conversation.waiting")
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
                .background(Capsule().fill(Theme.Palette.sunken))
        }
    }
}

/// The text exactly as the agent received it.
private struct OriginalSheet: View {
    let text: String
    @Environment(\.dismiss) private var dismiss

    var body: some View {
        NavigationStack {
            ScrollView {
                Text(text)
                    .font(Theme.Typeface.mono(.footnote))
                    .foregroundStyle(Theme.Palette.foreground)
                    .textSelection(.enabled)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(Theme.Space.l)
            }
            .background(Theme.Palette.page)
            .navigationTitle("Original")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .confirmationAction) { Button("Done") { dismiss() } }
            }
        }
        .presentationDetents([.medium, .large])
    }
}

// MARK: Composer

/// Ask expects a reply; notify does not. The mode stays visible, the draft
/// survives leaving the screen and failed sends.
struct Composer: View {
    @Environment(AppModel.self) private var model
    let peer: Peer
    @State private var mode: SendMode = .ask
    @State private var sending = false
    @State private var error: String?
    @State private var text = ""
    @FocusState private var focused: Bool

    private var draftKey: String { "draft.\(peer.peerId)" }
    private var canSend: Bool { !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty && !sending && peer.status != .offline }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            if let error {
                Label(error, systemImage: "exclamationmark.circle")
                    .font(.footnote)
                    .foregroundStyle(Theme.Palette.danger)
                    .accessibilityIdentifier("composer.error")
            }
            HStack(alignment: .bottom, spacing: Theme.Space.s) {
                Menu {
                    Picker("Send as", selection: $mode) {
                        Label("Ask, expect a reply", systemImage: "questionmark.bubble").tag(SendMode.ask)
                        Label("Notify, no reply needed", systemImage: "bell").tag(SendMode.notify)
                    }
                } label: {
                    Image(systemName: mode == .ask ? "questionmark.bubble" : "bell")
                        .font(.body.weight(.medium))
                        .foregroundStyle(Theme.Palette.accent)
                        .frame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                }
                .accessibilityLabel("Send as")
                .accessibilityValue(mode == .ask ? "Ask" : "Notify")
                .accessibilityIdentifier("composer.mode")

                TextField(placeholder, text: $text, axis: .vertical)
                    .lineLimit(1...6)
                    .focused($focused)
                    .padding(.horizontal, Theme.Space.m)
                    .padding(.vertical, Theme.Space.s + Theme.Space.xxs)
                    .background(Capsule().fill(Theme.Palette.surface))
                    .overlay(Capsule().strokeBorder(Theme.Palette.border, lineWidth: Theme.Stroke.hairline))
                    .accessibilityIdentifier("composer.text")
                    .onChange(of: text) { _, value in UserDefaults.standard.set(value, forKey: draftKey) }

                Button(action: send) {
                    Group {
                        if sending {
                            ProgressView().tint(Theme.Palette.onAccent)
                        } else {
                            Image(systemName: "arrow.up").font(.body.weight(.bold))
                        }
                    }
                    .foregroundStyle(Theme.Palette.onAccent)
                    .frame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                    .background(Circle().fill(canSend || sending ? Theme.Palette.accentFill : Theme.Palette.subtle))
                }
                .disabled(!canSend)
                .accessibilityLabel(mode == .ask ? "Send ask" : "Send notification")
                .accessibilityIdentifier("composer.send")
            }
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.s)
        .background(.bar)
        .onAppear { text = UserDefaults.standard.string(forKey: draftKey) ?? "" }
    }

    private var placeholder: String {
        if peer.status == .offline { return "\(peer.label) is offline" }
        return mode == .ask ? "Ask \(peer.label)" : "Notify \(peer.label)"
    }

    private func send() {
        let message = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard canSend else { return }
        sending = true
        error = nil
        Task {
            defer { sending = false }
            do {
                try await model.send(message, to: peer, mode: mode)
                text = ""
                UINotificationFeedbackGenerator().notificationOccurred(.success)
            } catch {
                // The draft stays; nothing is retried automatically.
                self.error = error.localizedDescription
                UINotificationFeedbackGenerator().notificationOccurred(.error)
            }
        }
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
                Text(detail).font(Theme.Typeface.mono(.caption)).foregroundStyle(Theme.Palette.subtle).textSelection(.enabled)
            }
        }
        .padding(Theme.Space.m)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous).fill(Theme.Palette.danger.opacity(0.08)))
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
