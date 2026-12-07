import Foundation
import Synchronization

/// A mesh peer as returned by `GET /peers`.
public struct Peer: Codable, Identifiable, Hashable, Sendable {
    public enum Status: String, Codable, Sendable {
        case online, busy, offline
    }

    public var peerId: String
    public var name: String
    public var displayName: String?
    public var status: Status
    public var turnState: String?
    public var machine: String?
    public var path: String?
    public var backend: String?
    public var model: String?
    public var circle: String?
    public var role: String?
    public var description: String?
    public var addressable: Bool?
    public var initiator: String?
    public var parentRuntimeId: String?
    public var source: String?
    public var parentPeerId: String?
    public var ephemeral: Bool?
    public var addressableReason: String?
    public var metadata: PeerRuntimeMetadata?
    public var lastSeen: String?
    /// False for a circle that never leaves its machine (a reserved name such
    /// as a tmux session number); the daemon decides (`circle_shared`).
    public var circleShared: Bool?
    /// The machine it was read from, when that is not home (rfcs/machines.md).
    /// Set by the client, not sent by the daemon.
    public var machineId: String?
    /// The friendly name the daemon computes for lists and titles ("Repowire
    /// 3", "Bob on desk"); nil from older daemons and for the human and bridges.
    public var label: String?
    /// Read from its own machine (home unreachable): the label as every other
    /// machine shows it ("Bob on desk"), to use as given.
    public var remoteLabel: String?
    /// The same row's ready-made handle from other machines (`name@machine`).
    public var remoteName: String?
    /// What to send to to reach it (`peer_id@machine` for one on another
    /// machine), as the daemon says; the client never builds it. Nil from
    /// older daemons.
    public var address: String?
    public var lastSeenDate: Date? { lastSeen.flatMap(MeshEvent.parseDate) }

    public var id: String { peerId }
    /// The name the mesh routes by: display_name, else name (handles, @mentions).
    public var wireName: String {
        guard let displayName, !displayName.isEmpty else { return name }
        return displayName
    }

    /// The mesh's coordinating agent (`role: orchestrator`), the human's main contact.
    public var isOrchestrator: Bool { role == "orchestrator" }

    /// Mirrors the dashboard's default roster rule: peers someone can send work to.
    public var isListed: Bool {
        addressable != false && initiator != "system" && role != "human" && role != "service"
    }

    public init(peerId: String, name: String, displayName: String? = nil, status: Status, circle: String? = nil, description: String? = nil)
    {
        self.peerId = peerId
        self.name = name
        self.displayName = displayName
        self.status = status
        self.circle = circle
        self.description = description
    }
}

/// Only the source-owned runtime ID is retained for relationship inspection.
/// It is metadata, not proof of the active execution binding.
public struct PeerRuntimeMetadata: Codable, Hashable, Sendable {
    public var runtimeSessionId: String?
    public init(runtimeSessionId: String? = nil) { self.runtimeSessionId = runtimeSessionId }
}

public struct QuestionOption: Codable, Hashable, Sendable, Identifiable {
    public var id: String
    public var title: String
    public var description: String?

    public init(id: String, title: String, description: String? = nil) {
        self.id = id
        self.title = title
        self.description = description
    }
}

/// The structured question an `ask` event can carry.
public struct AskQuestion: Codable, Hashable, Sendable {
    public var kind: String
    public var prompt: String?
    public var options: [QuestionOption]?
    public var blocking: Bool?
    public var scope: String?

    public var isApproval: Bool { scope == "tool_permission" }

    public init(kind: String, prompt: String? = nil, options: [QuestionOption]? = nil, blocking: Bool? = nil, scope: String? = nil) {
        self.kind = kind
        self.prompt = prompt
        self.options = options
        self.blocking = blocking
        self.scope = scope
    }
}

