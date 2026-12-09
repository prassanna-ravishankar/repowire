import Foundation

/// A runtime as a person reads it: the daemon's id (`claude-code`) as its
/// product's name ("Claude Code"). One map for every screen that names one;
/// an id it does not know shows as the daemon sent it.
public enum Runtime {
    static let names = ["claude-code": "Claude Code", "codex": "Codex", "opencode": "OpenCode", "pi": "Pi", "antigravity": "Antigravity"]

    public static func name(_ id: String) -> String { names[id] ?? id }
}

extension Peer {
    /// The runtime it runs on, by name; nil when the daemon names none.
    public var runtimeName: String? { backend.map(Runtime.name) }
}
