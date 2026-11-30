import Foundation

/// The name a person reads for an agent. Display names are made for routing
/// (`orchestrator-claude-code`, `repowire-feat-mobile-5c`); on a phone the
/// coordinating agent is "Orchestrator" and the rest drop their runtime suffix
/// and hyphens. A friendly name two agents would share is not used for
/// either (`PeerName.friendly(for:)`), so a name never points at the wrong agent.
public enum PeerName {
    /// Runtime suffixes the mesh appends to a display name.
    static let runtimeSuffixes = ["-claude-code", "-claude", "-codex", "-opencode", "-pi"]

    /// One agent's friendly name, ignoring the rest of the roster.
    public static func friendly(label: String, isOrchestrator: Bool) -> String {
        if isOrchestrator { return "Orchestrator" }
        var base = label
        if let suffix = runtimeSuffixes.first(where: { base.lowercased().hasSuffix($0) && base.count > $0.count }) {
            base = String(base.dropLast(suffix.count))
        }
        let words = base.split(whereSeparator: { $0 == "-" || $0 == "_" || $0 == " " })
        guard let first = words.first else { return label }
        let text = words.joined(separator: " ")
        return first.first.map { String($0).uppercased() + text.dropFirst() } ?? text
    }

    /// Friendly names for a roster, by peer id. A friendly name two peers
    /// would share falls back to each one's own label.
    public static func friendly(for peers: [Peer]) -> [String: String] {
        let named = peers.map { ($0.peerId, $0.label, friendly(label: $0.label, isOrchestrator: $0.isOrchestrator)) }
        let counts = Dictionary(named.map { ($0.2.lowercased(), 1) }, uniquingKeysWith: +)
        return Dictionary(
            named.map { id, label, name in (id, counts[name.lowercased(), default: 0] > 1 ? label : name) }, uniquingKeysWith: { a, _ in a }
        )
    }

    /// Up to two letters for a monogram: the first word's initial and the
    /// second word's first character ("Repowire 3" is "R3").
    public static func initials(_ name: String) -> String {
        let words = name.split(whereSeparator: { $0 == " " || $0 == "-" || $0 == "_" })
        return words.prefix(2).compactMap(\.first).map { String($0).uppercased() }.joined()
    }
}