/// One entry from the daemon's dashboard event log (`/events`, `/events/stream`).
public struct MeshEvent: Codable, Identifiable, Hashable, Sendable {
    public var id: String
    public var type: String
    public var timestamp: String
    public var from: String?
    public var to: String?
    public var fromPeerId: String?
    public var toPeerId: String?
    /// Which agent `peer_id`, `from_peer_id` and `to_peer_id` name when they
    /// are home's `remote:` ids.
    public var remote: RemoteRef?
    public var fromRemote: RemoteRef?
    public var toRemote: RemoteRef?
    public var text: String?
    public var correlationId: String?
    public var question: AskQuestion?
    public var peer: String?
    public var peerId: String?
    public var peerName: String?
    public var role: String?
    public var sessionId: String?
    public var newStatus: String?
    /// A `peer_status` event's new status (its payload, at the top level).
    public var status: String?
    /// Its turn state too, from daemon v0.22.2 (#879), even when only the
    /// turn changed; nil from older daemons.
    public var turnState: String?

    /// Attached by ReceivedMeshEvent from the same flat root; never a wire field.
    public var runtimeActivity: RuntimeActivity?

    private enum CodingKeys: String, CodingKey {
        case id, type, timestamp, from, to, fromPeerId, toPeerId, remote, fromRemote, toRemote, text, correlationId
        case question, peer, peerId, peerName, role, sessionId, newStatus, status, turnState
    }

    public init(
        id: String, type: String, timestamp: String = "", from: String? = nil, to: String? = nil, text: String? = nil,
        correlationId: String? = nil, question: AskQuestion? = nil
    ) {
        self.id = id
        self.type = type
        self.timestamp = timestamp
        self.from = from
        self.to = to
        self.text = text
        self.correlationId = correlationId
        self.question = question
    }

    /// Registry lifecycle events describe one peer rather than a routed message.
    public var isLifecycle: Bool {
        type.hasPrefix("peer_") || type == "status_change" || type == "offline_peer_still_has_runtime_evidence"
    }

    public var date: Date? { MeshEvent.parseDate(timestamp) }

    /// Parses each timestamp string once. Views sort by these dates on every
    /// render, and a fresh `ISO8601DateFormatter` per call cost about a second
    /// per Home render on a phone, enough for iOS to kill the app.
    static func parseDate(_ value: String) -> Date? {
        dateCache.withLock { $0.date(value) }
    }

    private static let dateCache = Mutex(DateCache())
}

/// Timestamp strings the app has parsed, with the two formatters the daemon's
/// forms need (with and without fractional seconds). Bounded, so a long
/// session cannot grow it without limit.
struct DateCache: ~Copyable {
    private var dates: [String: Date] = [:]
    private let fractional: ISO8601DateFormatter = {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return formatter
    }()
    private let whole = ISO8601DateFormatter()

    mutating func date(_ value: String) -> Date? {
        if let known = dates[value] { return known }
        guard let parsed = fractional.date(from: value) ?? whole.date(from: value) else { return nil }
        if dates.count > 10_000 { dates.removeAll(keepingCapacity: true) }
        dates[value] = parsed
        return parsed
    }
}

/// One item in the human peer's durable inbox (`GET /inbox`). Read and replied
/// state is shared by every surface: Telegram, the dashboard, and this app.
public struct InboxItem: Codable, Identifiable, Hashable, Sendable {
    public var id: String
    public var kind: String
    public var from: String
    /// The sender's friendly name (daemon #857).
    public var fromLabel: String?
    public var fromPeerId: String?
    /// Which agent `from_peer_id` names when it is home's `remote:` id.
    public var fromRemote: RemoteRef?
    public var correlationId: String?
    public var text: String
    public var createdAt: String
    public var read: Bool
    public var replied: Bool
    /// The daemon's own word on whether the item's ask is still open.
    public var answerable: Bool?
    public var question: AskQuestion?
    /// The human's answer to this ask, from any surface: their words, or the
    /// chosen option's title (daemon schema 21; nil from older daemons).
    public var replyText: String?
    public var repliedAt: String?
    /// The message this item replies to (daemon schema 22).
    public var inReplyTo: String?
    /// How its sender settled it (#732): "withdrawn" for an ask, "resolved"
    /// for a note. Nil while open and from older daemons.
    public var resolution: String?
    public var resolvedBy: String?
    public var resolvedAt: String?
    public var resolutionReason: String?

