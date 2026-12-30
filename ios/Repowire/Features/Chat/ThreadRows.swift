import RepowireKit
import SwiftUI

/// What a thread shows, in order: the daemon's items, a time line where the
/// conversation paused, and your sends still on their way.
nonisolated enum ThreadRow: Identifiable, Equatable {
    case pause(id: String, date: Date)
    case item(ConversationItem)
    case outgoing(AppModel.Outgoing)

    var id: String {
        switch self {
        case .pause(let id, _): id
        case .item(let item): item.id
        case .outgoing(let outgoing): "out-\(outgoing.id)"
        }
    }

    /// Yours: your messages and sends. The thread always shows them.
    var isYours: Bool {
        switch self {
        case .pause: false
        case .item(let item): item.isFromHuman
        case .outgoing: true
        }
    }

    /// Only rows a person reads count as new; a time line does not.
    var isMessage: Bool { if case .pause = self { false } else { true } }

    static let pause: TimeInterval = 10 * 60

    static func build(_ items: [ConversationItem], outgoing: [AppModel.Outgoing]) -> [ThreadRow] {
        var rows: [ThreadRow] = []
        var previous: Date?
        func add(_ row: ThreadRow, at date: Date?) {
            if let date, previous.map({ date.timeIntervalSince($0) > pause }) ?? true {
                rows.append(.pause(id: "pause-\(row.id)", date: date))
            }
            previous = date ?? previous
            rows.append(row)
        }
        for item in items where item.kind != .activity { add(.item(item), at: item.date) }
        for send in outgoing { add(.outgoing(send), at: send.sentAt) }
        return dropTimesTurnsCarry(rows)
    }

    /// Time shows once per burst: in a finished turn's line when the burst
    /// has one (it ends "· 14:32"), else as the line above the burst. A
    /// runtime without a transcript sends no turns and keeps its times.
    private static func dropTimesTurnsCarry(_ rows: [ThreadRow]) -> [ThreadRow] {
        var kept: [ThreadRow] = []
        var index = rows.startIndex
        while index < rows.endIndex {
            let row = rows[index]
            index += 1
            guard case .pause = row else {
                kept.append(row)
                continue
            }
            let burst = rows[index...].prefix { if case .pause = $0 { false } else { true } }
            let carried = burst.contains { if case .item(let item) = $0 { item.turn?.isRunning == false } else { false } }
            if !carried { kept.append(row) }
        }
        return kept
    }
}

/// One row of the thread.
struct ThreadRowView: View {
    @Environment(AppModel.self) private var model
    let row: ThreadRow
    let feed: ChatFeed

    var body: some View {
        switch row {
        case .pause(_, let date): PauseLine(date: date)
        case .outgoing(let outgoing): OutgoingBubble(outgoing: outgoing)
        case .item(let item):
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                switch item.kind {
                case .ask where item.isOpenAsk: AskCard(item: item, text: feed.body(of: item))
                case .notice:
                    Label(MarkdownBlocks.plainLine(item.excerpt), systemImage: "megaphone")
                        .font(.footnote)
                        .foregroundStyle(Theme.Palette.muted)
                        .frame(maxWidth: .infinity)
                default: MessageRow(item: item, feed: feed)
                }
                if let turn = item.turn, !item.isFromHuman {
                    TurnLine(turn: turn, peerId: model.peer(id: item.peer)?.peerId)
                    if let result = turn.result, !turn.isRunning {
                        DoneCard(result: result)
                    }
                }
            }
        }
    }
}

/// Under the last message of an agent's turn, what the turn did: "Worked 3m
/// · 6 tools · 1 subagent · 14:32", or "Working 1m · 3 tools" counting up,
/// in the web's words (TurnSummary). It opens the agent's work at that turn
/// (Expanded); an agent no longer listed shows it without the link.
private struct TurnLine: View {
    @Environment(AppModel.self) private var model
    let turn: AgentTurn
    let peerId: String?

