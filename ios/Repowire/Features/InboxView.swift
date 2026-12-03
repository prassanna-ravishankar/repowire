import RepowireKit
import SwiftUI

/// What needs the human first, then replies and notes from agents.
struct InboxView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @State private var path = NavigationPath()
    /// The long-press menu's sheet and replies; a reply opens the conversation.
    @State private var replies = ThreadReplies()
    @State private var showSettings = false
    /// What the list shows; the header's pill opens it on Needs you.
    @Binding var filter: Filter

    nonisolated enum Filter: Hashable, CaseIterable { case all, needsYou, unread }

    private var showsQuestions: Bool { filter != .unread }
    private var shownMessages: [InboxItem] {
        switch filter {
        case .all: Array(model.messages.prefix(100))
        case .needsYou: []
        case .unread: model.messages.filter { !$0.read }
        }
    }

    var body: some View {
        NavigationStack(path: $path) {
            List {
                Section {
                    Picker("Show", selection: $filter) {
                        Text("All").tag(Filter.all)
                        Text("Needs you").tag(Filter.needsYou)
                        Text("Unread").tag(Filter.unread)
                    }
                    .pickerStyle(.segmented)
                    .listRowBackground(Color.clear)
                    .listRowInsets(EdgeInsets())
                    .accessibilityIdentifier("inbox.filter")
                }
                if showsQuestions && !model.needsYou.isEmpty {
                    Section {
                        ForEach(model.needsYou) { item in
                            QuestionCard(item: item)
                                .listRowBackground(Theme.Palette.surface)
                                .contextMenu { MessageMenu(text: item.text, date: item.askedAt, ask: item) }
                                .transition(reduceMotion ? .opacity : .opacity.combined(with: .move(edge: .trailing)))
                        }
                    } header: {
                        SectionTitle(text: "Needs you", count: model.needsYou.count)
                    }
                }
                if !shownMessages.isEmpty {
                    Section {
                        ForEach(shownMessages) { item in
                            MessageRow(item: item)
                                .listRowBackground(Theme.Palette.surface)
                                .swipeActions(edge: .leading, allowsFullSwipe: true) {
                                    if !item.read {
                                        Button("Mark read", systemImage: "envelope.open") { Task { await model.markRead(item) } }
                                            .tint(Theme.Palette.accent)
                                    }
                                }
                                .contextMenu {
                                    if !item.read {
                                        Button("Mark read", systemImage: "envelope.open") { Task { await model.markRead(item) } }
                                    }
                                    MessageMenu(text: item.text, date: item.date, peerId: model.peer(for: item)?.peerId, messageId: item.id)
                                }
                        }
                    } header: {
                        SectionTitle(text: "Messages", count: nil)
                    }
                }
            }
            .listStyle(.insetGrouped)
            // Any drag puts the keyboard away from a question's reply field: a
            // list has no composer to drag down to, as a thread does.
            .scrollDismissesKeyboard(.immediately)
            .headerProminence(.increased)
            .pageBackground()
            .animation(Theme.Motion.standard, value: model.needsYou)
            .sensoryFeedback(.success, trigger: model.needsYou.count) { old, new in new < old }
            .overlay {
                if model.lastUpdated != nil && model.needsYou.isEmpty && model.messages.isEmpty {
                    CalmEmpty(title: "All clear", line: "Questions and replies from your agents land here.")
                        .accessibilityIdentifier("inbox.empty")
                }
            }
            .refreshable { await model.refresh() }
            // Links in messages keep the accent; only the chrome is monochrome.
            .tint(Theme.Palette.accent)
            .navigationTitle("Inbox")
            .toolbar {
                Button("Settings", systemImage: "gearshape") { showSettings = true }
                    .accessibilityIdentifier("inbox.settings")
            }
            .sheet(isPresented: $showSettings) { SettingsView() }
            .environment(replies)
            .sheet(item: $replies.sheetText) { ReadTextSheet(item: $0) }
            .forwardSheet($replies)
            .sheet(isPresented: $replies.sharing) {
                if let peer = replies.peerId.flatMap(model.peer(id:)) { ShareConversationSheet(peer: peer) }
            }
            // Reply from a long press: write it in that agent's conversation.
            .onChange(of: replies.replyRequests) {
                // An agent no longer on the mesh has no conversation to open.
                guard let peerId = replies.peerId else {
                    replies = ThreadReplies()
                    return
                }
                model.replyHandoff = .init(peerId: peerId, target: replies.replyTarget, chosenReply: replies.chosenReply)
                replies = ThreadReplies()
                path.append(ConversationLink(peerId: peerId))
            }
            .navigationDestination(for: ConversationLink.self) { ConversationView(peerId: $0.peerId) }
        }
    }
}

