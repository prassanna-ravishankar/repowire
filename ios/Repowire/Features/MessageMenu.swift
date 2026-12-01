import RepowireKit
import SwiftUI

/// How a conversation answers: the open ask the composer replies to, a
/// quoted message, and the text sheet. One model in the environment, so a
/// long-press menu can reach it without closures there (Apple's
/// swiftui-specialist: a closure in an @Entry invalidates on every update).
@Observable final class ThreadReplies {
    /// Select text, or a message's original, in a sheet.
    var sheetText: ReadText?
    /// A message quoted at the top of your next one.
    var quote: String?
    /// An ask chosen from its menu, over the newest open one.
    var chosenReply: String?
    /// An ask you chose not to answer from the composer.
    var dismissedReply: String?
    var composing = false
    /// The agent the reply goes to, when the menu knows it (the Inbox, which
    /// opens that conversation to write it).
    var peerId: String?

    func read(_ text: ReadText) { sheetText = text }

    /// An open ask becomes what the composer answers; anything else is quoted.
    func reply(_ text: String, ask: AppModel.NeedsYou?, peerId: String? = nil) {
        self.peerId = ask?.fromPeerId ?? peerId
        if let ask {
            chosenReply = ask.correlationId
            dismissedReply = nil
            quote = nil
        } else {
            quote = text
        }
        composing = true
    }
}

/// Text shown in a sheet: "Select text" in the body font, "Original" in mono.
struct ReadText: Identifiable {
    var title: String
    var text: String
    var mono = false
    var id: String { title + text }
}

/// A message's long-press menu, as ChatGPT and Messages draw it: the message
/// lifts while the thread blurs, with Copy, Select text, Reply and Share
/// under it, and an open ask's answers.
struct MessageMenu: View {
    @Environment(ThreadReplies.self) private var replies: ThreadReplies?
    @Environment(AppModel.self) private var model
    let text: String
    let date: Date?
    var original: String?
    var ask: AppModel.NeedsYou?
    /// Whose message it is, where the thread doesn't say (the Inbox).
    var peerId: String?

    var body: some View {
        if let ask {
            Section {
                ForEach(AskAnswer.all(for: ask)) { answer in
                    Button(answer.title, role: answer.destructive ? .destructive : nil) {
                        Task { await model.answer(ask, optionId: answer.optionId, outcome: answer.outcome, text: answer.text) }
                    }
                }
            }
        }
        Section {
            Button("Copy", systemImage: "doc.on.doc") { UIPasteboard.general.string = text }
            Button("Select text", systemImage: "selection.pin.in.out") { replies?.read(ReadText(title: "Select text", text: text)) }
            if ask?.isApproval != true {
                Button("Reply", systemImage: "arrowshape.turn.up.left") { replies?.reply(text, ask: ask, peerId: peerId) }
            }
            ShareLink(item: text) { Label("Share", systemImage: "square.and.arrow.up") }
            if let original {
                Button("View original", systemImage: "text.alignleft") {
                    replies?.read(ReadText(title: "Original", text: original, mono: true))
                }
            }
        }
        if let date { Text(date, format: .dateTime.weekday().day().month().hour().minute()) }
    }
}

/// One way to answer an open ask in a tap: the chips under it and its menu.
struct AskAnswer: Identifiable {
    var title: String
    var optionId: String?
    var outcome: String?
    var text: String?
    var destructive = false
    var id: String { optionId ?? outcome ?? title }

    /// An approval: deny, or one of its options. A question: its options, or
    /// "Got it" for an update that only needs closing.
    static func all(for item: AppModel.NeedsYou) -> [AskAnswer] {
        if item.isApproval {
            let options =
                item.options.isEmpty ? [AskAnswer(title: "Allow once")] : item.options.map { AskAnswer(title: $0.title, optionId: $0.id) }
            return [AskAnswer(title: "Deny", outcome: "denied", destructive: true)] + options
        }
        if !item.options.isEmpty { return item.options.map { AskAnswer(title: $0.title, optionId: $0.id) } }
        return [AskAnswer(title: "Got it", text: "Got it.")]
    }
}

/// The sheet behind Select text and View original.
struct ReadTextSheet: View {
    let item: ReadText
    @Environment(\.dismiss) private var dismiss

    var body: some View {
        NavigationStack {
            ScrollView {
                Text(item.text)
                    .font(item.mono ? Theme.Typeface.mono(.footnote) : .body)
                    .textSelection(.enabled)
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
