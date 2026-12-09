import Foundation

/// Who wrote a user-role transcript turn, as the daemon's `provenance` says
/// (docs/reference/http-api.md, "Who wrote a transcript turn"). The app never
/// reads a sender out of the text: a daemon too old to send provenance
/// (before #691) gets its turns shown as plain text.
public struct MessageEnvelope: Hashable, Sendable {
    public enum Sender: Hashable, Sendable {
        /// The human, from a surface (`dashboard`, `telegram`, `slack`, `human`).
        case human(surface: String)
        /// Another agent, by display name.
        case peer(String)
        /// Typed directly into the agent's terminal.
        case terminal
        /// The daemon could not say who wrote it; shown as raw text.
        case unknown
    }

    public enum Kind: String, Hashable, Sendable {
        case ask, notify, broadcast, message
        /// A memory recall the daemon injected, not a message anyone wrote.
        case recall
        /// The runtime's own turn: a compaction summary, a task notification,
        /// a skill body. Not conversation.
        case system
    }

    public var sender: Sender
    public var kind: Kind
    public var body: String
    public var correlationId: String?
    /// The daemon's record confirms the sender. False when the sender is only
    /// what the envelope claims; such a turn is never matched by `messageId`.
    public var verified = true
    public var messageId: String?
    /// Delivered as a pull pointer: `body` is the pointer and the message's
    /// own text is read by `messageId`.
    public var nudged = false
    /// The ask this message answers: the daemon frames a reply to an ask as
    /// `[ack #cid from @x] text` (or `[declined #cid …]`). The frame is
    /// plumbing, kept out of `body` (Prass saw it raw in build 18).
    public var answers: String?
    public var declined = false

    public var isFromHuman: Bool {
        switch sender {
        case .human, .terminal: true
        case .peer, .unknown: false
        }
    }

    /// Hidden from the conversation: recalls and the runtime's own turns.
    public var isHidden: Bool { kind == .recall || kind == .system }

    /// Surfaces whose messages are the human's own (`isHumanSender` in the daemon).
    static let humanSurfaces: Set<String> = ["dashboard", "telegram", "slack", "human"]

    /// A message's text without a recall block the daemon put in front of it;
    /// a message that is only a recall reads as the recall.
    public static func withoutRecall(_ text: String) -> String {
        guard let (recalled, rest) = splitRecall(text) else { return text }
        return rest.isEmpty ? recalled : rest
    }

    /// Moves an answer frame out of the body into `answers`.
    mutating func unframeAnswer() {
        guard let frame = Self.answerFrame(body) else { return }
        answers = frame.cid
        declined = frame.declined
        body = frame.body
    }

    /// The daemon's frame on a reply to an ask, `[ack #cid from @x] text`,
    /// `[ack #cid from @x via @a, @b] text` or `[declined #cid …] text`: the
    /// ask it answers and the text without the frame. Nil for other text.
    public static func answerFrame(_ text: String) -> (cid: String, declined: Bool, body: String)? {
        for (marker, declined) in [("[ack #", false), ("[declined #", true)] where text.hasPrefix(marker) {
            guard let close = text.firstIndex(of: "]") else { return nil }
            let inside = text[text.index(text.startIndex, offsetBy: marker.count)..<close]
            guard let cid = inside.split(separator: " ").first, !cid.isEmpty else { return nil }
            let body = String(text[text.index(after: close)...]).trimmingCharacters(in: .whitespacesAndNewlines)
            return (String(cid), declined, body)
        }
        return nil
    }

    // MARK: Trailer

    /// Claude Code follows an inbox message with reply hints (`↳ ack(...)`) and a
    /// note about where it came from; neither is part of the message.
    private static func stripTrailer(_ body: String) -> String {
        var lines = body.components(separatedBy: "\n")
        if let cut = lines.firstIndex(where: { $0.hasPrefix("↳ ") || $0.hasPrefix("This came from another Claude session") }) {
            lines = Array(lines[..<cut])
        }
        return lines.joined(separator: "\n").trimmingCharacters(in: .whitespacesAndNewlines)
    }

    // MARK: Recall

    /// `[repowire recall] … [/repowire recall]` at the start of a body, and
    /// whatever follows it. Nil when the body does not open with a recall.
    private static func splitRecall(_ text: String) -> (recall: String, rest: String)? {
        let open = "[repowire recall]"
        let close = "[/repowire recall]"
        guard text.hasPrefix(open) else { return nil }
        let inside = text.dropFirst(open.count)
        guard let end = inside.range(of: close) else {
            return (String(inside).trimmingCharacters(in: .whitespacesAndNewlines), "")
        }
        return (
            String(inside[..<end.lowerBound]).trimmingCharacters(in: .whitespacesAndNewlines),
            String(inside[end.upperBound...]).trimmingCharacters(in: .whitespacesAndNewlines)
        )
    }
}

extension MessageEnvelope {
    /// The envelope the daemon's provenance describes; `text` stands in for
    /// a body the record leaves out.
    public init(provenance p: Provenance, text: String) {
        let name = p.sender.name ?? ""
        switch p.sender.kind {
        case "peer":
            sender = Self.humanSurfaces.contains(name.lowercased()) ? .human(surface: name.lowercased()) : .peer(name)
        case "human": sender = .human(surface: (p.sender.surface ?? name).lowercased())
        case "terminal", "system": sender = .terminal
        default: sender = .unknown
        }
        if p.sender.kind == "system" {
            kind = p.systemKind == "recall" ? .recall : .system
        } else {
            switch p.messageKind {
            case "ask": kind = .ask
            case "notify": kind = .notify
            case "broadcast": kind = .broadcast
            default: kind = .message
            }
        }
        // An unverified body is the envelope's own text, which can still carry
        // Claude Code's reply hints (`↳ ack(...)`); they are never the message.
        body = Self.stripTrailer(p.body ?? text)
        correlationId = p.correlationId
        verified = p.verified ?? false
        messageId = p.messageId
        nudged = p.deliveredAs == "nudge"
        unframeAnswer()
    }
}

extension TranscriptTurn {
    /// The envelope of a user-role turn, from the daemon's provenance; nil for
    /// the agent's own turns and for a daemon too old to send it, whose turn
    /// then shows as its text.
    public var envelope: MessageEnvelope? {
        guard role == "user", let provenance else { return nil }
        return MessageEnvelope(provenance: provenance, text: text)
    }
}
