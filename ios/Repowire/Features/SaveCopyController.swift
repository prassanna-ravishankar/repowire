import Foundation
import Observation
import RepowireKit

/// One request owns both its immutable source fence and its protected lease.
/// UI disappearance requests cancellation; it never substitutes for OS teardown.
@MainActor @Observable
final class SaveCopyController {
    nonisolated struct Export: Identifiable, Sendable {
        let request: SaveCopyLifecycle.Request
        let lease: SaveCopyFileLeases.Lease
        var id: UUID { request.id }
    }

    private(set) var lifecycle = SaveCopyLifecycle()
    private(set) var row: AttachmentEvidenceRow?
    private(set) var export: Export?
    private(set) var message: String?
    private(set) var cleanupFailed = false
    private var requestFailureMessage: String?
    private var currentKey: (@MainActor () -> SaveCopyKey?)?
    private var operation: Task<Preparation, Never>?
    private(set) var releaseTask: Task<Void, Never>?
    private var leases: SaveCopyFileLeases?
    private var lease: SaveCopyFileLeases.Lease?
    private let root: URL
    private let makeLeases: @Sendable (URL) async throws -> SaveCopyFileLeases

    init(
        root: URL = FileManager.default.temporaryDirectory.appendingPathComponent("Repowire-SaveCopy", isDirectory: true),
        makeLeases: @escaping @Sendable (URL) async throws -> SaveCopyFileLeases = { root in
            try await Task.detached(priority: .utility) { try SaveCopyFileLeases(root: root) }.value
        }
    ) {
        self.root = root
        self.makeLeases = makeLeases
    }

    var busy: Bool { lifecycle.request != nil }
    var withdrawing: Bool { lifecycle.outcome != nil }

    private enum Preparation: Sendable {
        case ready(SaveCopyFileLeases.Lease)
        case failed(String?, SaveCopyFileLeases.Lease?)
    }

    @discardableResult
    func start(
        row: AttachmentEvidenceRow, currentKey: @escaping @MainActor () -> SaveCopyKey?,
        download: @escaping @MainActor (SaveCopyKey, @MainActor () -> SaveCopyKey?) async throws -> BoundAttachmentFile
    ) -> Task<Void, Never>? {
        guard !busy else { return nil }
        guard let key = currentKey(), let request = lifecycle.begin(key: key, current: currentKey()) else {
            message = "This source or connection changed. Open Files again."
            return nil
        }
        self.row = row
        self.currentKey = currentKey
        message = nil
        requestFailureMessage = nil
        cleanupFailed = false
        let task = Task { await prepare(request, download: download) }
        operation = task
        // didJoinOperation is emitted only after the actual network/disk task has
        // returned, including a late writer's cleanup or retained failure lease.
        return Task {
            let result = await task.value
            guard lifecycle.request == request else { return }
            operation = nil
            if currentKey() != request.key { lifecycle.terminate(request, outcome: .invalidated) }
            switch result {
            case .ready(let prepared):
                lease = prepared
                if lifecycle.preparedLease(request, current: currentKey()) {
                    export = Export(request: request, lease: prepared)
                }
            case .failed(let text, let retained):
                lease = retained
                if lifecycle.outcome == nil {
                    message = text
                    requestFailureMessage = text
                    lifecycle.terminate(request, outcome: text == nil ? .cancelled : .failed)
                }
            }
            lifecycle.didJoinOperation(request)
            releaseIfReady(request)
        }
    }

