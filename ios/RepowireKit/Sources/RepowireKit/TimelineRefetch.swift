import Foundation

/// When to read an agent's timeline again on its chat events, as the web's
/// `useTimeline` does: per agent, on the trailing edge, the first read about
/// 300 ms after an event and reads at least a second apart. A read already
/// waiting is never pushed back (a plain debounce reads nothing during a
/// burst of parallel tool calls), and a read always follows the last event,
/// so the tree ends on the turn's final state.
public struct TimelineRefetch: Equatable, Sendable {
    public static let delay: TimeInterval = 0.3
    public static let gap: TimeInterval = 1

    /// When the last read started.
    public private(set) var lastRead: Date?
    /// A read is waiting to start.
    public private(set) var pending = false

    public init() {}

    /// A chat event arrived: the wait before a read, or nil when one is
    /// already waiting (it starts after this event, so it covers it).
    public mutating func event(at now: Date) -> TimeInterval? {
        guard !pending else { return nil }
        pending = true
        let sinceLast = lastRead.map { Self.gap - now.timeIntervalSince($0) } ?? 0
        return max(Self.delay, sinceLast)
    }

    /// A read starts (a waited one, or one at once: open, pull to refresh).
    public mutating func read(at now: Date) {
        pending = false
        lastRead = now
    }
}