    public init(
        id: String, kind: String, from: String, text: String, createdAt: String = "", correlationId: String? = nil,
        question: AskQuestion? = nil, read: Bool = false, replied: Bool = false, answerable: Bool? = nil, fromPeerId: String? = nil
    ) {
        self.answerable = answerable
        self.fromPeerId = fromPeerId
        self.id = id
        self.kind = kind
        self.from = from
        self.text = text
        self.createdAt = createdAt
        self.correlationId = correlationId
        self.question = question
        self.read = read
        self.replied = replied
    }

    public var date: Date? { MeshEvent.parseDate(createdAt) }
    public var repliedDate: Date? { repliedAt.flatMap(MeshEvent.parseDate) }

    /// An ask still waiting on the human: the daemon calls it answerable and
    /// nobody has replied on any surface.
    public var needsReply: Bool { kind == "ask" && answerable != false && !replied }

    /// Where an ask stands, the one word every screen uses for it (Prass:
    /// "screens are contradicting each other"). Nil for anything but an ask.
    public enum AskState: Sendable, Equatable {
        /// Waiting on you.
        case open
        /// You replied, on any surface.
        case answered
        /// Its sender (or the operator) took it back (#732).
        case withdrawn(by: String?)
        /// No answer before it timed out, or its asker left the mesh (#733).
        case expired
        /// The daemon no longer holds it: closed while it was down (#733).
        case lost
        /// Closed without a reply from you some other way: superseded, not
        /// delivered, settled by whoever you handed it to.
        case closed
    }

    public var askState: AskState? {
        guard kind == "ask" else { return nil }
        switch resolution {
        case "withdrawn": return .withdrawn(by: resolvedBy)
        case "expired": return .expired
        case "lost": return .lost
        default: break
        }
        if needsReply { return .open }
        return replied || replyText != nil ? .answered : .closed
    }

    /// A note its sender closed (#732), with who closed it.
    public var resolvedNote: String?? { kind != "ask" && resolution == "resolved" ? .some(resolvedBy) : nil }
}

/// An open question for the human, derived from the event log.
public struct PendingQuestion: Identifiable, Hashable, Sendable {
    public var correlationId: String
    public var from: String
    public var text: String
    public var question: AskQuestion
    public var askedAt: Date?

    public var id: String { correlationId }

    public init(correlationId: String, from: String, text: String, question: AskQuestion, askedAt: Date? = nil) {
        self.correlationId = correlationId
        self.from = from
        self.text = text
        self.question = question
        self.askedAt = askedAt
    }

    /// An `ask` carrying a question opens one; a later `ack` with the same
    /// correlation id closes it. Same rule as the web dashboard.
    public static func derive(from events: [MeshEvent]) -> [PendingQuestion] {
        var open: [String: PendingQuestion] = [:]
        var order: [String] = []
        for event in events {
            guard let cid = event.correlationId else { continue }
            if event.type == "ask", let question = event.question, question.kind != "acknowledge" {
                if open[cid] == nil { order.append(cid) }
                open[cid] = PendingQuestion(
                    correlationId: cid, from: event.from ?? "?", text: event.text ?? "", question: question, askedAt: event.date)
            } else if event.type == "ack" {
                open[cid] = nil
            }
        }
        return order.compactMap { open[$0] }
    }
}

public struct TranscriptTurn: Codable, Hashable, Sendable, Identifiable {
    /// One tool call in a turn, as the daemon groups them (#965): a call that
    /// started a subagent carries that run, whose calls have the same shape,
    /// to any depth. Everything past `name` and `input` is optional; an older
    /// daemon sends only those two.
    public struct ToolCall: Codable, Hashable, Sendable {
        public enum Status: String, Codable, Sendable {
            case running, done, failed
        }