    var body: some View {
        TimelineView(TurnClock(turn: turn)) { context in
            let text = TurnSummary.line(turn, now: context.date, clock: Self.clock)
            if let peerId {
                // The chevron is part of the text, so a wrapped line ends with it.
                Button {
                    model.showAgent(peerId, at: turn.anchor)
                } label: {
                    Text("\(text) \(Image(systemName: "chevron.right"))")
                        .fixedSize(horizontal: false, vertical: true)
                }
                .buttonStyle(.plain)
                // The chevron is drawn, not read ("Forward").
                .accessibilityLabel(text)
                .accessibilityHint("Opens its work at this turn")
            } else {
                Text(text)
            }
        }
        .font(.footnote.monospacedDigit())
        .foregroundStyle(Theme.Palette.muted)
        .frame(minHeight: Theme.Size.tapTarget, alignment: .leading)
        .contentShape(.rect)
        .accessibilityIdentifier("turn.line")
    }

    /// The phone's clock ("14:32" or "2:32 PM"), with the date when not today.
    static func clock(_ date: Date) -> String {
        let time = date.formatted(date: .omitted, time: .shortened)
        guard !Calendar.current.isDateInToday(date) else { return time }
        return "\(date.formatted(.dateTime.month(.abbreviated).day())), \(time)"
    }
}

/// What a finished turn did, from its own tool calls: what it changed, its
/// last test run, the PR it opened. Quiet, under its turn line, which opens
/// the turn's work. The card itself reads only: at the largest sizes it fills
/// the thread, and a tap there to put the keyboard away must not leave Chat.
/// The PR opens on GitHub (the app when installed, through the link).
private struct DoneCard: View {
    let result: AgentTurn.Result

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                if let changes = result.changes { changesLine(changes) }
                if let tests = result.tests { testsLine(tests) }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("turn.result")
            if let pr = result.pr, let url = URL(string: pr) {
                Link(destination: url) {
                    Label(result.prNumber.map { "Pull request \($0)" } ?? "Pull request", systemImage: "arrow.triangle.pull")
                }
                .buttonStyle(ChipStyle(tint: Theme.Palette.accent))
                .accessibilityIdentifier("turn.pr")
            }
        }
        .font(.footnote)
        .padding(Theme.Space.s)
        .background(Theme.Palette.surface, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
        .accessibilityElement(children: .contain)
    }

    /// "+120 −34 in 5 files", only the numbers tinted.
    private func changesLine(_ changes: AgentTurn.Result.Changes) -> some View {
        let added = Text("+\(changes.added)").foregroundStyle(Theme.Palette.success)
        let removed = Text("\u{2212}\(changes.removed)").foregroundStyle(Theme.Palette.danger)
        let files = changes.files == 1 ? "1 file" : "\(changes.files) files"
        return Text("\(added)\u{00A0}\(removed) \(Text("in \(files)").foregroundStyle(Theme.Palette.muted))")
            .monospacedDigit()
            .fixedSize(horizontal: false, vertical: true)
            .accessibilityLabel("\(changes.added) lines added, \(changes.removed) removed, in \(files)")
    }

    /// "Tests passed", "Tests failed" or, when its result isn't known, "Tests
    /// ran", then the command as it ran.
    private func testsLine(_ tests: AgentTurn.Result.Tests) -> some View {
        let verdict = Self.verdict(tests.passed)
        let command = Text(Self.unbroken(tests.command)).font(Theme.Typeface.mono(.footnote)).foregroundStyle(Theme.Palette.muted)
        return HStack(alignment: .firstTextBaseline, spacing: Theme.Space.xs) {
            Image(systemName: verdict.symbol).foregroundStyle(verdict.tint)
            // The whole command (the daemon caps it at 200 characters).
            Text("\(Text("\(verdict.word):").foregroundStyle(verdict.tint)) \(command)")
                .fixedSize(horizontal: false, vertical: true)
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("\(verdict.word): \(tests.command)")
    }

    /// The command wrapping only at its spaces: each word's characters
    /// joined by a word joiner (U+2060), so `./...` never breaks inside, and
    /// a zero-width space after each space. Without it, line breaking never
    /// breaks before "." or "/" even after a space (UAX #14, LB13), so
    /// `-race ./...` is one unit and breaks mid-word when it doesn't fit.
    /// A word wider than the line still breaks.
    static func unbroken(_ command: String) -> String {
        command.split(separator: " ", omittingEmptySubsequences: false)
            .map { $0.map(String.init).joined(separator: "\u{2060}") }
            .joined(separator: " \u{200B}")
    }

    private static func verdict(_ passed: Bool?) -> (word: String, symbol: String, tint: Color) {
        switch passed {
        case true: ("Tests passed", "checkmark.circle", Theme.Palette.success)
        case false: ("Tests failed", "xmark.circle", Theme.Palette.danger)
        case nil: ("Tests ran", "circle.dashed", Theme.Palette.muted)
        }
    }
}

