import Foundation

/// One independently read job-detail resource. A report failure must not erase
/// status, and a successful empty history page is different from a missing read.
public struct JobDetailRead<Value: Sendable>: Sendable {
    public struct Request: Equatable, Sendable {
        fileprivate let key: String
        fileprivate let generation: Int
    }

    public private(set) var key: String?
    public private(set) var value: Value?
    public private(set) var failure: JobDetailFailure?
    public private(set) var loading = false
    private var generation = 0

    public init() {}

    /// Invalidate an older task while keeping its last-read data for display.
    public mutating func cancelRead() {
        generation += 1
        loading = false
    }

    public mutating func clear() {
        generation += 1
        key = nil
        value = nil
        failure = nil
        loading = false
    }

    public mutating func begin(key: String) -> Request {
        if self.key != key { value = nil }
        self.key = key
        failure = nil
        loading = true
        generation += 1
        return Request(key: key, generation: generation)
    }

    public func isCurrent(_ request: Request) -> Bool {
        request.key == key && request.generation == generation
    }

    public mutating func receive(_ value: Value, for request: Request) {
        guard isCurrent(request) else { return }
        self.value = value
        failure = nil
        loading = false
    }

    public mutating func fail(_ error: Error, for request: Request) {
        guard isCurrent(request) else { return }
        loading = false
        if error is CancellationError { return }
        if case MeshError.server(status: 404, message: _) = error {
            value = nil
            failure = .missing
        } else {
            // A network/machine failure does not mean this record was removed.
            failure = .unavailable(error.localizedDescription)
        }
    }
}

public enum JobDetailFailure: Equatable, Sendable {
    case missing
    case unavailable(String)
}