        public var id: String?
        public var name: String
        /// An MCP call's server and tool, as the daemon splits them; absent
        /// for a built-in tool and from an older daemon (`ToolName`).
        public var server: String?
        public var tool: String?
        /// At most 300 characters, often JSON.
        public var input: String
        /// Absent on turns only a live event recorded: read as done.
        public var status: Status?
        public var startedAt: String?
        public var endedAt: String?
        /// The first line of a failed call's result.
        public var error: String?
        public var subagent: Subagent?

        public init(
            id: String? = nil, name: String, server: String? = nil, tool: String? = nil, input: String, status: Status? = nil,
            startedAt: String? = nil, endedAt: String? = nil, error: String? = nil, subagent: Subagent? = nil
        ) {
            self.id = id
            self.name = name
            self.server = server
            self.tool = tool
            self.input = input
            self.status = status
            self.startedAt = startedAt
            self.endedAt = endedAt
            self.error = error
            self.subagent = subagent
        }

        public var state: Status { status ?? .done }

        /// What its row shows: the tool in words, and its MCP server.
        public var toolName: ToolName { ToolName(name: name, server: server, tool: tool) }

        /// How long it ran, once it ended.
        public var duration: TimeInterval? { Subagent.span(startedAt, endedAt) }

        /// A call still running here or anywhere under it.
        public var isRunning: Bool { state == .running || subagent?.toolCalls?.contains(where: \.isRunning) == true }

        /// Its time at `now`: how long it ran once ended, how long so far
        /// while running, nil when the daemon gave no start.
        public func elapsed(at now: Date) -> TimeInterval? {
            if let duration { return duration }
            guard state == .running, let start = (startedAt ?? subagent?.startedAt).flatMap(MeshEvent.parseDate) else { return nil }
            return max(0, now.timeIntervalSince(start))
        }
    }

    /// A subagent's run under the call that started it.
    public struct Subagent: Codable, Hashable, Sendable {
        public var id: String?
        /// Its role: `general-purpose`, `web-fetch`, a Codex agent role.
        public var type: String?
        public var description: String?
        public var status: ToolCall.Status?
        public var startedAt: String?
        public var endedAt: String?
        /// Its final answer, or its latest words while running.
        public var text: String?
        public var toolCalls: [ToolCall]?

        public init(
            id: String? = nil, type: String? = nil, description: String? = nil, status: ToolCall.Status? = nil, startedAt: String? = nil,
            endedAt: String? = nil, text: String? = nil, toolCalls: [ToolCall]? = nil
        ) {
            self.id = id
            self.type = type
            self.description = description
            self.status = status
            self.startedAt = startedAt
            self.endedAt = endedAt
            self.text = text
            self.toolCalls = toolCalls
        }

        static func span(_ start: String?, _ end: String?) -> TimeInterval? {
            guard let start = start.flatMap(MeshEvent.parseDate), let end = end.flatMap(MeshEvent.parseDate) else { return nil }
            return max(0, end.timeIntervalSince(start))
        }
    }

    public var role: String
    public var text: String
    public var timestamp: String
    public var sessionId: String
    public var turnId: String
    public var toolCalls: [ToolCall]?
    /// Who wrote a user turn, as the daemon reads its own delivery envelope
    /// back (docs/reference/http-api.md, "Who wrote a transcript turn"). Nil
    /// on assistant turns and from a daemon older than #691.
    public var provenance: Provenance?

    public var id: String { "\(sessionId):\(turnId)" }
    public var date: Date? { MeshEvent.parseDate(timestamp) }
}