/// A running turn's line changes each second under a minute, then each
/// minute; a finished one never does.
private struct TurnClock: TimelineSchedule {
    let turn: AgentTurn

    func entries(from startDate: Date, mode: Mode) -> some Sequence<Date> {
        sequence(first: startDate) { TurnSummary.nextTick(turn, after: $0) }
    }
}

/// A message, yours or the agent's, with its reply link and its state.
private struct MessageRow: View {
    @Environment(AppModel.self) private var model
    let item: ConversationItem
    let feed: ChatFeed

    var body: some View {
        VStack(alignment: item.isFromHuman ? .trailing : .leading, spacing: Theme.Space.xxs) {
            Bubble(
                text: feed.body(of: item), mine: item.isFromHuman, caption: caption,
                caveat: item.isFromHuman ? item.deliveryCaveat : nil, tag: tag, date: item.date, quoted: quoted, item: item)
            ShowAll(item: item, feed: feed)
            // Your answer folds under the ask it answers.
            if item.kind == .ask, let answer = item.answer?.text, !answer.isEmpty {
                Bubble(text: answer, mine: true, caption: "Your answer", date: nil, quoted: nil, item: nil)
            }
        }
    }

    /// The start of the message this one replies to, when it is loaded.
    private var quoted: String? {
        let link = item.inReplyTo ?? (item.isFromHuman ? nil : item.correlationId)
        guard let link, link != item.id else { return nil }
        let original = feed.items.first { $0.id == link || ($0.correlationId == link && $0.isFromHuman) }
        return original.map { MarkdownBlocks.plainLine(feed.body(of: $0)) }
    }

    /// Where your own send stands, in the daemon's words (#767).
    private var caption: String? {
        guard item.isFromHuman else { return nil }
        return switch item.state {
        case "failed": "Not delivered"
        case "queued": "Queued until \(model.name(key: item.peer)) is back"
        // Mail: it went, then its agent took it.
        case "sent": "Sent"
        case "read": "Read"
        // A daemon before mail, or a send to another machine.
        case "open": "Waiting for a reply"
        case "declined": "Declined"
        case "withdrawn": "Withdrawn"
        case "expired": "Expired"
        case "lost": "Lost"
        default: nil
        }
    }

    /// An agent's question says so; settled, it says how: answered, withdrawn, expired.
    private var tag: Bubble.Tag? {
        guard item.kind == .ask else { return nil }
        return settled ?? (item.isFromHuman ? nil : Bubble.Tag(text: "Question", symbol: "questionmark.bubble", tint: Theme.Palette.muted))
    }

    private var settled: Bubble.Tag? {
        if let resolution = item.resolution {
            let by = resolution.byName?.nilIfEmpty ?? (resolution.by == "daemon" ? "the daemon" : "its sender")
            let text: String =
                switch resolution.state {
                case "withdrawn": "Withdrawn by \(by)"
                case "resolved": "Resolved by \(by)"
                case "expired": "Expired"
                case "lost": "Lost"
                default: "Closed"
                }
            return Bubble.Tag(text: text, symbol: "minus.circle", tint: Theme.Palette.muted)
        }
        return switch item.state {
        case "answered": Bubble.Tag(text: "Answered", symbol: "checkmark", tint: Theme.Palette.muted)
        case "expired": Bubble.Tag(text: "Expired", symbol: "clock", tint: Theme.Palette.muted)
        case "lost", "closed": Bubble.Tag(text: item.state == "lost" ? "Lost" : "Closed", symbol: "minus.circle", tint: Theme.Palette.muted)
        default: nil
        }
    }
}

/// A message: yours in a bubble on the right, in the accent; the agent's as
/// plain text across the column, as its own writing reads (Happy, the web).
struct Bubble: View {
    struct Tag {
        var text: String
        var symbol: String
        var tint: Color
    }

    let text: String
    let mine: Bool
    var caption: String?
    /// A send the daemon took with a caveat: say it, and offer no retry.
    var caveat: String?
    var tag: Tag?
    let date: Date?
    var quoted: String?
    /// The daemon's item, when a reply can link to it.
    var item: ConversationItem?

