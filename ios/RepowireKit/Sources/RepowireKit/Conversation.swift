import Foundation

// The daemon's conversations projection (chat-activity-gateway.md, section 2a,
// "API contract (v1)"): one conversation per (human, peer), read at a zoom.
// The daemon decides what each view holds; the app renders it.

/// How much of the mesh around your conversation shows.
public enum Zoom: String, Sendable, CaseIterable, Codable {
    /// Asks, acks and replies with the human.
    case direct
    /// `direct` plus the handoffs it set off.
    case chatter
    /// Everything about the peer, filterable by type.
    case all
}

/// The `all` zoom's filter classes.
public enum ActivityType: String, Sendable, CaseIterable, Codable {
    case message
    case askFlow = "ask_flow"
    case delivery, peer, system, turn

    /// A class a newer daemon adds reads as `system` rather than losing the item.
    public init(from decoder: Decoder) throws {
        self = ActivityType(rawValue: try decoder.singleValueContainer().decode(String.self)) ?? .system
    }
}

/// One side of an item: a peer, or the human (always `name: "human"`).
public struct Party: Codable, Hashable, Sendable {
    public var peerId: String?
    /// The friendly name the daemon computes (#857).
    public var label: String?
    /// Which agent `peer_id` names when it is home's `remote:` id.
    public var remote: RemoteRef?
    public var name: String
    public var role: String?

    public var isHuman: Bool { role == "human" || name == "human" }

    /// Someone is there: an id, a name, an agent on another machine, or the
    /// human. A transcript turn's `to` is none of these (no recipient), as
    /// the web reads it (#847).
    public var isRecipient: Bool { peerId != nil || !name.isEmpty || remote != nil || isHuman }

    public init(peerId: String?, name: String, role: String?) {
        self.peerId = peerId
        self.name = name
        self.role = role
    }
}

/// The human's answer, folded under its ask (never an item of its own).
public struct ItemAnswer: Codable, Hashable, Sendable {
    public var text: String?
    public var optionId: String?
    public var surface: String?
    public var at: String?

    public init(text: String?, optionId: String? = nil, surface: String? = nil, at: String? = nil) {
        self.text = text
        self.optionId = optionId
        self.surface = surface
        self.at = at
    }
}

/// How an item closed without the human: withdrawn by its sender, resolved,
/// or closed by the daemon (`by: "daemon"`, empty `byName`).
public struct ItemResolution: Codable, Hashable, Sendable {
    public var state: String
    public var by: String?
    public var byName: String?
    public var reason: String?
    public var at: String?

    public init(state: String, by: String?, byName: String? = nil, reason: String? = nil, at: String? = nil) {
        self.state = state
        self.by = by
        self.byName = byName
        self.reason = reason
        self.at = at
    }
}

public struct ItemOption: Codable, Hashable, Sendable {
    public var id: String
    public var title: String

    public init(id: String, title: String) {
        self.id = id
        self.title = title
    }
}

/// One entry of a conversation at some zoom. Its `id` is the same at every
/// zoom, so a zoom change can keep it in view.
public struct ConversationItem: Codable, Hashable, Sendable, Identifiable {
    public enum Kind: String, Codable, Sendable {
        case message, ask, notice, activity

        /// A kind a newer daemon adds reads as `activity` rather than losing the item.
        public init(from decoder: Decoder) throws {
            self = Kind(rawValue: try decoder.singleValueContainer().decode(String.self)) ?? .activity
        }
    }

