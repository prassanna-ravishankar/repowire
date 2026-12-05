import Foundation

/// Fencing evidence only, never download authorization or producer-origin proof.
/// The caller supplies its authenticated current read-target identity.
public struct SaveCopyKey: Hashable, Sendable {
    public let connectionGeneration: UInt64
    public let readTarget: String
    public let source: AttachmentEvidenceRow.ID
    public let reference: AttachmentEvidenceReference

    public init(connectionGeneration: UInt64, readTarget: String, row: AttachmentEvidenceRow) {
        self.connectionGeneration = connectionGeneration
        self.readTarget = readTarget
        source = row.id
        reference = row.reference
    }

    public var hasCandidateBinding: Bool {
        !readTarget.isEmpty && reference.localOpenBinding?.matches(reference.attachmentId) == true
    }
}

/// Filesystem/transport/UI owners supply actual joined-operation and exporter
/// dismissal events before claiming one terminal release.
public struct SaveCopyLifecycle: Sendable {
    public enum Phase: Equatable, Sendable { case idle, downloading, preparing, ready, presenting, withdrawing, releasing }
    public enum Outcome: Equatable, Sendable { case saved, cancelled, failed, invalidated }
    public struct Request: Hashable, Sendable {
        public let id: UUID
        public let key: SaveCopyKey
    }

    public private(set) var phase = Phase.idle
    public private(set) var request: Request?
    public private(set) var outcome: Outcome?
    public private(set) var operationJoined = false
    public private(set) var exporterPresented = false
    public private(set) var exporterDismissed = false
    private var releaseClaimed = false

    public init() {}

    public var wantsPresentation: Bool {
        (phase == .ready || phase == .presenting) && outcome == nil && !exporterDismissed
    }

    public mutating func begin(key: SaveCopyKey, current: SaveCopyKey?) -> Request? {
        guard phase == .idle, request == nil, current == key, key.hasCandidateBinding else { return nil }
        let started = Request(id: UUID(), key: key)
        request = started
        phase = .downloading
        return started
    }

    public mutating func receivedVerifiedBytes(_ candidate: Request, current: SaveCopyKey?) -> Bool {
        guard request == candidate, phase == .downloading, outcome == nil else { return false }
        guard current == candidate.key else {
            terminate(candidate, outcome: .invalidated)
            return false
        }
        phase = .preparing
        return true
    }

    public mutating func preparedLease(_ candidate: Request, current: SaveCopyKey?) -> Bool {
        guard request == candidate, phase == .preparing, outcome == nil else { return false }
        guard current == candidate.key else {
            terminate(candidate, outcome: .invalidated)
            return false
        }
        phase = .ready
        return true
    }

    /// Called atomically on the UI owner immediately before giving the lease
    /// URL to the OS exporter. A ready but never handed-off lease is not live.
    public mutating func handedToExporter(_ candidate: Request, current: SaveCopyKey?) -> Bool {
        guard request == candidate, phase == .ready, outcome == nil else { return false }
        guard current == candidate.key else {
            terminate(candidate, outcome: .invalidated)
            return false
        }
        exporterPresented = true
        phase = .presenting
        return true
    }

    /// Invalidation wins over pending success. Other duplicate delegate outcomes
    /// cannot overwrite the first terminal decision.
    @discardableResult
    public mutating func terminate(_ candidate: Request, outcome result: Outcome) -> Bool {
        guard request == candidate, !releaseClaimed else { return false }
        guard result != .saved || exporterPresented else { return false }
        guard outcome == nil || (result == .invalidated && outcome != .invalidated) else { return false }
        outcome = result
        phase = .withdrawing
        return true
    }

    @discardableResult
    public mutating func didJoinOperation(_ candidate: Request) -> Bool {
        guard request == candidate, !operationJoined else { return false }
        operationJoined = true
        return true
    }

    /// Dismissal fences lifetime; it does not infer success or cancellation.
    @discardableResult
    public mutating func didDismissExporter(_ candidate: Request) -> Bool {
        guard request == candidate, exporterPresented, !exporterDismissed else { return false }
        exporterDismissed = true
        phase = .withdrawing
        return true
    }

    public mutating func claimRelease(_ candidate: Request) -> Bool {
        guard request == candidate, outcome != nil, operationJoined,
            !exporterPresented || exporterDismissed, !releaseClaimed
        else { return false }
        releaseClaimed = true
        phase = .releasing
        return true
    }

    /// Call after releasing the owned lease. A late account change suppresses
    /// Saved without claiming that any OS-owned copy was revoked.
    public mutating func completedRelease(_ candidate: Request, current: SaveCopyKey?) -> Outcome? {
        guard request == candidate, releaseClaimed, let outcome else { return nil }
        let result = outcome == .saved && current != candidate.key ? Outcome.invalidated : outcome
        self = Self()
        return result
    }
}
