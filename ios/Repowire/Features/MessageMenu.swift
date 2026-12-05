import RepowireKit
import SwiftUI

/// How a conversation answers: the open ask the composer replies to, the
/// message a reply sheet is open on, and the text sheet. One model in the environment, so a
/// long-press menu can reach it without closures there (Apple's
/// swiftui-specialist: a closure in an @Entry invalidates on every update).
@Observable final class ThreadReplies {
    /// What each row of the thread says, by every id the daemon gives it, so a
    /// reply linked by id (in_reply_to) can show the start of its message.
    var linked: [String: String] = [:]
    /// Select text, or a message's original, in a sheet.
    var sheetText: ReadText?
    /// The message the reply sheet is open on (Reply on its menu).
    var replyTarget: ReplyTarget?
    /// The item the Forward sheet is open on.
    var forwarding: ForwardTarget?
    /// Bumped on every Reply, so the Inbox can hand it to the conversation.
    var replyRequests = 0
    /// An ask chosen from its menu, over the newest open one.
    var chosenReply: String?
    /// An ask you chose not to answer from the composer.
    var dismissedReply: String?
    var composing = false
    /// The share sheet for the conversation's link is up.
    var sharing = false
    /// An ask to bring into view and highlight (a reply's link row).
    var jumpTo: String?
    /// The message a reply's hint row points at: by its id when the daemon
    /// links it (in_reply_to), else by the quote's text.
    var jumpToReply: ReplyTarget?
    /// The agent the reply goes to, when the menu knows it (the Inbox, which
    /// opens that conversation to write it).
    var peerId: String?

    func read(_ text: ReadText) { sheetText = text }

    /// A repowire link to the conversation, for the thread or the Inbox to make.
    func share(peerId: String?) {
        if let peerId { self.peerId = peerId }
        sharing = true
    }

    /// An open ask becomes what the composer answers; any other message
    /// opens the reply sheet on it (ChatGPT's reply).
    func reply(_ text: String, ask: AppModel.NeedsYou?, peerId: String? = nil, messageId: String? = nil, date: Date? = nil) {
        self.peerId = ask?.fromPeerId ?? peerId
        if let ask {
            chosenReply = ask.correlationId
            dismissedReply = nil
            composing = true
        } else {
            replyTarget = ReplyTarget(text: text, messageId: messageId, date: date)
        }
        replyRequests += 1
    }
}

/// A message replied to: its text (quoted at the top of the reply, for agents
/// and surfaces that read text) and its id (the daemon's in_reply_to).
nonisolated struct ReplyTarget: Identifiable, Hashable {
    var text: String
    var messageId: String?
    var date: Date?
    var id: String { messageId ?? text }
}

extension View {
    /// The Forward sheet, for a screen whose messages carry the menu.
    func forwardSheet(_ replies: Binding<ThreadReplies>) -> some View {
        sheet(item: replies.forwarding) { ForwardSheet(target: $0) }
    }
}

extension EnvironmentValues {
    /// Whether a message's menu offers a share link: not for an agent on
    /// another machine, whose links its own machine makes.
    @Entry var offersShareLink = true
}