    public var id: String
    /// `inbox`, `message`, `event` or `turn`: where its body lives.
    public var source: String
    public var kind: Kind
    public var type: ActivityType
    /// The conversation it belongs to (its thread root's other party).
    public var peer: String
    /// Which agent `peer` names when it is home's `remote:` id.
    public var remote: RemoteRef?
    public var peerName: String?
    /// The conversation's friendly name (#857).
    public var peerLabel: String?
    public var from: Party
    public var to: Party?
    public var excerpt: String
    /// The full body (daemon v0.22.0, Direct items, up to 8 KB); nil from an
    /// older daemon, which sends only the excerpt.
    public var text: String?
    /// The body was longer than even that: the rest is pulled by id.
    public var textCut: Bool?
    public var createdAt: String
    public var unread: Bool?
    /// An ask's `open | answered | withdrawn | expired | closed | lost`; a
    /// notice's `resolved`; the human's own `delivered | queued | failed`.
    public var state: String?
    public var correlationId: String?
    /// The human's send: the msg- id the agent received it as, which its
    /// transcript turn names. Absent from an older daemon, and when the
    /// daemon can't name exactly one.
    public var messageId: String?
    public var threadId: String?
    public var inReplyTo: String?
    public var questionKind: String?
    /// The question's scope as its asker set it: `tool_permission` is an
    /// approval a waiting tool call blocks on.
    public var questionScope: String?
    public var options: [ItemOption]?
    public var answer: ItemAnswer?
    public var resolution: ItemResolution?
    public var surface: String?
    /// On a `chatter` or `all` item, the `direct` item it hangs off.
    public var directAnchor: String?
    public var attachmentEvidence: AttachmentEvidence?
    /// On the last item an agent sent in one of its turns: that turn, in
    /// one line under it (#1013). Absent for runtimes without a transcript.
    public var turn: AgentTurn?
    /// On your send: "uncertain" when it may have reached an agent on another
    /// machine whose connection ended before it confirmed (daemon #1435). It
    /// is never sent again, and the value never reverts.
    public var delivery: String?
    /// The daemon's words for that, present only with "uncertain".
    public var deliveryWarning: String?

    /// What to say beside your send whose delivery is uncertain: accepted,
    /// never retried, never to be resent.
    public var deliveryCaveat: String? { delivery == "uncertain" ? deliveryWarning : nil }

    public var date: Date? { MeshEvent.parseDate(createdAt) }
    public var isFromHuman: Bool { from.isHuman }
    /// An ask still waiting on the human.
    public var isOpenAsk: Bool { kind == .ask && state == "open" && !isFromHuman }
    /// An open ask that approves or denies a waiting tool call.
    public var isApproval: Bool { questionScope == "tool_permission" }
    /// An ask answered by its chips (a choice, or an approval), not by the
    /// composer: the web's split, so a written answer goes to the rest.
    public var takesChips: Bool { isApproval || questionKind == "choice" }
    /// Unread, and the human's to read: the web marks these read once seen.
    public var isUnreadForHuman: Bool { unread == true && source == "inbox" && !isFromHuman }

    public init(
        id: String, source: String, kind: Kind, type: ActivityType = .message, peer: String, peerName: String?, from: Party,
        to: Party?, excerpt: String, createdAt: String, unread: Bool? = nil, state: String? = nil, correlationId: String? = nil,
        threadId: String? = nil, inReplyTo: String? = nil, questionKind: String? = nil, options: [ItemOption]? = nil,
        answer: ItemAnswer? = nil, resolution: ItemResolution? = nil, surface: String? = nil, directAnchor: String? = nil,
        attachmentEvidence: AttachmentEvidence? = nil, turn: AgentTurn? = nil
    ) {
        self.id = id
        self.source = source
        self.kind = kind
        self.type = type
        self.peer = peer
        self.peerName = peerName
        self.from = from
        self.to = to
        self.excerpt = excerpt
        self.createdAt = createdAt
        self.unread = unread
        self.state = state
        self.correlationId = correlationId
        self.threadId = threadId
        self.inReplyTo = inReplyTo
        self.questionKind = questionKind
        self.options = options
        self.answer = answer
        self.resolution = resolution
        self.surface = surface
        self.directAnchor = directAnchor
        self.attachmentEvidence = attachmentEvidence
        self.turn = turn
    }
}

/// An ask waiting on the human, from any conversation (the Inbox's "needs you").
public struct OpenAsk: Codable, Hashable, Sendable, Identifiable {
    public var id: String
    public var peer: String
    public var remote: RemoteRef?
    public var peerName: String?
    /// The conversation's friendly name (#857).
    public var peerLabel: String?
    public var correlationId: String?
    public var excerpt: String
    public var createdAt: String
    public var questionKind: String?

