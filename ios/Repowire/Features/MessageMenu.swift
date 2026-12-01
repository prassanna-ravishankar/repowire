import RepowireKit
import SwiftUI

/// What a long press on a message can do beyond copying, handed down by the
/// conversation that owns the composer and the sheets.
struct MessageActions {
    /// Open the text in a sheet: selectable, or the original as received.
    var read: (ReadText) -> Void = { _ in }
    /// Answer in the composer: an open ask by its id, anything else as a quote.
    var reply: (_ text: String, _ ask: AppModel.NeedsYou?) -> Void = { _, _ in }
}

extension EnvironmentValues {
    @Entry var messageActions = MessageActions()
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
    @Environment(\.messageActions) private var actions
    @Environment(AppModel.self) private var model
    let text: String
    let date: Date?
    var original: String?
    var ask: AppModel.NeedsYou?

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
            Button("Select text", systemImage: "selection.pin.in.out") { actions.read(ReadText(title: "Select text", text: text)) }
            if ask?.isApproval != true {
                Button("Reply", systemImage: "arrowshape.turn.up.left") { actions.reply(text, ask) }
            }
            ShareLink(item: text) { Label("Share", systemImage: "square.and.arrow.up") }
            if let original {
                Button("View original", systemImage: "text.alignleft") {
                    actions.read(ReadText(title: "Original", text: original, mono: true))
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
