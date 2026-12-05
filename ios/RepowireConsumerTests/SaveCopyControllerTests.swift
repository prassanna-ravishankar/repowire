import Foundation
import Synchronization
import Testing

@testable import RepowireKit
@testable import SaveCopyConsumer

@MainActor
struct SaveCopyControllerTests {
    private func row() throws -> AttachmentEvidenceRow {
        let json = """
            {"peer":"p","zoom":"direct","attachment_projection":{"version":1,"scope":"loaded_direct_items","status":"complete"},
             "items":[{"id":"source","source":"inbox","kind":"message","type":"message","peer":"p",
             "from":{"name":"sender"},"excerpt":"saved source","created_at":"",
             "attachment_evidence":{"status":"complete","references":[{"slot":0,
             "attachment_id":"22222222-2222-4222-8222-222222222222","filename":"report.txt","size":2,"metadata_limited":false,
             "local_open_binding":{"version":1,"store_id":"11111111-1111-4111-8111-111111111111",
             "instance_id":"22222222-2222-4222-8222-222222222222"}}]}}]}
            """
        let page = try RelayAPI.decoder.decode(ConversationPageWire.self, from: Data(json.utf8)).page
        return try #require(AttachmentEvidenceIndex(scope: "window", projection: page.attachmentProjection, items: page.items).rows.first)
    }

    private func root() -> URL {
        FileManager.default.temporaryDirectory.appendingPathComponent("SaveCopyConsumerTests-\(UUID().uuidString)", isDirectory: true)
    }
    private var file: BoundAttachmentFile { BoundAttachmentFile(data: Data("ok".utf8), filename: "report.txt") }

    @Test func saveRequiresActualTeardownAndDeletesOnlyOwnedSourceOnce() async throws {
        let root = root()
        defer { try? FileManager.default.removeItem(at: root) }
        let controller = SaveCopyController(root: root)
        let row = try row()
        let key = SaveCopyKey(connectionGeneration: 1, readTarget: "home", row: row)
        let started = controller.start(row: row, currentKey: { key }, download: { _, _ in file })
        let joined = try #require(started)
        await joined.value
        let export = try #require(controller.export)
        #expect(try Data(contentsOf: export.lease.fileURL) == file.data)
        #expect(controller.willHandoff(export.request))
        controller.exporterEvent(.outcome(.saved), request: export.request)
        #expect(controller.busy)
        #expect(FileManager.default.fileExists(atPath: export.lease.fileURL.path))
        #expect(controller.message != "Copy saved.")
        controller.exporterEvent(.dismissed, request: export.request)
        await controller.releaseTask?.value
        #expect(!controller.busy)
        #expect(!FileManager.default.fileExists(atPath: export.lease.fileURL.path))
        #expect(controller.message == "Copy saved.")
        controller.exporterEvent(.outcome(.saved), request: export.request)
        #expect(controller.message == "Copy saved.")
    }

    @Test(arguments: [false, true])
    func dismissalAndSavedCallbacksCanArriveInEitherOrder(_ dismissalFirst: Bool) async throws {
        let root = root()
        defer { try? FileManager.default.removeItem(at: root) }
        let controller = SaveCopyController(root: root)
        let row = try row()
        let key = SaveCopyKey(connectionGeneration: 1, readTarget: "home", row: row)
        let started = controller.start(row: row, currentKey: { key }, download: { _, _ in file })
        let joined = try #require(started)
        await joined.value
        let export = try #require(controller.export)
        #expect(controller.willHandoff(export.request))
        if dismissalFirst { controller.exporterEvent(.dismissed, request: export.request) }
        controller.exporterEvent(.outcome(.saved), request: export.request)
        if !dismissalFirst { controller.exporterEvent(.dismissed, request: export.request) }
        await controller.releaseTask?.value
        #expect(controller.message == "Copy saved.")
        #expect(!controller.busy)
    }

    @Test func cancelBeforePresentationIsNotReclassifiedAsSourceReplacement() async throws {
        let root = root()
        defer { try? FileManager.default.removeItem(at: root) }
        let controller = SaveCopyController(root: root)
        let row = try row()
        let key = SaveCopyKey(connectionGeneration: 1, readTarget: "home", row: row)
        let started = controller.start(row: row, currentKey: { key }, download: { _, _ in file })
        let joined = try #require(started)
        await joined.value
        let export = try #require(controller.export)
        controller.cancel()
        controller.exporterEvent(.rejectedBeforeHandoff, request: export.request)
        await controller.releaseTask?.value
        #expect(!controller.busy)
        #expect(controller.message == nil)
    }

    @Test func changedSourceAfterPreparationCannotHandOffAndCleansItsLease() async throws {
        let root = root()
        defer { try? FileManager.default.removeItem(at: root) }
        let controller = SaveCopyController(root: root)
        let row = try row()
        var current: SaveCopyKey? = SaveCopyKey(connectionGeneration: 1, readTarget: "home", row: row)
        let started = controller.start(row: row, currentKey: { current }, download: { _, _ in file })
        let joined = try #require(started)
        await joined.value
        let export = try #require(controller.export)
        current = nil
        #expect(!controller.willHandoff(export.request))
        controller.exporterEvent(.rejectedBeforeHandoff, request: export.request)
        await controller.releaseTask?.value
        #expect(!controller.busy)
        #expect(!FileManager.default.fileExists(atPath: export.lease.fileURL.path))
        #expect(controller.message != "Copy saved.")
    }

