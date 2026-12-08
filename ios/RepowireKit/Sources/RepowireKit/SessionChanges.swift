import Foundation

/// The lines an agent's edit tools changed in its current session
/// (`GET /peers/changes`), its subagents' included. Not git: an edit later
/// undone counts both ways, a shell command's change doesn't count.
public struct SessionChanges: Decodable, Hashable, Sendable {
    public var sessionId: String
    public var added: Int
    public var removed: Int
    public var files: Int

    public init(sessionId: String, added: Int, removed: Int, files: Int) {
        self.sessionId = sessionId
        self.added = added
        self.removed = removed
        self.files = files
    }

    /// Nothing to show: no edits yet.
    public var isEmpty: Bool { added == 0 && removed == 0 }

    enum CodingKeys: String, CodingKey {
        case sessionId = "session_id"
        case added, removed, files
    }
}

/// Keyed by peer id, which a snake-case key strategy would rewrite: read
/// with a plain decoder and the explicit keys above.
struct SessionChangesWire: Decodable {
    var changes: [String: SessionChanges]

    static let decoder = JSONDecoder()
}