/// Text shown in a sheet: "Select text" in the body font, "Original" in mono.
nonisolated struct ReadText: Identifiable {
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
    /// False in the thread of an agent on another machine.
    @Environment(\.offersShareLink) private var offersShareLink
    @Environment(AppModel.self) private var model
    let text: String
    let date: Date?
    var original: String?
    var ask: AppModel.NeedsYou?
    /// Whose message it is, where the thread doesn't say (the Inbox).
    var peerId: String?
    /// Its id, for a reply to link to (a message, inbox item or turn id).
    var messageId: String?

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
                Button("Reply", systemImage: "arrowshape.turn.up.left") {
                    replies?.reply(text, ask: ask, peerId: peerId, messageId: messageId, date: date)
                }
            }
            // Forward, as in email: to another agent, with a note (daemon #753).
            let sender = ask.map { model.name(id: $0.fromPeerId, fallback: $0.from) }
            if model.canForward, let target = ForwardTarget.make(itemId: ask?.itemId ?? messageId, text: text, from: sender) {
                Button("Forward", systemImage: "arrowshape.turn.up.right") { replies?.forwarding = target }
            }
            // Repowire's own link to the conversation, as `repowire share`
            // makes it; the text alone goes through the share sheet.
            if offersShareLink, (ask?.fromPeerId ?? peerId).flatMap(model.peer(id:)).map(model.isRemote) != true {
                Button("Share link", systemImage: "link") { replies?.share(peerId: ask?.fromPeerId ?? peerId) }
            }
            ShareLink(item: text) { Label("Share text", systemImage: "square.and.arrow.up") }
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
nonisolated struct AskAnswer: Identifiable {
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

/// A repowire share link to one agent's conversation: read-only, for anyone
/// with the link, until it expires or you revoke it. Made on open, handed to
/// the system share sheet.
struct ShareConversationSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    let peer: Peer
    @State private var link: MeshShare?
    @State private var error: MeshError?
    @State private var revoking = false

    var body: some View {
        NavigationStack {
            VStack(alignment: .leading, spacing: Theme.Space.l) {
                if let link {
                    Text(link.url.absoluteString)
                        .font(Theme.Typeface.mono(.footnote))
                        .textSelection(.enabled)
                        .padding(Theme.Space.m)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .background(Theme.Palette.sunken, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
                    Text(lifetime(link))
                        .font(.footnote)
                        .foregroundStyle(Theme.Palette.muted)
                    ShareLink(item: link.url) { Label("Share link", systemImage: "square.and.arrow.up") }
                        .buttonStyle(.rwPrimary)
                        .accessibilityIdentifier("share.send")
                    Button("Copy link", systemImage: "doc.on.doc") { UIPasteboard.general.url = link.url }
                        .buttonStyle(.rwSecondary)
                    Button("Revoke link", systemImage: "xmark.circle", role: .destructive) { revoke(link) }
                        .buttonStyle(.rwDestructive)
                        .disabled(revoking)
                        .accessibilityIdentifier("share.revoke")
                } else if let error {
                    ErrorNote(error: error) { Task { await make() } }
                } else {
                    ProgressView("Making a link")
                        .frame(maxWidth: .infinity)
                }
                Spacer(minLength: 0)
            }
            .padding(Theme.Space.l)
            .navigationTitle("Share \(model.name(peer))")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) { Button(role: .close) { dismiss() } }
            }
        }
        .presentationDetents([.medium])
        .task { await make() }
    }

    /// "Read-only. The link works for 30 days."
    private func lifetime(_ link: MeshShare) -> String {
        guard let expires = link.expiresAt else { return "Read-only. The link works until you revoke it." }
        let days = max(1, Int((expires.timeIntervalSinceNow / 86_400).rounded()))
        return "Read-only. The link works for \(days) \(days == 1 ? "day" : "days"), or until you revoke it."
    }

    private func make() async {
        error = nil
        do {
            link = try await model.share(peer)
        } catch let failure as MeshError {
            error = failure
        } catch {
            self.error = .server(status: 0, message: error.localizedDescription)
        }
    }

    private func revoke(_ link: MeshShare) {
        revoking = true
        Task {
            defer { revoking = false }
            do {
                try await model.revokeShare(link)
                dismiss()
            } catch {
                self.error = error as? MeshError ?? .server(status: 0, message: error.localizedDescription)
                self.link = nil
            }
        }
    }
}