    @Test func accountChangeAfterOSAcceptanceSuppressesSavedWithoutEarlyDeletion() async throws {
        let root = root()
        defer { try? FileManager.default.removeItem(at: root) }
        let controller = SaveCopyController(root: root)
        let row = try row()
        var current: SaveCopyKey? = SaveCopyKey(connectionGeneration: 1, readTarget: "home", row: row)
        let started = controller.start(row: row, currentKey: { current }, download: { _, _ in file })
        let joined = try #require(started)
        await joined.value
        let export = try #require(controller.export)
        #expect(controller.willHandoff(export.request))
        controller.exporterEvent(.outcome(.saved), request: export.request)
        current = nil
        controller.sourceChanged()
        #expect(FileManager.default.fileExists(atPath: export.lease.fileURL.path))
        controller.exporterEvent(.dismissed, request: export.request)
        await controller.releaseTask?.value
        #expect(!controller.busy)
        #expect(controller.message != "Copy saved.")
    }

    @Test func lateNetworkResponseCannotCreateAFileAfterSourceReplacement() async throws {
        let root = root()
        defer { try? FileManager.default.removeItem(at: root) }
        let controller = SaveCopyController(root: root)
        let row = try row()
        var current: SaveCopyKey? = SaveCopyKey(connectionGeneration: 1, readTarget: "home", row: row)
        let started = AsyncStream<Bool>.makeStream()
        var response: CheckedContinuation<BoundAttachmentFile, Error>?
        let work = controller.start(
            row: row, currentKey: { current },
            download: { _, _ in
                try await withCheckedThrowingContinuation {
                    response = $0
                    started.continuation.yield(true)
                }
            })
        let joined = try #require(work)
        Task {
            await joined.value
            started.continuation.finish()
        }
        var iterator = started.stream.makeAsyncIterator()
        let entered = await iterator.next()
        guard entered == true, let response else {
            Issue.record("Download did not enter its held completion")
            await joined.value
            return
        }
        current = nil
        controller.sourceChanged()
        response.resume(returning: file)
        await joined.value
        await controller.releaseTask?.value
        #expect(!controller.busy)
        #expect(controller.export == nil)
        #expect(!FileManager.default.fileExists(atPath: root.path))
        #expect(controller.message != "Copy saved.")
    }

    @Test func cancelledActualWriterIsJoinedBeforeItsOwnedLeaseIsReleased() async throws {
        let root = root()
        defer { try? FileManager.default.removeItem(at: root) }
        let entered = AsyncStream<Bool>.makeStream()
        let allowWriter = DispatchSemaphore(value: 0)
        defer { allowWriter.signal() }
        let controller = SaveCopyController(
            root: root,
            makeLeases: { root in
                try await Task.detached {
                    try SaveCopyFileLeases(root: root) { point in
                        if point == .afterWrite {
                            entered.continuation.yield(true)
                            guard allowWriter.wait(timeout: .now() + 5) == .success else {
                                throw SaveCopyFileLeases.Failure.filesystem
                            }
                        }
                    }
                }.value
            })
        let row = try row()
        let key = SaveCopyKey(connectionGeneration: 1, readTarget: "home", row: row)
        let work = controller.start(row: row, currentKey: { key }, download: { _, _ in file })
        let joined = try #require(work)
        Task {
            await joined.value
            entered.continuation.finish()
        }
        var iterator = entered.stream.makeAsyncIterator()
        guard await iterator.next() == true else {
            Issue.record("Actual writer did not reach its owned-file checkpoint")
            await joined.value
            return
        }
        controller.cancel()
        #expect(controller.busy)
        #expect(!controller.lifecycle.operationJoined)
        #expect(controller.export == nil)
        allowWriter.signal()
        await joined.value
        await controller.releaseTask?.value
        #expect(!controller.busy)
        #expect(controller.export == nil)
        #expect(try FileManager.default.contentsOfDirectory(atPath: root.path).isEmpty)
        #expect(controller.message != "Copy saved.")
    }

    @Test func failedCleanupKeepsCapabilityUntilExplicitRetry() async throws {
        let root = root()
        defer { try? FileManager.default.removeItem(at: root) }
        let blockUnlink = Mutex(true)
        let controller = SaveCopyController(
            root: root,
            makeLeases: { root in
                try await Task.detached {
                    try SaveCopyFileLeases(root: root) { point in
                        if point == .beforeUnlink, blockUnlink.withLock({ $0 }) {
                            throw SaveCopyFileLeases.Failure.filesystem
                        }
                    }
                }.value
            })
        let row = try row()
        let key = SaveCopyKey(connectionGeneration: 1, readTarget: "home", row: row)
        let started = controller.start(row: row, currentKey: { key }, download: { _, _ in file })
        let joined = try #require(started)
        await joined.value
        let export = try #require(controller.export)
        controller.cancel()
        await controller.releaseTask?.value
        #expect(controller.cleanupFailed)
        #expect(controller.busy)
        #expect(FileManager.default.fileExists(atPath: export.lease.fileURL.path))
        blockUnlink.withLock { $0 = false }
        controller.retryCleanup()
        await controller.releaseTask?.value
        #expect(!controller.busy)
        #expect(!FileManager.default.fileExists(atPath: export.lease.fileURL.path))
        #expect(controller.message == nil)
    }
}