public struct TranscriptPage: Codable, Sendable {
    /// The daemon pages newest first (`pageHistory` in daemon-go/hub); the app
    /// reads a conversation oldest first. A page already oldest first (a
    /// fixture, an older daemon) is left as it is.
    public static func oldestFirst(_ turns: [TranscriptTurn]) -> [TranscriptTurn] {
        guard let first = turns.first?.date, let last = turns.last?.date, first > last else { return turns }
        return turns.reversed()
    }

    public var turns: [TranscriptTurn]
    public var nextBefore: String?
    public var repowireSessionId: String?
    public var runtimeSessionId: String?
    public var bindingStatus: String?
    public var historyBackend: String?

    public var activityBinding: ActivityBinding? {
        guard bindingStatus == "active", historyBackend == "codex",
            let durable = repowireSessionId, !durable.isEmpty,
            let runtime = runtimeSessionId, !runtime.isEmpty
        else { return nil }
        return ActivityBinding(durable: durable, runtime: runtime)
    }

    public init(turns: [TranscriptTurn], nextBefore: String?, repowireSessionId: String?) {
        self.turns = turns
        self.nextBefore = nextBefore
        self.repowireSessionId = repowireSessionId
    }
}

public struct Job: Codable, Hashable, Sendable, Identifiable {
    public var jobId: String?
    public var workId: String?
    public var title: String?
    public var kind: String?
    public var state: String?
    public var phase: String?
    public var resultSummary: String?
    public var sourceKind: String?
    public var sourceId: String?
    public var dueAt: String?
    public var group: String?
    public var assignedPeerId: String?
    public var createdAt: String?
    public var updatedAt: String?

    public var id: String { jobId.flatMap { $0.isEmpty ? nil : $0 } ?? workId ?? "" }
    /// Only the daemon's explicit relationship makes this a calendar occurrence.
    public var calendarId: String? { sourceKind == "calendar" ? sourceId : nil }

    public var isActive: Bool {
        guard let state else { return false }
        return !["completed", "failed", "cancelled", "expired", "unavailable"].contains(state)
    }
}

extension Job {
    private enum CodingKeys: String, CodingKey {
        case jobId, workId, title, kind, state, phase, resultSummary, sourceKind, sourceId, dueAt, group, assignedPeerId, createdAt,
            updatedAt
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.init(
            jobId: try c.decodeIfPresent(String.self, forKey: .jobId),
            workId: try c.decodeIfPresent(String.self, forKey: .workId),
            title: try c.decodeIfPresent(String.self, forKey: .title), kind: try c.decodeIfPresent(String.self, forKey: .kind),
            state: try c.decodeIfPresent(String.self, forKey: .state), phase: try c.decodeIfPresent(String.self, forKey: .phase),
            resultSummary: try c.decodeIfPresent(String.self, forKey: .resultSummary),
            sourceKind: try c.decodeIfPresent(String.self, forKey: .sourceKind),
            sourceId: try c.decodeIfPresent(String.self, forKey: .sourceId),
            dueAt: try c.decodeIfPresent(String.self, forKey: .dueAt), group: try c.decodeIfPresent(String.self, forKey: .group),
            assignedPeerId: try c.decodeIfPresent(String.self, forKey: .assignedPeerId),
            createdAt: try c.decodeIfPresent(String.self, forKey: .createdAt),
            updatedAt: try c.decodeIfPresent(String.self, forKey: .updatedAt))
        guard !id.isEmpty else {
            throw DecodingError.dataCorrupted(.init(codingPath: decoder.codingPath, debugDescription: "Work record has no identity"))
        }
    }
}

/// One response from `GET /jobs`. A daemon that pages always sends
/// `next_cursor` (null on the last page); an older one ignores `limit`, omits
/// the key and returns the complete list. So the key's presence, not its value,
/// says which (docs/reference/http-api.md#pages).
public struct JobsPage: Decodable, Sendable {
    public var work: [Job]
    public var recurring: [RecurringJob]
    public var nextCursor: String?
    /// The daemon paged this response; false means `work` is the complete list.
    public var paged: Bool

