import Foundation

/// Everything the app needs from a Repowire mesh. `RelayAPI` talks to a real
/// daemon through the relay; `FixtureMesh` serves deterministic data for
/// previews, UI tests, and design screenshots.
public protocol MeshService: Sendable {
    /// Proves the key is accepted and a daemon is connected behind it.
    func validate() async throws
    func peers() async throws -> [Peer]
    func events(since: String?) async throws -> [MeshEvent]
    func events(since: String?, machine: String?) async throws -> [MeshEvent]
    /// Live events after `since` (an event id), or the daemon's whole window
    /// when nil. Ends when the connection drops; callers reconnect. A daemon
    /// older than `?since` on the stream sends the whole window regardless, so
    /// callers dedupe by id.
    func eventStream(since: String?) -> AsyncThrowingStream<MeshEvent, Error>
    /// A page of a peer's conversation, newest last; `before` is a page's `nextBefore`.
    func transcript(peerId: String, limit: Int, before: String?) async throws -> TranscriptPage
    /// Read-only recall on the canonical peer's owning machine. No global search.
    func peerTimeline(peerId: String, sessionId: String?, machine: RecallMachine) async throws -> PeerRecallPage
    func searchPeerTimeline(peerId: String, query: String, sessionId: String?, machine: RecallMachine) async throws -> PeerRecallPage
    /// Sends, replies or forwards as the human through `POST /conversation`;
    /// throws `ConversationUnsupported` on a daemon that predates it.
    func postConversation(_ post: ConversationPost) async throws -> ConversationSent
    /// Messages the peer received, newest first, without bodies. Empty from a
    /// daemon or relay that does not expose `/messages`.
    func messages(to peerId: String, limit: Int) async throws -> [PeerMessage]
    /// One message's body, without marking it read.
    func messageBody(id: String, peerId: String) async throws -> String
    /// A conversation item's full text by its id (`inb-` from /inbox/{id},
    /// `msg-` from /messages/{id}); nil for an item with no body to pull.
    func itemBody(id: String) async throws -> String?
    /// The stages the daemon recorded for an ask, oldest first.
    func trace(correlationId: String) async throws -> [String]
    /// Where an ask stands: delivered or queued, open or closed.
    func thread(correlationId: String) async throws -> AskThread
    /// Exact owner-machine read; older implementations refuse non-home routing.
    func thread(correlationId: String, machine: String?) async throws -> AskThread
    /// Reminds the ask's holder; the daemon allows one per 10 minutes per ask.
    func nudge(correlationId: String) async throws
    /// A read-only share link to an agent's conversation (`POST /shares`).
    func share(peerName: String) async throws -> MeshShare
    /// Ends a share link before it expires (`DELETE /shares/{id}`).
    func revokeShare(id: String) async throws
    /// Stores a file on the daemon for a later send. Files over 10 MB are refused here.
    func upload(_ data: Data, filename: String, contentType: String) async throws -> AttachmentRef
    func answer(correlationId: String, optionId: String?, outcome: String?, text: String?) async throws
    /// The human's inbox, newest first.
    func inbox() async throws -> [InboxItem]
    /// A page of one conversation (a peer id, or `*` for every agent) at a zoom.
    func conversation(peer: String, zoom: Zoom, types: [ActivityType], cursor: ConversationCursor, limit: Int) async throws
        -> ConversationPage
    /// The Talking to picker: Every agent first, then each conversation with its counts.
    func conversations() async throws -> ConversationList
    /// Marks an item read on every surface.
    func markRead(itemId: String) async throws
    /// Replies to an item: acks or answers its open ask, or asks its sender back.
    func reply(itemId: String, text: String, optionId: String?) async throws
    /// One page of a job group, newest first; `cursor` is a page's `nextCursor`.
    /// An older daemon answers with the complete list (`paged == false`).
    func jobs(group: JobGroup, cursor: String?) async throws -> JobsPage
    /// A daemon-owned page of one recurring template’s retained work records.
    func jobRuns(calendarId: String, cursor: String?) async throws -> JobRunsPage
    func jobStatus(id: String) async throws -> JobStatus
    func jobResult(id: String) async throws -> JobResult
    func recurringJob(id: String) async throws -> RecurringJob
    func registerDevice(token: String, environment: String, name: String) async throws
    /// Echoes the nonce the relay sent this device in a background push, which
    /// proves the app holds the token it registered.
    func verifyDevice(token: String, nonce: String) async throws