/// ChatGPT's reply: only the message you reply to and a composer, the keyboard
/// up; after you send, your reply under it. Closing returns to the thread,
/// where the reply carries a hint row back to the message.
#if DEBUG
    /// Fixture-only facts; never consumed by composition sizing or scrolling.
    @Observable final class ReplyViewportProbe {
        nonisolated struct Snapshot: Equatable {
            let size: CGSize
            let canvas: CGSize
            let category: String
            let orientation: Int
        }

        nonisolated struct GuideFrames: Equatable {
            let bounds: CGRect
            let safeArea: CGRect
            let keyboard: CGRect
            let child: CGRect
            let orientation: Int
        }

        let presentation = UUID().uuidString
        var snapshot: Snapshot?
        var guideFrames: GuideFrames?
        var value: String {
            guard let snapshot else { return "unknown" }
            var fields: [String: Any] = [
                "width": snapshot.size.width, "height": snapshot.size.height,
                "canvasWidth": snapshot.canvas.width, "canvasHeight": snapshot.canvas.height,
                "category": snapshot.category, "orientation": snapshot.orientation,
                "presentation": presentation,
            ]
            if let guideFrames {
                func rectangle(_ rect: CGRect) -> [CGFloat] { [rect.minX, rect.minY, rect.width, rect.height] }
                fields["containerBounds"] = rectangle(guideFrames.bounds)
                fields["containerSafeArea"] = rectangle(guideFrames.safeArea)
                fields["keyboardGuide"] = rectangle(guideFrames.keyboard)
                fields["childFrame"] = rectangle(guideFrames.child)
                fields["guideOrientation"] = guideFrames.orientation
                fields["positivePhysicalCanvas"] =
                    guideFrames.child.width > 0 && guideFrames.child.height > 0
                    && guideFrames.keyboard.minY > guideFrames.safeArea.minY
            }
            guard let data = try? JSONSerialization.data(withJSONObject: fields, options: [.sortedKeys]),
                let value = String(data: data, encoding: .utf8)
            else { return "unknown" }
            return value
        }
    }

    struct ReplyViewportObservation: ViewModifier {
        @Environment(ReplyViewportProbe.self) private var probe: ReplyViewportProbe?
        @Environment(\.sizeCategory) private var category
        let canvas: CGSize

        func body(content: Content) -> some View {
            if let probe {
                let category = String(describing: category)
                let orientation = UIDevice.current.orientation.rawValue
                content.onGeometryChange(for: ReplyViewportProbe.Snapshot.self) { [canvas, category, orientation] geometry in
                    .init(size: geometry.size, canvas: canvas, category: category, orientation: orientation)
                } action: {
                    probe.snapshot = $0
                }
            } else {
                content
            }
        }
    }

    private struct ReplyViewportValue: ViewModifier {
        @Environment(ReplyViewportProbe.self) private var probe: ReplyViewportProbe?
        func body(content: Content) -> some View {
            if let probe { content.accessibilityValue(probe.value) } else { content }
        }
    }
#endif

struct ReplySheet: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    let peer: Peer
    let target: ReplyTarget
    @State private var focused = true
    @State private var attachments: [PendingAttachment] = []
    @State private var opened = Date.now

    /// What you sent from this sheet.
    private var sent: [AppModel.SentAsk] {
        // Linked by id, or quoted when the target has no item id (a transcript turn).
        model.sent(to: peer).filter {
            $0.sentAt >= opened && $0.answers == nil && ($0.inReplyTo == target.messageId || $0.inReplyTo == nil)
        }
    }

    var body: some View {
        NavigationStack {
            ReplyKeyboardContent {
                GeometryReader { canvas in
                    VStack(spacing: 0) {
                        messages
                            .frame(maxHeight: .infinity)
                        Composer(
                            peer: peer, focused: $focused, attachments: $attachments, quote: target.text, quoteId: target.messageId,
                            availableSize: canvas.size
                        ) {}
                        .layoutPriority(1)
                    }
                }
            }
            .background(Theme.Palette.page)
            .navigationTitle("Reply")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) {
                    Button(role: .close) { dismiss() }
                        #if DEBUG
                            .modifier(ReplyViewportValue())
                        #endif
                }
            }
        }
        .accessibilityIdentifier("reply.sheet")
    }

    private var messages: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Theme.Space.m) {
                if let date = target.date {
                    Text(date, format: .dateTime.weekday().day().month().hour().minute())
                        .font(.caption2.weight(.medium))
                        .foregroundStyle(Theme.Palette.muted)
                        .frame(maxWidth: .infinity)
                }
                // A preview, as the web's chip: one plain line.
                Text(MarkdownBlocks.plainLine(target.text))
                    .font(.body)
                    .foregroundStyle(Theme.Palette.foreground)
                    .lineLimit(1)
                    .padding(.horizontal, Theme.Space.m)
                    .padding(.vertical, Theme.Space.s + Theme.Space.xxs)
                    .background(Theme.Palette.agentBubble, in: .rect(cornerRadius: Theme.Radius.bubble, style: .continuous))
                    .accessibilityIdentifier("reply.original")
                ForEach(sent) { reply in
                    Bubble(text: QuotedReply.split(reply.text).body, style: .mine, sender: "You", date: reply.sentAt)
                }
            }
            .padding(Theme.Space.l)
        }
        .defaultScrollAnchor(.bottom)
        .scrollDismissesKeyboard(.interactively)
    }

}
