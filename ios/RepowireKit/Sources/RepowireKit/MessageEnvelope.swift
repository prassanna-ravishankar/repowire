import Foundation

/// Who wrote a user-role transcript turn, recovered from the envelope the
/// daemon wraps around a delivered message (`formatInboundMessage` in
/// `daemon-go/hooks/ws.go`) and the preamble Claude Code adds around it.
///
/// A turn with no envelope was typed into the agent's own terminal.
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
    /// Memory the daemon recalled and put in front of the message, if any. The
    /// orchestrator receives it inside the human's own message, so it must not
    /// swallow the message (build 8 showed the recall and dropped the text).
    public var recall: String?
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

    public init(sender: Sender, kind: Kind, body: String, correlationId: String? = nil, recall: String? = nil) {
        self.sender = sender
        self.kind = kind
        self.body = body
        self.correlationId = correlationId
        self.recall = recall
    }

    /// A message whose body may open with a recall block: the recall is kept
    /// aside, and only a body with nothing after the block is a pure recall.
    public static func make(sender: Sender, kind: Kind, body: String, correlationId: String? = nil) -> MessageEnvelope {
        var envelope: MessageEnvelope
        if let (recalled, rest) = splitRecall(body) {
            envelope =
                rest.isEmpty
                ? MessageEnvelope(sender: sender, kind: .recall, body: recalled, correlationId: correlationId)
                : MessageEnvelope(sender: sender, kind: kind, body: rest, correlationId: correlationId, recall: recalled)
        } else {
            envelope = MessageEnvelope(sender: sender, kind: kind, body: body, correlationId: correlationId)
        }
        envelope.unframeAnswer()
        return envelope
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

    /// Parses one user-role turn. Never fails: text it does not recognise is a
    /// terminal message, shown as written.
    public static func parse(_ raw: String) -> MessageEnvelope {
        var text = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        let preamble = "Another Claude session sent a message:"
        if text.hasPrefix(preamble) {
            text = String(text.dropFirst(preamble.count)).trimmingCharacters(in: .whitespacesAndNewlines)
        }
        if let peer = parsePeerMessage(text) { return peer }
        if let human = parseHumanLine(text) { return human }
        return make(sender: .terminal, kind: .message, body: text)
    }

    // MARK: Peer messages

    private static var peerMessage: Regex<(Substring, attrs: Substring, body: Substring)> {
        /<peer-message(?<attrs>[^>]*)>\n?(?<body>[\s\S]*?)\n?<\/peer-message>/
    }

    private static func parsePeerMessage(_ text: String) -> MessageEnvelope? {
        guard let match = text.firstMatch(of: peerMessage) else { return nil }
        let attrs = attributes(String(match.attrs))
        let from = (attrs["from"] ?? "").trimmingPrefix("@")
        let kind = Kind(rawValue: attrs["type"] ?? "") ?? .message
        let body = unescape(String(match.body)).trimmingCharacters(in: .whitespacesAndNewlines)
        let sender: Sender = humanSurfaces.contains(from.lowercased()) ? .human(surface: from.lowercased()) : .peer(String(from))
        return make(sender: sender, kind: kind, body: body, correlationId: attrs["correlation-id"])
    }

    private static var attribute: Regex<(Substring, key: Substring, value: Substring)> { /(?<key>[a-z-]+)="(?<value>[^"]*)"/ }

    private static func attributes(_ text: String) -> [String: String] {
        var out: [String: String] = [:]
        for match in text.matches(of: attribute) { out[String(match.key)] = unescape(String(match.value)) }
        return out
    }

    // MARK: Human messages

    /// `@from → @to [msg-…]: text`, the daemon's format for a human sender;
    /// `→ @to` and the message id are optional.
    private static var humanLine: Regex<(Substring, from: Substring, body: Substring)> {
        /^@(?<from>[A-Za-z0-9._-]+)(?: → @[A-Za-z0-9._-]+)?(?: \[msg-[A-Za-z0-9-]+\])?: (?<body>[\s\S]*)$/
    }

    private static func parseHumanLine(_ text: String) -> MessageEnvelope? {
        guard let match = text.firstMatch(of: humanLine) else { return nil }
        let from = String(match.from).lowercased()
        let body = stripTrailer(String(match.body))
        return make(sender: .human(surface: from), kind: .message, body: body)
    }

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

    private static func unescape(_ text: String) -> String {
        text.replacingOccurrences(of: "&lt;", with: "<")
            .replacingOccurrences(of: "&gt;", with: ">")
            .replacingOccurrences(of: "&#34;", with: "\"")
            .replacingOccurrences(of: "&quot;", with: "\"")
            .replacingOccurrences(of: "&#39;", with: "'")
            .replacingOccurrences(of: "&amp;", with: "&")
    }
}

extension MessageEnvelope {
    /// The daemon's provenance, which replaces parsing the text.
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
        recall = nil
        verified = p.verified ?? false
        messageId = p.messageId
        nudged = p.deliveredAs == "nudge"
        unframeAnswer()
    }
}

extension TranscriptTurn {
    /// The envelope of a user-role turn; nil for the agent's own turns. A
    /// current daemon says who wrote it; only an older one leaves the text to
    /// be parsed (never parse a turn the daemon could not verify: that would
    /// hand it the sender it claims).
    public var envelope: MessageEnvelope? {
        guard role == "user" else { return nil }
        if let provenance { return MessageEnvelope(provenance: provenance, text: text) }
        return MessageEnvelope.parse(text)
    }
}
