import RepowireKit
import SwiftUI

/// What a thread's rows can ask of the screen around them: the message the
/// composer replies to, and text to read in a sheet. One object in the
/// environment, so a long-press menu reaches it without closures.
@MainActor @Observable final class ChatContext {
    /// The message the next send replies to (`in_reply_to`), chosen with
    /// Reply. Never set on its own: an open question waits for its own Reply
    /// or chips, and a send is a plain message until then.
    var replyTo: ConversationItem?
    /// Select text, in a sheet.
    var reading: ReadText?
    var composing = false

    func reply(to item: ConversationItem) {
        replyTo = item
        composing = true
    }

    /// The reply chip's dismiss.
    func dismissReply() { replyTo = nil }

    /// Another conversation: nothing chosen.
    func reset() { replyTo = nil }
}

/// Text shown in a sheet, for selecting part of it.
nonisolated struct ReadText: Identifiable {
    var title: String
    var text: String
    var id: String { title + text }
}

/// A message's long-press menu: Copy, Select text and Reply, and the time.
struct MessageMenu: View {
    @Environment(ChatContext.self) private var chat: ChatContext?
    let text: String
    let date: Date?
    /// Set when a reply can link to it (a daemon item, not your pending send).
    var item: ConversationItem?

    var body: some View {
        Section {
            Button("Copy", systemImage: "doc.on.doc") { UIPasteboard.general.string = text }
            Button("Select text", systemImage: "selection.pin.in.out") { chat?.reading = ReadText(title: "Select text", text: text) }
            if let item {
                Button("Reply", systemImage: "arrowshape.turn.up.left") { chat?.reply(to: item) }
            }
        }
        if let date { Text(date, format: .dateTime.weekday().day().month().hour().minute()) }
    }
}

/// The sheet behind Select text.
struct ReadTextSheet: View {
    let item: ReadText
    @Environment(\.dismiss) private var dismiss

    var body: some View {
        NavigationStack {
            ScrollView {
                Text(item.text)
                    .textSelection(.enabled)
                    .accessibilityIdentifier("readText.body")
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(Theme.Space.l)
            }
            .navigationTitle(item.title)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) { Button(role: .close) { dismiss() } }
            }
        }
        .presentationDetents([.medium, .large])
    }
}

/// One way to answer an open ask in a tap.
nonisolated struct AskAnswer: Identifiable {
    var title: String
    var optionId: String?
    var outcome: String?
    var text: String?
    var destructive = false
    /// What VoiceOver says it does, when its title doesn't.
    var hint: String?
    var id: String { optionId ?? outcome ?? title }

    /// An approval: Deny, or one of its options. A question: its options, or
    /// Done for one that only needs closing: an empty reply, which closes it
    /// without words (`mail`). A daemon before mail gets "Got it." instead.
    static func all(for item: ConversationItem, mail: Bool) -> [AskAnswer] {
        let options = item.options ?? []
        if item.isApproval {
            let allow = options.isEmpty ? [AskAnswer(title: "Allow once")] : options.map { AskAnswer(title: $0.title, optionId: $0.id) }
            return [AskAnswer(title: "Deny", outcome: "denied", destructive: true)] + allow
        }
        if !options.isEmpty { return options.map { AskAnswer(title: $0.title, optionId: $0.id) } }
        if mail { return [AskAnswer(title: "Done", text: "", hint: "Closes it without a reply")] }
        return [AskAnswer(title: "Got it", text: "Got it.")]
    }
}
