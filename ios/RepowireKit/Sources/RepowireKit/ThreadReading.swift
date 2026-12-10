import Foundation

/// How many of a thread's newest rows are drawn whole (ThreadStack): some
/// screens of them at any text size, so the seam is out of view while the
/// reader is near the end.
public enum ThreadTail {
    public static let drawn = 30
}

/// What the reader opened in a thread: a prompt read in full, a run's
/// earlier calls unfolded, a subagent's work shown or hidden. Kept by row
/// id and the part of the row, so it outlives the row's view: the thread
/// rebuilds a row as it leaves the newest rows (ThreadStack, #1007), and
/// SwiftUI may for reasons of its own. Plain values, and only for the rows
/// still loaded.
public struct ThreadReading: Equatable, Sendable {
    private struct Key: Hashable, Sendable {
        let row: String
        let part: String
    }

    private var choices: [Key: Bool] = [:]

    public init() {}

    /// The reader's choice for a part of a row; nil until they make one.
    public subscript(row row: String, part part: String) -> Bool? {
        get { choices[Key(row: row, part: part)] }
        set { choices[Key(row: row, part: part)] = newValue }
    }

    /// Forgets the rows no longer loaded, so it holds no more than the thread.
    public mutating func keep(rows: some Sequence<String>) {
        let rows = Set(rows)
        choices = choices.filter { rows.contains($0.key.row) }
    }
}