    public var date: Date? { MeshEvent.parseDate(createdAt) }

    public init(
        id: String, peer: String, peerName: String?, correlationId: String?, excerpt: String, createdAt: String, questionKind: String?
    ) {
        self.id = id
        self.peer = peer
        self.peerName = peerName
        self.correlationId = correlationId
        self.excerpt = excerpt
        self.createdAt = createdAt
        self.questionKind = questionKind
    }
}

extension OpenAsk {
    /// This conversation's open asks that no loaded item shows: older than
    /// the pages read so far. The counts include them, so the screen must too.
    public static func unloaded(_ asks: [OpenAsk], peer: String, loaded: Set<String>) -> [OpenAsk] {
        asks.filter { $0.peer == peer && !loaded.contains($0.id) }.sorted { $0.createdAt < $1.createdAt }
    }
}

/// A page of a conversation: oldest first, `older` the cursor before it.
public struct ConversationPage: Sendable {
    public var attachmentProjection: AttachmentProjection?
    public var peer: String
    public var zoom: Zoom
    public var items: [ConversationItem]
    public var older: String?
    /// The cursor for the page after it (`after=`; direct and chatter only),
    /// or nil at the newest. A short page can still have one: page on until nil.
    public var newer: String?
    /// Every open ask to the human, all peers, whatever page was asked for.
    public var openAsks: [OpenAsk]

    public init(
        peer: String, zoom: Zoom, items: [ConversationItem], older: String?, newer: String? = nil, openAsks: [OpenAsk],
        attachmentProjection: AttachmentProjection? = nil
    ) {
        self.peer = peer
        self.zoom = zoom
        self.items = items
        self.older = older
        self.newer = newer
        self.openAsks = openAsks
        self.attachmentProjection = attachmentProjection
    }
}

/// A row of the Talking to picker. The first is always Every agent (`*`).
public struct ConversationSummary: Codable, Hashable, Sendable, Identifiable {
    public var peer: String
    /// Which agent `peer` names when it is home's `remote:` id.
    public var remote: RemoteRef?
    public var displayName: String
    /// The friendly name the daemon computes (#857).
    public var label: String?
    public var role: String?
    public var online: Bool?
    public var lastItemAt: String?
    public var unreadCount: Int
    public var openAsksCount: Int

    public var id: String { peer }
    public var isEveryAgent: Bool { peer == ConversationSummary.everyAgent }
    public static let everyAgent = "*"

    public init(
        peer: String, displayName: String, role: String? = nil, online: Bool? = nil, lastItemAt: String? = nil, unreadCount: Int,
        openAsksCount: Int
    ) {
        self.peer = peer
        self.displayName = displayName
        self.role = role
        self.online = online
        self.lastItemAt = lastItemAt
        self.unreadCount = unreadCount
        self.openAsksCount = openAsksCount
    }
}

/// Which page of a conversation to read.
public enum ConversationCursor: Sendable, Equatable {
    case newest
    case before(String)
    case after(String)
    case around(String)
}

/// The wire shapes, decoded leniently: one malformed item never blanks a page.
struct ConversationPageWire: Decodable {
    var attachmentProjection: AttachmentProjection?
    var peer: String
    var zoom: Zoom
    var items: Lossy<ConversationItem>
    var older: String?
    var newer: String?
    var openAsks: Lossy<OpenAsk>?

    var page: ConversationPage {
        ConversationPage(
            peer: peer, zoom: zoom, items: items.elements, older: older, newer: newer, openAsks: openAsks?.elements ?? [],
            attachmentProjection: attachmentProjection)
    }
}

struct ConversationsWire: Decodable {
    var conversations: Lossy<ConversationSummary>
    var capabilities: [String: Bool]?
}