    // Machines (rfcs/machines.md). A nil machine is the owner's home machine.
    /// The owner's online machines, home first.
    func machines() async throws -> [Machine]
    /// One machine's agents, each marked with that machine.
    func peers(machine: String?) async throws -> [Peer]
    /// Every machine's agents in one read (`GET /peers?machines=all`, #820):
    /// nil from a daemon before it, which lists only its own.
    func everyPeer() async throws -> EveryPeer?
    func transcript(peerId: String, limit: Int, before: String?, machine: String?) async throws -> TranscriptPage
    /// A page of an agent's timeline on the machine it runs on, newest work
    /// without `before`; `before` is a page's `nextBefore`. `around` (a
    /// turn's `session_id:turn_id`) reads from just before that turn to the
    /// newest: a 404 when it is not among the newest 500 items (#1013).
    func timeline(peerId: String, limit: Int, before: String?, around: String?, machine: String?) async throws -> TimelinePage
    /// One of the agent's tool calls read whole, by the timeline's call id:
    /// a 404 for a call its history does not hold, and from a daemon before
    /// the route.
    func toolCall(peerId: String, callId: String, sessionId: String?, machine: String?) async throws -> ToolCallDetail
    /// The agent's pane read once (#665): its visible screen, or a
    /// PaneRefusal saying why not. Never cached.
    func pane(peerId: String, machine: String?) async throws -> PaneCapture
    /// The agent's pane while the stream is open: a screen at once, then one
    /// each time it changes. A PaneRefusal ends it.
    func paneStream(peerId: String, machine: String?) -> AsyncThrowingStream<PaneCapture, Error>
    /// The agent's session grants: tools it runs without asking (daemon #1059).
    func approvalGrants(peerId: String, machine: String?) async throws -> [ApprovalGrant]
    func revokeApprovalGrant(peerId: String, grantId: String, machine: String?) async throws
    /// Each live agent's session changes on that machine, by peer id.
    func sessionChanges(machine: String?) async throws -> [String: SessionChanges]
    /// That machine's own event stream. Home's stream does not carry another
    /// machine's chat, so an open thread with an agent there follows this.
    func eventStream(since: String?, machine: String?) -> AsyncThrowingStream<MeshEvent, Error>
    /// What that machine lets you spawn.
    func spawnConfig(machine: String?) async throws -> SpawnConfig
    /// Starts an agent there; its display name when the daemon gives one.
    func spawn(_ spawn: SpawnRequest, machine: String?) async throws -> String?
}

public enum MeshError: LocalizedError, Equatable {
    case unauthorized
    case noDaemon
    case server(status: Int, message: String)
    case invalidURL
    case attachmentTooLarge(bytes: Int)
    /// The machine a request named is not connected (404 `machine_offline`).
    case machineOffline(String)
    /// The daemon reached is not the machine named (421 `machine_mismatch`):
    /// a daemon reached directly, not through the relay. Nothing ran.
    case machineMismatch(reached: String, asked: String)
    /// An agent on another machine with no address from the daemon: where to
    /// send is unknown, and the app does not guess. Its handle, as the web
    /// writes it: `@name@machine`.
    case unaddressable(String)