    private func prepare(
        _ request: SaveCopyLifecycle.Request,
        download: @MainActor (SaveCopyKey, @MainActor () -> SaveCopyKey?) async throws -> BoundAttachmentFile
    ) async -> Preparation {
        do {
            let file = try await download(request.key, { self.currentKey?() })
            try Task.checkCancellation()
            guard lifecycle.receivedVerifiedBytes(request, current: currentKey?()) else {
                throw SaveCopyReadError.scopeChanged
            }
            let store: SaveCopyFileLeases
            if let leases {
                store = leases
            } else {
                // The default factory performs root initialization off MainActor.
                store = try await makeLeases(root)
                leases = store
            }
            try Task.checkCancellation()
            guard lifecycle.request == request, lifecycle.outcome == nil, currentKey?() == request.key else {
                throw SaveCopyReadError.scopeChanged
            }
            try await store.removeExpired()
            try Task.checkCancellation()
            guard currentKey?() == request.key else { throw SaveCopyReadError.scopeChanged }
            let prepared = try await store.prepare(file, requestID: request.id)
            // Even cancellation after a successful writer must return its
            // capability to the joined consumer so only that lease is released.
            return .ready(prepared)
        } catch SaveCopyFileLeases.Failure.cleanupRequired(let retained) {
            return .failed("Couldn’t prepare this copy. Try again.", retained)
        } catch is CancellationError {
            return .failed(nil, nil)
        } catch {
            let text: String
            if let known = error as? SaveCopyReadError {
                text = known.localizedDescription
            } else if let known = error as? BoundAttachmentError {
                text = known.localizedDescription
            } else {
                text = "Couldn’t prepare this copy. Try again."
            }
            return .failed(text, nil)
        }
    }

    func sourceChanged() {
        guard let request = lifecycle.request, currentKey?() != request.key else { return }
        lifecycle.terminate(request, outcome: .invalidated)
        operation?.cancel()
        releaseIfReady(request)
    }

    func cancel() {
        guard let request = lifecycle.request else { return }
        lifecycle.terminate(request, outcome: .cancelled)
        operation?.cancel()
        releaseIfReady(request)
    }

    func willHandoff(_ request: SaveCopyLifecycle.Request) -> Bool {
        guard lifecycle.request == request else { return false }
        return lifecycle.handedToExporter(request, current: currentKey?())
    }

    func exporterEvent(_ event: SaveCopyExportEvent, request: SaveCopyLifecycle.Request) {
        // Deferred events may arrive after account/source replacement and in
        // either order. Only this exact request may change its lifecycle.
        guard lifecycle.request == request else { return }
        if currentKey?() != request.key {
            lifecycle.terminate(request, outcome: .invalidated)
            operation?.cancel()
        }
        switch event {
        case .rejectedBeforeHandoff:
            if lifecycle.outcome == nil {
                lifecycle.terminate(request, outcome: currentKey?() == request.key ? .cancelled : .invalidated)
            }
            if !lifecycle.exporterPresented { export = nil }
        case .outcome(let result):
            lifecycle.terminate(request, outcome: result)
        case .dismissed:
            lifecycle.didDismissExporter(request)
            export = nil
        }
        releaseIfReady(request)
    }

    func retryCleanup() {
        guard cleanupFailed, lifecycle.phase == .releasing, let request = lifecycle.request else { return }
        cleanupFailed = false
        releaseOwnedLease(request)
    }

    private func releaseIfReady(_ request: SaveCopyLifecycle.Request) {
        guard lifecycle.claimRelease(request) else { return }
        releaseOwnedLease(request)
    }

    private func releaseOwnedLease(_ request: SaveCopyLifecycle.Request) {
        guard releaseTask == nil, lifecycle.request == request else { return }
        let ownedLease = lease
        let store = leases
        releaseTask = Task {
            do {
                if let ownedLease {
                    guard let store else { throw SaveCopyFileLeases.Failure.filesystem }
                    try await store.release(ownedLease)
                }
                guard lifecycle.request == request else { return }
                guard let result = lifecycle.completedRelease(request, current: currentKey?()) else {
                    cleanupFailed = true
                    message = "Couldn’t finish this save. Retry cleanup."
                    releaseTask = nil
                    return
                }
                export = nil
                lease = nil
                row = nil
                currentKey = nil
                cleanupFailed = false
                switch result {
                case .saved: message = "Copy saved."
                case .invalidated: message = "The source or connection changed. Open Files again."
                case .cancelled: message = nil
                case .failed: message = requestFailureMessage ?? "Couldn’t save this copy. Try again."
                }
                requestFailureMessage = nil
            } catch {
                // Keep both the live capability and releasing state. Neither a
                // failed cleanup nor UI teardown can publish a false Saved.
                cleanupFailed = true
                message = "Couldn’t remove the temporary copy. Retry cleanup."
            }
            releaseTask = nil
        }
    }
}
