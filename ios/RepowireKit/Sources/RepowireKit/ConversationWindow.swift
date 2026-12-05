import Foundation

/// Captured authenticated connection and view identity. Cursor ownership is in Request.
public struct ConversationReadScope: Hashable, Sendable {
    public let connection: UInt64
    public let peer: String
    public let zoom: String
    public let types: [String]
    public init(connection: UInt64, peer: String, zoom: String, types: [String]) {
        self.connection = connection
        self.peer = peer
        self.zoom = zoom
        self.types = types.sorted()
    }
    public var evidenceKey: String { "\(connection)|\(peer)|\(zoom)|\(types)" }
}

/// The actual accepted window used by ConversationFeed. Pagination is serialized;
/// a replacement invalidates every older request without dropping a valid opposite page.
public struct ConversationWindow: Sendable {
    public enum Direction: Equatable, Sendable {
        case replace
        case older(String)
        case newer(String)
    }
    public struct Request: Equatable, Sendable {
        public let scope: ConversationReadScope
        public let direction: Direction
        fileprivate let generation: UInt64
    }
    public private(set) var scope: ConversationReadScope?
    public private(set) var items: [ConversationItem] = []
    public private(set) var projection: AttachmentProjection?
    public private(set) var older: String?
    public private(set) var newer: String?
    public private(set) var active: Request?
    private var generation: UInt64 = 0

    public init() {}

    public mutating func begin(scope: ConversationReadScope, direction: Direction) -> Request? {
        if direction != .replace {
            guard active == nil, self.scope == scope else { return nil }
            switch direction {
            case .older(let cursor): guard older == cursor else { return nil }
            case .newer(let cursor): guard newer == cursor else { return nil }
            case .replace: break
            }
        }
        if self.scope != scope {
            items = []
            projection = nil
            older = nil
            newer = nil
        }
        self.scope = scope
        generation &+= 1
        let request = Request(scope: scope, direction: direction, generation: generation)
        active = request
        return request
    }

    public func owns(_ request: Request, current: ConversationReadScope) -> Bool {
        active == request && scope == request.scope && current == request.scope
    }

    @discardableResult
    public mutating func receive(_ page: ConversationPage, for request: Request, current: ConversationReadScope) -> Bool {
        guard owns(request, current: current), page.peer == request.scope.peer, page.zoom.rawValue == request.scope.zoom else {
            return false
        }
        // Unknown capability cannot smuggle references from an unsupported page.
        var incoming = page.items
        if page.attachmentProjection?.isSupported != true {
            for index in incoming.indices { incoming[index].attachmentEvidence = nil }
        }
        switch request.direction {
        case .replace:
            items = incoming
            projection = page.attachmentProjection
            older = page.older
            newer = page.newer
        case .older:
            let known = Set(items.map(\.id))
            items = incoming.filter { !known.contains($0.id) } + items
            older = page.older
            projection = AttachmentProjection.mergingLoaded(projection, page.attachmentProjection)
        case .newer:
            let known = Set(items.map(\.id))
            items += incoming.filter { !known.contains($0.id) }
            newer = page.newer
            projection = AttachmentProjection.mergingLoaded(projection, page.attachmentProjection)
        }
        active = nil
        return true
    }

    @discardableResult
    public mutating func finish(_ request: Request, current: ConversationReadScope) -> Bool {
        guard owns(request, current: current) else { return false }
        active = nil
        return true
    }

    public func containsSource(_ row: AttachmentEvidenceRow, current: ConversationReadScope) -> Bool {
        guard scope == current, row.id.scope == current.evidenceKey else { return false }
        return items.contains { item in
            item.id == row.id.item && item.source == row.id.source && item.peer == row.id.peer && item.remote?.machine == row.id.machine
                && item.attachmentEvidence?.references.contains(row.reference) == true
        }
    }
}