    /// One plain sentence a person can act on. The relay's own text, when there
    /// is any, stays in `detail`.
    public var errorDescription: String? {
        switch self {
        case .unauthorized: "The relay didn't accept this key. Check it in Settings."
        case .noDaemon: "Your computer isn't connected to the relay. Is the Repowire daemon running?"
        case .invalidURL: "That relay address isn't valid."
        case .machineOffline(let machine): "\(machine) is offline."
        case .machineMismatch(let reached, let asked): "That reached \(reached), not \(asked). Open it through the relay."
        case .unaddressable(let name): "Can't send to \(name): its machine didn't say where. Update Repowire there."
        case .attachmentTooLarge(let bytes):
            "That file is \(ByteCountFormatter.string(fromByteCount: Int64(bytes), countStyle: .file)). Attachments can be up to 10 MB."
        case .server(let status, let message):
            switch status {
            case 502 where message.contains("larger than the relay carries"): "That was too much to send to your phone at once."
            case 502, 503: "Your computer didn't answer through the relay. Try again in a moment."
            case 504: "Your computer took too long to answer."
            // The daemon's own sentence, as every surface shows it (#818).
            case 404 where message.hasPrefix("Unknown peer: "): message
            case 404: "That isn't there any more."
            case 413: "That file is too big to send. Attachments can be up to 10 MB."
            case 507: "Your computer's attachment space is full. Old attachments clear out after a while."
            // A conflict says which in its own sentence: an ask held on
            // another machine (held_elsewhere), one handed on (ask_delegated),
            // a job's ask, or a name two agents share. A bare code or nothing
            // keeps the name sentence, the 409 the app met first.
            case 409 where message.contains(" "): message
            case 409: "More than one agent has that name."
            case 429: "Already nudged in the last 10 minutes."
            case 500..<600: "Something went wrong on your computer's side."
            default: message.isEmpty ? "The request failed." : message
            }
        }
    }

    /// The raw reason behind the sentence, for a "Details" disclosure.
    /// What the daemon said (its `detail`), as given: failed sends show it,
    /// as the web does.
    public var said: String? {
        if case .server(_, let message) = self, !message.isEmpty { return message }
        return nil
    }

    public var detail: String? {
        switch self {
        // Status 0 wraps the app's own sentence: nothing more to show.
        case .server(0, _): nil
        case .server(let status, let message): message.isEmpty ? "HTTP \(status)" : "HTTP \(status): \(message)"
        default: nil
        }
    }
}

extension MeshService {
    public func events(since: String?, machine: String?) async throws -> [MeshEvent] {
        guard machine == nil else {
            throw MeshError.server(status: 0, message: "This connection cannot read that machine's retained events.")
        }
        return try await events(since: since)
    }

    public func peerTimeline(peerId: String, sessionId: String?, machine: RecallMachine) async throws -> PeerRecallPage {
        throw RecallFailure.unavailable
    }
    public func searchPeerTimeline(peerId: String, query: String, sessionId: String?, machine: RecallMachine) async throws -> PeerRecallPage
    {
        throw RecallFailure.unavailable
    }
}

/// What the daemon said about a send: the ask it opened, or, for a reply to
/// one of the human's open asks (daemon #734), the ask it answered instead.
public struct SendResult: Sendable, Equatable {
    public var correlationId: String?
    /// "acked" or "answered" when the send answered an open ask rather than
    /// opening a new one; nil otherwise and from older daemons.
    public var answered: String?

    public init(correlationId: String?, answered: String? = nil) {
        self.correlationId = correlationId
        self.answered = answered
    }
}

// Preserve existing conformers without silently reading the home daemon for a
// requested remote owner. FixtureMesh keeps its established home-only behavior.
extension MeshService {
    public func thread(correlationId: String, machine: String?) async throws -> AskThread {
        guard machine == nil else { throw MeshError.server(status: 501, message: "Machine-scoped thread reads are unavailable.") }
        return try await thread(correlationId: correlationId)
    }
}

extension MeshService {
    public func timeline(peerId: String, limit: Int, before: String?, machine: String?) async throws -> TimelinePage {
        try await timeline(peerId: peerId, limit: limit, before: before, around: nil, machine: machine)
    }
}