/// The Talking to picker's rows, and what the daemon's front door can do.
public struct ConversationList: Sendable, Equatable {
    public var conversations: [ConversationSummary]
    /// `POST /conversation` takes `forward` (daemon #753). Absent from an
    /// older daemon, whose front door would send a forward's note as a plain
    /// message, so Forward stays hidden until the daemon says it can.
    public var canForward: Bool
    /// The human's own items carry `state` (open, answered, ...).
    public var hasOutboundState: Bool
    /// The human's sends are mail (daemon `mail`): they read sent, then read,
    /// and an empty answer closes a question without words.
    public var hasMail: Bool

    public init(conversations: [ConversationSummary], canForward: Bool = false, hasOutboundState: Bool = false, hasMail: Bool = false) {
        self.conversations = conversations
        self.canForward = canForward
        self.hasOutboundState = hasOutboundState
        self.hasMail = hasMail
    }
}

/// The daemon has no conversations projection yet (before gateway step 1): its
/// router answers a plain-text 404, not an error about a peer or an item.
public struct ConversationUnsupported: LocalizedError, Hashable, Sendable {
    public init() {}
    public var errorDescription: String? { "Needs a laptop update" }
}

/// A message for `POST /conversation`, the human's front door: Send, Reply
/// (`inReplyTo`) or Forward (`forward`, with `text` as the note). `to` is the
/// agent, or nil in the every agent view (the orchestrator). Reuse
/// `idempotencyKey` on a retry: the daemon returns the first result.
public struct ConversationPost: Sendable, Equatable {
    public var text: String
    public var to: String?
    public var inReplyTo: String?
    /// An item (inb- or msg-) to pass to `to`.
    public var forward: String?
    public var idempotencyKey: String
    public var attachments: [AttachmentRef]

    public init(
        text: String, to: String?, inReplyTo: String? = nil, forward: String? = nil, idempotencyKey: String,
        attachments: [AttachmentRef] = []
    ) {
        self.text = text
        self.to = to
        self.inReplyTo = inReplyTo
        self.forward = forward
        self.idempotencyKey = idempotencyKey
        self.attachments = attachments
    }
}

/// What `POST /conversation` did with a message: answered an open ask, sent a
/// tracked ask (daemon #753), or forwarded an item. A repeat of the same key
/// sends nothing again.
public struct ConversationSent: Codable, Hashable, Sendable {
    /// The ask's item when it answered or forwarded one, else your new inb- item.
    public var id: String?
    public var peer: String?
    /// `acked` or `answered` when the message answered an open ask.
    public var answered: String?
    /// How a forward went: `delegated` (an open ask you held moved, and you
    /// get a copy of its answer) or `sent` (a new send quoting the item).
    public var forwarded: String?
    /// A forward to another machine copies an open ask you hold, and the ask
    /// stays yours: its correlation id.
    public var keptAsk: String?
    public var correlationId: String?
    public var duplicate: Bool?
    /// Accepted with a caveat (daemon #1415): delivery to another machine is
    /// uncertain, because the agent's connection ended before it confirmed.
    /// It is never sent again, and the human must not resend or forward it.
    public var warning: String?

    public init(
        id: String? = nil, peer: String? = nil, answered: String? = nil, forwarded: String? = nil, keptAsk: String? = nil,
        correlationId: String? = nil, duplicate: Bool? = nil, warning: String? = nil
    ) {
        self.id = id
        self.peer = peer
        self.answered = answered
        self.forwarded = forwarded
        self.keptAsk = keptAsk
        self.correlationId = correlationId
        self.duplicate = duplicate
        self.warning = warning
    }
}

extension [ConversationItem] {
    /// Questions and approvals waiting on the human, oldest first.
    public var openAsks: [ConversationItem] { filter(\.isOpenAsk) }

    /// The open pill's next stop: the oldest open ask after the one it last
    /// went to, else the oldest again.
    public func nextOpenAsk(after id: String?) -> ConversationItem? {
        let open = openAsks
        guard let id, let index = open.firstIndex(where: { $0.id == id }), index + 1 < open.count else { return open.first }
        return open[index + 1]
    }
}
