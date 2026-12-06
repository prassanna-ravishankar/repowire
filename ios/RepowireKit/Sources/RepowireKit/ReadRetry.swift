import Foundation

/// When to read again after a read failed while the event stream stayed up.
/// The stream never dropped, so no reconnect resyncs: without a retry a count
/// stays wrong until the next event. Retries back off from 2 s, doubling to
/// 30 s, until one read lands; a foreground or the network coming back tries
/// at once. Nothing is scheduled while reads succeed: this never polls.
public struct ReadRetry: Equatable, Sendable {
    public static let first: Double = 2
    public static let ceiling: Double = 30

    /// Failed reads since the last one that landed.
    public private(set) var failures = 0

    public init() {}

    /// Whether a retry is owed.
    public var pending: Bool { failures > 0 }

    /// A read failed: the wait before the next try.
    public mutating func failed() -> Double {
        failures += 1
        return min(Self.ceiling, Self.first * pow(2, Double(failures - 1)))
    }

    /// A read landed: nothing more is owed.
    public mutating func landed() { failures = 0 }
}
