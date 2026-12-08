import Foundation

/// The human's "Allow <Tool> for this session" (`GET /peers/{id}/approval-grants`):
/// that agent's session runs that tool without asking until the session
/// ends, the daemon restarts, or it is revoked.
public struct ApprovalGrant: Decodable, Hashable, Sendable, Identifiable {
    public var id: String
    public var peerId: String
    public var sessionId: String
    public var tool: String
    public var grantedAt: String
    public var grantedVia: String?

    public init(id: String, peerId: String, sessionId: String, tool: String, grantedAt: String, grantedVia: String? = nil) {
        self.id = id
        self.peerId = peerId
        self.sessionId = sessionId
        self.tool = tool
        self.grantedAt = grantedAt
        self.grantedVia = grantedVia
    }

    public var grantedDate: Date? { ISO8601DateFormatter().date(from: grantedAt) }
}

struct ApprovalGrantsWire: Decodable {
    var grants: [ApprovalGrant]
}