    var body: some View {
        let parts = Attachments.split(QuotedReply.split(text).body)
        HStack(spacing: 0) {
            if mine { Spacer(minLength: Theme.Space.xxl) }
            VStack(alignment: mine ? .trailing : .leading, spacing: Theme.Space.xxs) {
                if let quoted {
                    Label("\u{201C}\(quoted)\u{201D}", systemImage: "arrowshape.turn.up.left")
                        .font(.caption)
                        .foregroundStyle(Theme.Palette.muted)
                        .lineLimit(1)
                        .accessibilityLabel("In reply to: \(quoted)")
                }
                if let tag {
                    Label {
                        ExactText(tag.text)
                    } icon: {
                        Image(systemName: tag.symbol)
                    }
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(tag.tint)
                }
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    if !parts.text.isEmpty {
                        MarkdownBody(parts.text)
                            .font(.body)
                            .foregroundStyle(mine ? Theme.Palette.onBubble : Theme.Palette.foreground)
                    }
                    ForEach(parts.files, id: \.self) { file in
                        Label {
                            ExactText((file as NSString).lastPathComponent)
                        } icon: {
                            Image(systemName: "paperclip")
                        }
                        .font(.subheadline.weight(.medium))
                        .foregroundStyle(mine ? Theme.Palette.onBubble : Theme.Palette.foreground)
                    }
                }
                .padding(.horizontal, mine ? Theme.Space.m : 0)
                // The agent's text keeps a bubble's vertical inset with no
                // bubble: without it the lazy stack re-placed its rows without
                // end when a message landed mid-scroll, and the app froze (#1020).
                .padding(.vertical, Theme.Space.s)
                .frame(maxWidth: mine ? nil : .infinity, alignment: .leading)
                .background(mine ? Theme.Palette.bubble : .clear, in: .rect(cornerRadius: Theme.Radius.bubble, style: .continuous))
                .contentShape(.contextMenuPreview, .rect(cornerRadius: Theme.Radius.bubble, style: .continuous))
                .contextMenu { MessageMenu(text: text, date: date, item: item) }
                if let caption {
                    // A receipt, not the message: it stops growing at the first accessibility size.
                    Text(caption).font(.caption).foregroundStyle(Theme.Palette.muted)
                        .dynamicTypeSize(...DynamicTypeSize.accessibility1)
                }
                if let caveat {
                    Label(caveat, systemImage: "exclamationmark.triangle")
                        .font(.caption).foregroundStyle(Theme.Palette.warning)
                        .multilineTextAlignment(.trailing)
                        .dynamicTypeSize(...DynamicTypeSize.accessibility1)
                }
            }
        }
        .accessibilityElement(children: .combine)
        .accessibilityLabel("\(mine ? "You" : "Agent")\(tag.map { ", \($0.text)" } ?? ""): \(text)")
        // Where your send stands (Sent, Read, Not delivered), then when.
        .accessibilityValue(
            [caption, caveat, date.map { $0.formatted(.relative(presentation: .named)) }].compactMap(\.self).joined(separator: ", "))
    }
}

/// An open ask, inline where it was asked: the question, and its answers as
/// chips. A written answer goes through the composer, which replies to it.
extension EnvironmentValues {
    /// The screen's height for a thread, bars included (`measuresRoom`); 0
    /// where none was measured.
    @Entry var askRoom: CGFloat = 0
}

extension View {
    /// Measures the room a tab's threads and their bars share and hands it
    /// down as `askRoom`. Measured here, on the tab's root, which the tab view
    /// sizes inside the system's bars and the keyboard: never on
    /// a view the thread's bars are in. There a strip and composer taller than
    /// the screen stretched the room, the strip (a third of it) grew with it,
    /// and the app never went idle (#1233). A screen reads the room; none
    /// measures its own.
    func measuresRoom() -> some View { modifier(MeasuresRoom()) }
}

private struct MeasuresRoom: ViewModifier {
    @State private var room: CGFloat = 0

    func body(content: Content) -> some View {
        content
            .environment(\.askRoom, room)
            // Its size is already inside the safe area: less the status bar,
            // the tab bar and the keyboard.
            .onGeometryChange(for: CGFloat.self, of: \.size.height) {
                room = $0
                #if DEBUG
                    MeasureAudit.changed()
                #endif
            }
    }
}