    public init(work: [Job], recurring: [RecurringJob] = [], nextCursor: String?, paged: Bool) {
        self.work = work
        self.recurring = recurring
        self.nextCursor = nextCursor
        self.paged = paged
    }

    enum CodingKeys: String, CodingKey { case work, recurring, nextCursor }

    public init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        work = (try? container.decode(Lossy<Job>.self, forKey: .work).elements) ?? []
        recurring = (try? container.decode(Lossy<RecurringJob>.self, forKey: .recurring).elements) ?? []
        paged = container.contains(.nextCursor)
        nextCursor = try container.decodeIfPresent(String.self, forKey: .nextCursor)
    }
}

/// The daemon's job list views, the same groups the dashboard's tabs use.
public enum JobGroup: String, Sendable, CaseIterable {
    /// Failed or runner unavailable.
    case attention
    /// Not finished.
    case active
    /// Completed, cancelled or expired.
    case closed

    /// The same split, for a daemon that returns the complete list.
    public func contains(_ job: Job) -> Bool {
        if let group = job.group { return group == rawValue }
        return switch self {
        case .attention: ["failed", "unavailable"].contains(job.state ?? "")
        case .active: job.isActive && !JobGroup.attention.contains(job)
        case .closed: ["completed", "cancelled", "expired"].contains(job.state ?? "")
        }
    }
}

/// A message a peer received, from the daemon's record (`GET /messages?peer=`).
/// The list carries a preview; `body` comes from `GET /messages/{id}`.
public struct PeerMessage: Decodable, Hashable, Sendable, Identifiable {
    public var messageId: String
    public var kind: String?
    public var from: String?
    public var fromPeerId: String?
    public var fromRole: String?
    public var correlationId: String?
    public var preview: String?
    public var createdAt: String?
    public var body: String?
    /// The message this one replies to: an id the daemon stores, never resolves.
    public var inReplyTo: String?

    public var id: String { messageId }
    /// Sent by the human, from any surface (the app, Telegram, Slack, the dashboard).
    public var isFromHuman: Bool {
        fromRole == "human" || MessageEnvelope.humanSurfaces.contains((from ?? "").lowercased())
    }
    public var date: Date? { createdAt.flatMap(MeshEvent.parseDate) }

    public init(
        messageId: String, kind: String?, from: String?, fromPeerId: String?, correlationId: String?, createdAt: String?, body: String?
    ) {
        self.messageId = messageId
        self.kind = kind
        self.from = from
        self.fromPeerId = fromPeerId
        self.correlationId = correlationId
        self.createdAt = createdAt
        self.body = body
    }

    /// The text without a recall block the daemon put in front of it.
    public var text: String? { body.map { MessageEnvelope.make(sender: .terminal, kind: .message, body: $0).body } }
}

/// A file the daemon stored from `POST /attachments`, sent along with a message.
public struct AttachmentRef: Codable, Hashable, Sendable {
    public var id: String?
    public var path: String?
    public var filename: String?
    public var size: Int?
    public var contentType: String?
    public var binding: LocalAttachmentBinding?

    public init(id: String?, path: String?, filename: String?, size: Int?, contentType: String?, binding: LocalAttachmentBinding? = nil) {
        self.id = id
        self.path = path
        self.filename = filename
        self.size = size
        self.contentType = contentType
        self.binding = binding
    }

    /// The daemon refuses a larger file (`maxAttachmentFileSize`, 10 MB).
    public static let maxBytes = 10 * 1024 * 1024

    /// The JSON the daemon's send routes take in `attachments`.
    var payload: [String: Any] {
        var out: [String: Any] = [:]
        if let id { out["id"] = id }
        if let path { out["path"] = path }
        if let filename { out["filename"] = filename }
        if let size { out["size"] = size }
        if let contentType { out["content_type"] = contentType }
        if let binding, binding.matches(id) { out["binding"] = binding.payload }
        return out
    }
}