/// Section header as iOS lists label them: a word, and a count in grey on the
/// trailing side (Mail).
struct SectionTitle: View {
    let text: String
    let count: Int?

    var body: some View {
        HStack {
            Text(text)
            Spacer()
            if let count { Text("\(count)").foregroundStyle(Theme.Palette.muted).monospacedDigit() }
        }
        .accessibilityElement(children: .combine)
    }
}

/// One inbox item. Unread items carry an accent dot; opening the sender's
/// conversation marks the item read on every surface.
struct MessageRow: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dynamicTypeSize) private var typeSize
    let item: InboxItem

    private var verb: String {
        switch item.kind {
        case "answer": "replied"
        case "ask": "asked"
        default: "wrote"
        }
    }

    private var badgeSymbol: String {
        switch item.kind {
        case "answer": "arrowshape.turn.up.left.fill"
        case "ask": "questionmark"
        default: "bell.fill"
        }
    }

    /// Linear's inbox row: the sender's monogram with what the item is on its
    /// corner, the name in bold while unread, one or two grey lines of text.
    var body: some View {
        let sender = model.name(from: item)
        let peer = model.peer(for: item)
        let content = HStack(alignment: .top, spacing: Theme.Space.m) {
            if !typeSize.isAccessibilitySize {
                Monogram(name: sender, seed: peer?.peerId ?? item.from, isOrchestrator: peer?.isOrchestrator == true) {
                    AvatarBadge(symbol: badgeSymbol, tint: Theme.Palette.subtle)
                }
            }
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                HeaderRow {
                    HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                        Text(sender)
                            .font(.subheadline.weight(item.read ? .regular : .semibold))
                            .foregroundStyle(Theme.Palette.foreground)
                        Text(verb)
                            .font(.subheadline)
                            .foregroundStyle(Theme.Palette.muted)
                    }
                } trailing: {
                    Timestamp(date: item.date)
                }
                Text(MarkdownBlocks.plainLine(item.text))
                    .font(.subheadline)
                    .foregroundStyle(Theme.Palette.muted)
                    .lineLimit(2)
                // The same word the thread shows for a settled question.
                if let tag = item.settledTag(name: { model.name(id: $0, fallback: $0) }) {
                    Label(tag.text, systemImage: tag.symbol)
                        .font(.caption.weight(.semibold))
                        .foregroundStyle(tag.tint)
                }
            }
        }
        .padding(.vertical, Theme.Space.xxs)
        // Mail's unread dot, in the leading gutter.
        .overlay(alignment: .topLeading) {
            if !item.read {
                Circle()
                    .fill(Theme.Palette.accent)
                    .frame(width: Theme.Size.statusDot, height: Theme.Size.statusDot)
                    .offset(x: -Theme.Space.m - Theme.Space.xxs, y: Theme.Space.m)
                    .accessibilityLabel("Unread")
            }
        }
        .accessibilityElement(children: .combine)

        // The identifier goes on what you tap: a List cell takes its link's.
        if model.peer(for: item) != nil {
            // The item in its one home conversation, centred; reading it there
            // marks it read on every surface.
            Button {
                // Its home is its thread root's conversation, which the daemon knows.
                model.focusRequest = .init(peer: nil, itemId: item.id)
                Task { await model.markRead(item) }
            } label: {
                content.contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("inbox.item.\(item.id)")
        } else {
            content
                .contentShape(Rectangle())
                .onTapGesture { Task { await model.markRead(item) } }
                .accessibilityIdentifier("inbox.item.\(item.id)")
        }
    }
}