/// Where the thread's ask cards sit in its content, top to bottom, as
/// drawn: Chat pins its open asks when, resting at the thread's end, one
/// would sit across the top bar, its answers in view and its subject under
/// the bar (#1347).
struct AskSpans: PreferenceKey {
    static let defaultValue: [ClosedRange<CGFloat>] = []
    static func reduce(value: inout [ClosedRange<CGFloat>], nextValue: () -> [ClosedRange<CGFloat>]) {
        value += nextValue()
    }
}

struct AskCard: View {
    @Environment(AppModel.self) private var model
    @Environment(ChatContext.self) private var chat: ChatContext?
    let item: ConversationItem
    let text: String
    /// Pinned above the composer: its chips always show, so the body gives
    /// way at the lines `fits` holds, three at most and one at least, and a
    /// tap on it reads it all.
    var compact = false
    /// A pinned card's height to fit in, the strip's share of the room.
    var fits: CGFloat = 0
    @Environment(\.dynamicTypeSize) private var typeSize
    /// The thread's room: at the accessibility sizes a card in it takes at
    /// most a third, its body giving way at the lines that fit (a tap reads
    /// it all). Not a scroll view: inside the thread's, a drag on the card
    /// would scroll the card and leave the thread where it is.
    @Environment(\.askRoom) private var room
    /// The card less its body, from its own parts: its header and its chips,
    /// measured, and its spacing and padding. Not the card's height less its
    /// body's: the two arrive apart, so a change of lines changed the measure,
    /// which changed the lines, and the app never went idle (#1233).
    @State private var headerHeight: CGFloat = 0
    @State private var answersHeight: CGFloat = 0
    /// One body line, measured.
    @State private var lineHeight: CGFloat = 0
    /// The card's top and bottom in the thread's content, for AskSpans.
    @State private var span: ClosedRange<CGFloat>?
    private var chrome: CGFloat { headerHeight + answersHeight + 2 * Theme.Space.s + 2 * Theme.Space.m }

    /// The body lines a third of the room holds beside the rest of the card.
    private var lines: Int {
        guard lineHeight > 0 else { return 3 }
        return max(2, Int((room / 3 - chrome) / lineHeight))
    }

    /// A pinned card's body lines: those `fits` holds beside its header and chips.
    private var pinnedLines: Int {
        guard fits > 0, lineHeight > 0 else { return 3 }
        return min(3, max(1, Int((fits - chrome) / lineHeight)))
    }

    /// At the accessibility sizes, where a card would fill the screen.
    private var large: Bool { typeSize.isAccessibilitySize }

    /// The body, with one line's height measured, for the lines that fit.
    private func measured(_ body: some View) -> some View {
        body
            .background {
                Text(verbatim: "A").font(.body).hidden()
                    .onGeometryChange(for: CGFloat.self, of: \.size.height) { lineHeight = $0 }
            }
    }

