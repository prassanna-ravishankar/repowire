/// Producer events are request-fenced by the consumer; delivery order may vary.
public enum SaveCopyExportEvent: Sendable {
    case rejectedBeforeHandoff
    case outcome(SaveCopyLifecycle.Outcome)
    case dismissed
}

/// UIKit observations are supplied by the exporter host. Absence before an
/// observed presentation is never evidence that an OS-owned lease is released.
public struct SaveCopyPresentation: Sendable {
    public private(set) var attachmentObserved = false
    public private(set) var dismissalRequested = false
    public private(set) var dismissalStarted = false
    public private(set) var dismissalReported = false

    public init() {}

    public mutating func observeAttachment() { attachmentObserved = true }

    @discardableResult
    public mutating func requestDismissal() -> Bool {
        guard !dismissalRequested else { return false }
        dismissalRequested = true
        return true
    }

    public mutating func beginDismissal() -> Bool {
        guard attachmentObserved, dismissalRequested, !dismissalStarted, !dismissalReported else { return false }
        dismissalStarted = true
        return true
    }

    public mutating func reportIfGone(hasPresenter: Bool, hasWindow: Bool) -> Bool {
        guard attachmentObserved, dismissalRequested, !dismissalReported, !hasPresenter, !hasWindow else { return false }
        dismissalReported = true
        return true
    }
}
