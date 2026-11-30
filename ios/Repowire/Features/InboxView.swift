import RepowireKit
import SwiftUI

/// What needs the human first, then replies and notes from agents.
struct InboxView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    var body: some View {
        NavigationStack {
            List {
                if !model.needsYou.isEmpty {
                    Section {
                        ForEach(model.needsYou) { item in
                            QuestionCard(item: item)
                                .listRowBackground(Theme.Palette.surface)
                                .transition(reduceMotion ? .opacity : .opacity.combined(with: .move(edge: .trailing)))
                        }
                    } header: {
                        SectionTitle(text: "Needs you", count: model.needsYou.count)
                    }
                }
                if !model.messages.isEmpty {
                    Section {
                        ForEach(model.messages.prefix(100)) { item in
                            MessageRow(item: item)
                                .listRowBackground(Theme.Palette.surface)
                                .swipeActions(edge: .leading, allowsFullSwipe: true) {
                                    if !item.read {
                                        Button("Read", systemImage: "envelope.open") { Task { await model.markRead(item) } }
                                            .tint(Theme.Palette.accent)
                                    }
                                }
                                .contextMenu {
                                    if !item.read {
                                        Button("Mark read", systemImage: "envelope.open") { Task { await model.markRead(item) } }
                                    }
                                    Button("Copy", systemImage: "doc.on.doc") { UIPasteboard.general.string = item.text }
                                }
                        }
                    } header: {
                        SectionTitle(text: "Messages", count: nil)
                    }
                }
            }
            .listStyle(.insetGrouped)
            .headerProminence(.increased)
            .pageBackground()
            .animation(Theme.Motion.standard, value: model.needsYou)
            .sensoryFeedback(.success, trigger: model.needsYou.count) { old, new in new < old }
            .overlay {
                if model.lastUpdated != nil && model.needsYou.isEmpty && model.messages.isEmpty {
                    ContentUnavailableView {
                        Label("Nothing needs you", systemImage: "checkmark.circle")
                    } description: {
                        Text("Questions, approvals, and replies from your agents land here.")
                    }
                    .accessibilityIdentifier("inbox.empty")
                }
            }
            .refreshable { await model.refresh() }
            .navigationTitle("Inbox")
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
    let item: InboxItem

    var body: some View {
        let content = VStack(alignment: .leading, spacing: Theme.Space.xs) {
            HeaderRow {
                HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                    Text(item.from)
                        .font(.subheadline.weight(.semibold))
                        .foregroundStyle(Theme.Palette.foreground)
                    if item.kind == "answer" {
                        Text("replied")
                            .font(.subheadline)
                            .foregroundStyle(Theme.Palette.muted)
                    }
                }
            } trailing: {
                Timestamp(date: item.date)
            }
            Text(markdown: item.text)
                .font(.subheadline)
                .foregroundStyle(Theme.Palette.muted)
                .lineLimit(3)
        }
        .padding(.vertical, Theme.Space.xs)
        // Mail's unread dot, in the leading gutter.
        .overlay(alignment: .topLeading) {
            if !item.read {
                Circle()
                    .fill(Theme.Palette.accent)
                    .frame(width: Theme.Size.statusDot, height: Theme.Size.statusDot)
                    .offset(x: -Theme.Space.m - Theme.Space.xxs, y: Theme.Space.s)
                    .accessibilityLabel("Unread")
            }
        }
        .accessibilityElement(children: .combine)

        // The identifier goes on what you tap: a List cell takes its link's.
        if let peer = model.peer(for: item) {
            NavigationLink(value: ConversationLink(peerId: peer.peerId)) { content }
                .simultaneousGesture(TapGesture().onEnded { Task { await model.markRead(item) } })
                .accessibilityIdentifier("inbox.item.\(item.id)")
        } else {
            content
                .contentShape(Rectangle())
                .onTapGesture { Task { await model.markRead(item) } }
                .accessibilityIdentifier("inbox.item.\(item.id)")
        }
    }
}
