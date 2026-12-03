import Foundation

/// Monogram letters for an agent's name. The friendly name itself comes from
/// the daemon (`label`, #857), so every surface shows the same one.
public enum PeerName {
    /// Up to two letters for a monogram: the first word's initial and the
    /// second word's first character ("Repowire 3" is "R3").
    public static func initials(_ name: String) -> String {
        let words = name.split(whereSeparator: { $0 == " " || $0 == "-" || $0 == "_" })
        return words.prefix(2).compactMap(\.first).map { String($0).uppercased() }.joined()
    }
}
