import Foundation

/// A page of an agent's timeline (`GET /peers/{peer}/timeline`), oldest
/// first: its turns from history and live events, and the tool calls of a
/// turn still running. `nextBefore` is the cursor of the next older page, nil
/// at the start (and from a daemon before #986, which does not page).
public struct TimelinePage: Decodable, Sendable {
    public var items: [RecallItem]?
    public var nextBefore: String?

    public init(items: [RecallItem], nextBefore: String?) {
        self.items = items
        self.nextBefore = nextBefore
    }
}

/// What the agent screen has loaded of a timeline, as the web's `useTimeline`
/// keeps it. A re-read asks for as many items as are loaded (up to the
/// daemon's 500), so older pages stay while new work arrives; when new work
/// still pushes the read's window past the start of what is loaded, the rows
/// before it stay, and so does their cursor.
public struct TimelineWindow: Equatable, Sendable {
    /// Items per older page, and the least a re-read asks for.
    public static let page = 100
    /// The daemon's `limit` ceiling.
    public static let most = 500

    public private(set) var items: [RecallItem] = []
    /// The cursor of the next older page, nil when nothing older is left.
    public private(set) var older: String?
    private var depth = Self.page

    public init() {}

    /// The `limit` for a re-read of the newest work.
    public var readLimit: Int { min(max(depth, Self.page), Self.most) }

    /// A re-read of the newest work landed.
    public mutating func reread(_ page: TimelinePage) {
        var fresh = page.items ?? []
        var cursor = page.nextBefore
        if cursor != nil, let first = fresh.first, let at = items.firstIndex(where: { $0.id == first.id }), at > 0 {
            fresh = Array(items[..<at]) + fresh
            cursor = older
        }
        items = fresh
        older = cursor
        depth = max(depth, items.count)
    }

    /// An older page landed: it goes above what is loaded.
    public mutating func prepend(_ page: TimelinePage) {
        let seen = Set(items.map(\.id))
        items = (page.items ?? []).filter { !seen.contains($0.id) } + items
        older = page.nextBefore
        depth = items.count
    }
}

extension RecallItem {
    /// The item as a turn, for views that draw turns.
    public var turn: TranscriptTurn {
        var turn = TranscriptTurn(
            role: role ?? "assistant", text: text, timestamp: timestamp ?? "", sessionId: sessionId ?? "", turnId: turnId ?? id,
            toolCalls: toolCalls)
        turn.provenance = provenance
        return turn
    }
}