    private var busy: Bool { item.correlationId.map(model.answering.contains) ?? false }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            Label(
                item.isApproval ? "Approval needed" : "Question",
                systemImage: item.isApproval ? "hand.raised.fill" : "questionmark.bubble.fill"
            )
            .font(.subheadline.weight(.semibold))
            .foregroundStyle(item.isApproval ? Theme.Palette.warning : Theme.Palette.accent)
            .onGeometryChange(for: CGFloat.self, of: \.size.height) { headerHeight = $0 }
            if compact {
                measured(pinnedBody.lineLimit(pinnedLines))
            } else if large, room > 0 {
                measured(pinnedBody.lineLimit(lines))
            } else {
                threadBody
            }
            answers
                .onGeometryChange(for: CGFloat.self, of: \.size.height) { answersHeight = $0 }
        }
        .padding(Theme.Space.m)
        // Where it sits in the thread, as drawn. Chat reads it only to pin,
        // and a pinned card is not in the thread, so it never feeds back.
        .onGeometryChange(for: ClosedRange<CGFloat>.self) {
            let frame = $0.frame(in: .named(ThreadPlace.space))
            return frame.minY...frame.maxY
        } action: {
            span = $0
        }
        .preference(key: AskSpans.self, value: compact || !item.isOpenAsk ? [] : span.map { [$0] } ?? [])
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Theme.Palette.surface, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
        .overlay {
            RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous)
                .strokeBorder(item.isApproval ? Theme.Palette.warning : Theme.Palette.accent, lineWidth: Theme.Stroke.hairline)
        }
        .contentShape(.contextMenuPreview, .rect(cornerRadius: Theme.Radius.card, style: .continuous))
        .contextMenu { MessageMenu(text: text, date: item.date, item: item.isApproval ? nil : item) }
        .sensoryFeedback(.impact(weight: .light), trigger: busy) { _, now in now }
        // As the pinned strip: past the first accessibility size a third of
        // the screen would hold its chips alone.
        .dynamicTypeSize(...DynamicTypeSize.accessibility1)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("question.\(item.correlationId ?? item.id)")
    }

    private var threadBody: some View {
        MarkdownBody(text)
            .font(.body)
            .foregroundStyle(Theme.Palette.foreground)
    }

    /// Its chips: on one row at the accessibility sizes, scrolling sideways
    /// when they don't fit, so they never take a second row.
    @ViewBuilder private var answers: some View {
        Group {
            if large {
                ScrollView(.horizontal) { HStack(spacing: Theme.Space.s) { chips } }
                    .scrollBounceBehavior(.basedOnSize, axes: .horizontal)
                    .scrollIndicators(.hidden)
                    .accessibilityIdentifier("question.chips")
            } else {
                WrappingRow { chips }
            }
        }
        .disabled(busy)
        .opacity(busy ? 0.5 : 1)
    }

    /// A pinned card's body, or a thread card's at the accessibility sizes:
    /// one run of text, a tap reads it all.
    private var pinnedBody: some View {
        preview
            .font(.body)
            .foregroundStyle(Theme.Palette.foreground)
            .frame(maxWidth: .infinity, alignment: .leading)
            .contentShape(.rect)
            .onTapGesture { chat?.reading = ReadText(title: item.isApproval ? "Approval needed" : "Question", text: text) }
            .accessibilityAddTraits(.isButton)
            .accessibilityHint("Shows all of it")
            .accessibilityIdentifier("question.body")
    }

    /// The body as one run of text, its inline styling kept when it is one block.
    private var preview: Text {
        let blocks = MarkdownBlocks.parse(text)
        if blocks.count == 1, let only = blocks.first { return Text(only.text) }
        return Text(MarkdownBlocks.plainLine(text))
    }

    @ViewBuilder private var chips: some View {
        let answers = AskAnswer.all(for: item, mail: model.mail)
        // An approval shows Deny and each allow (once; for this session). On
        // the one row of the accessibility sizes the wider grant moves to More.
        let shown = Array(answers.prefix(large && item.isApproval ? 2 : 3))
        // Only an approval's first allow is filled: "for this session" is the wider grant, so it stays quieter.
        let primary = item.isApproval ? answers.first { !$0.destructive }?.id : nil
        ForEach(shown) { answer in
            Button(answer.title) { self.answer(answer) }
                .buttonStyle(ChipStyle(tint: tint(answer), filled: answer.id == primary))
                .accessibilityHint(answer.hint ?? "")
                .accessibilityIdentifier(identifier(answer))
        }
        let rest = Array(answers.dropFirst(shown.count))
        if !rest.isEmpty {
            Menu("More") {
                ForEach(rest) { answer in Button(answer.title) { self.answer(answer) } }
            }
            .buttonStyle(ChipStyle(tint: Theme.Palette.foreground))
            .accessibilityIdentifier("question.more")
        }
        if !item.isApproval {
            Button("Reply") {
                // A tap that once showed no effect on CI (#1384): whether this
                // ran, and whether it had the chat to attach the question to.
                #if DEBUG
                    SpeechAudit.note("Reply tapped, chat \(chat == nil ? "missing" : "there")")
                #endif
                chat?.reply(to: item)
            }
            .buttonStyle(ChipStyle(tint: Theme.Palette.muted))
            .accessibilityIdentifier("question.reply")
        }
    }

    private func tint(_ answer: AskAnswer) -> Color {
        if answer.destructive { return Theme.Palette.danger }
        return item.isApproval ? Theme.Palette.accent : Theme.Palette.foreground
    }

    private func identifier(_ answer: AskAnswer) -> String {
        if answer.destructive { return "question.deny" }
        if item.isApproval { return answer.optionId == "allow_session" ? "question.allowSession" : "question.allow" }
        if let id = answer.optionId { return "question.option.\(id)" }
        return "question.ack"
    }

    private func answer(_ answer: AskAnswer) {
        guard let cid = item.correlationId else { return }
        Task {
            await model.answer(correlationId: cid, itemId: item.id, optionId: answer.optionId, outcome: answer.outcome, text: answer.text)
        }
    }
}