/// How a message to a peer is sent: `ask` expects an ack, `notify` does not.
public enum SendMode: String, Sendable, CaseIterable {
    case ask, notify
}

/// A decoding wrapper that keeps going when one element is malformed, so a new
/// event type with an unexpected field never blanks the whole feed.
struct Lossy<Element: Decodable>: Decodable {
    var elements: [Element]

    init(from decoder: Decoder) throws {
        var container = try decoder.unkeyedContainer()
        var elements: [Element] = []
        while !container.isAtEnd {
            if let element = try? container.decode(Element.self) {
                elements.append(element)
            } else {
                _ = try? container.decode(Discard.self)
            }
        }
        self.elements = elements
    }

    private struct Discard: Decodable {}
}

/// Where an ask stands, from the daemon's wire view (`GET /wire/threads/{id}`).
public struct AskThread: Decodable, Hashable, Sendable {
    /// `delivered` once the holder's runtime accepted it; `deferred` while a busy
    /// holder has it queued; `pending`, `failed`, `queue_expired` and others otherwise.
    public var state: String
    public var open: Bool
    /// The holder's assistant turns since it was handed the ask; -1 when not counted.
    public var holderTurns: Int?
    /// Optional source envelope. Older daemons/fixtures remain status-only.
    public var id: String?
    public var kind: String?
    public var from: RecordedWireParty?
    public var holder: RecordedWireParty?
    public var via: [RecordedWireParty]?
    public var protected: Bool?
    public var protectedBy: String?
    public var stages: [RecordedWireStage]?

    public init(state: String, open: Bool, holderTurns: Int? = nil) {
        self.state = state
        self.open = open
        self.holderTurns = holderTurns
    }

    public var isDelivered: Bool { state == "delivered" }
    public var didFail: Bool { state == "failed" || state.hasPrefix("queue_") }
}

/// The daemon's account of who wrote a user turn.
public struct Provenance: Codable, Hashable, Sendable {
    public struct Sender: Codable, Hashable, Sendable {
        /// `peer`, `human`, `terminal`, `system` or `unknown`.
        public var kind: String
        public var name: String?
        public var peerId: String?
        public var surface: String?
    }

    public struct Attachment: Codable, Hashable, Sendable {
        public var id: String?
        public var filename: String?
    }

    public var sender: Sender
    /// For a `system` sender: `compaction`, `task_notification`, `meta` or `recall`.
    public var systemKind: String?
    /// The daemon's record matched the envelope. When false the sender is
    /// only what the envelope claims.
    public var verified: Bool?
    /// `ask`, `notify`, `broadcast`, `reply` or `message`.
    public var messageKind: String?
    public var messageId: String?
    public var correlationId: String?
    /// The message this turn replies to, when its sender linked one.
    public var inReplyTo: String?
    /// `push`, or `nudge` when `body` is only the pull pointer.
    public var deliveredAs: String?
    public var body: String?
    public var attachments: [Attachment]?
}

/// A repowire share link: one agent's conversation, read-only, for anyone
/// with the link until it expires or is revoked (`repowire share`, the
/// daemon's `/shares`, made by the relay).
public struct MeshShare: Sendable, Hashable, Identifiable {
    public let id: String
    public let url: URL
    public let peerName: String
    public let expiresAt: Date?

    public init(id: String, url: URL, peerName: String, expiresAt: Date?) {
        self.id = id
        self.url = url
        self.peerName = peerName
        self.expiresAt = expiresAt
    }

    /// The daemon's answer to `POST /shares`: the relay's token plus its URL.
    init?(json object: [String: Any]) {
        guard let id = object["share_id"] as? String, let link = (object["url"] as? String).flatMap(URL.init(string:)) else { return nil }
        self.init(
            id: id, url: link, peerName: object["peer_name"] as? String ?? "",
            expiresAt: (object["expires_at"] as? String).flatMap(MeshEvent.parseDate))
    }
}