/// A quick answer under an ask: small to the eye, a full tap target to the finger.
struct ChipStyle: ButtonStyle {
    let tint: Color
    var filled = false

    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .font(.subheadline.weight(.semibold))
            .foregroundStyle(filled ? Theme.Palette.onAccent : tint)
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.s - Theme.Space.xxs)
            .background {
                if filled {
                    Capsule().fill(tint)
                } else {
                    Capsule().strokeBorder(tint.opacity(0.5), lineWidth: Theme.Stroke.hairline)
                }
            }
            .opacity(configuration.isPressed ? 0.6 : 1)
            .frame(minHeight: Theme.Size.tapTarget)
            .contentShape(.rect)
    }
}

/// Your send before the daemon has it: what it is doing, or why it failed.
private struct OutgoingBubble: View {
    @Environment(AppModel.self) private var model
    let outgoing: AppModel.Outgoing

    var body: some View {
        VStack(alignment: .trailing, spacing: Theme.Space.xxs) {
            Bubble(text: outgoing.shown, mine: true, caption: caption, caveat: outgoing.warning, date: outgoing.sentAt)
                .opacity(failed == nil ? 0.75 : 1)
            if failed != nil {
                HStack(spacing: Theme.Space.m) {
                    Button("Discard", role: .destructive) { model.discard(outgoing.id) }
                    Button("Try again", systemImage: "arrow.clockwise") { model.retry(outgoing.id) }
                        .fontWeight(.semibold)
                        .accessibilityIdentifier("conversation.retry")
                }
                .font(.caption)
                .frame(minHeight: Theme.Size.tapTarget)
            }
        }
        .accessibilityIdentifier("outgoing")
    }

    private var failed: String? {
        if case .failed(let reason) = outgoing.state { return reason }
        return nil
    }

    private var caption: String {
        switch outgoing.state {
        case .sending(let step): step ?? "Sending…"
        case .accepted: "Sent"
        case .failed(let reason): "Not sent: \(reason)"
        }
    }
}

/// Where the conversation paused: the time, centred and quiet.
private struct PauseLine: View {
    let date: Date

    var body: some View {
        Text(
            date,
            format: Calendar.current.isDateInToday(date) ? .dateTime.hour().minute() : .dateTime.weekday().day().month().hour().minute()
        )
        .font(.footnote.weight(.medium))
        .foregroundStyle(Theme.Palette.muted)
        .frame(maxWidth: .infinity)
        .padding(.top, Theme.Space.s)
        .accessibilityAddTraits(.isHeader)
    }
}

/// Under a bubble the daemon cut to its excerpt: pulls the full text by id.
private struct ShowAll: View {
    @Environment(AppModel.self) private var model
    let item: ConversationItem
    let feed: ChatFeed
    @State private var loading = false
    @State private var failed = false

    var body: some View {
        if feed.isCut(item) {
            Button(loading ? "Loading…" : failed ? "Couldn't load it. Try again" : "Show all") {
                Task {
                    loading = true
                    defer { loading = false }
                    do {
                        try await feed.expand(item, model)
                        failed = false
                    } catch {
                        failed = true
                    }
                }
            }
            .font(.footnote.weight(.medium))
            .disabled(loading)
            .accessibilityIdentifier("item.showAll")
        }
    }
}

/// `[Attachment: <path>]` lines, the daemon's convention for a file sent with
/// a message, become paperclip rows instead of raw paths.
enum Attachments {
    static func split(_ text: String) -> (text: String, files: [String]) {
        var files: [String] = []
        let kept = text.components(separatedBy: "\n").filter { line in
            let trimmed = line.trimmingCharacters(in: .whitespaces)
            guard trimmed.hasPrefix("[Attachment: "), trimmed.hasSuffix("]") else { return true }
            files.append(String(trimmed.dropFirst("[Attachment: ".count).dropLast()))
            return false
        }
        return (kept.joined(separator: "\n").trimmingCharacters(in: .whitespacesAndNewlines), files)
    }
}
