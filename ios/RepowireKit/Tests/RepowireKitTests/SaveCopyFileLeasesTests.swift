import Darwin
import Foundation
import Testing

@testable import RepowireKit

@Suite struct SaveCopyFileLeasesTests {
    private func temp() throws -> URL {
        let url = FileManager.default.temporaryDirectory.resolvingSymlinksInPath().appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: url, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        return url
    }
    private func mode(_ url: URL) throws -> Int {
        (try FileManager.default.attributesOfItem(atPath: url.path)[.posixPermissions] as! NSNumber).intValue
    }
    private func exists(_ url: URL) -> Bool { FileManager.default.fileExists(atPath: url.path) }

    @Test func protectedCopiesAreIndependentBoundedAndExplicitlyReleased() async throws {
        let base = try temp()
        defer { try? FileManager.default.removeItem(at: base) }
        let root = base.appendingPathComponent("exports")
        let owner = try SaveCopyFileLeases(root: root)
        let request = UUID()
        let bytes = Data("private export".utf8)
        let first = try await owner.prepare(.init(data: bytes, filename: "../unsafe\\name:report.txt"), requestID: request)
        let second = try await owner.prepare(.init(data: Data(), filename: "..."), requestID: request)
        #expect(first.requestID == request)
        #expect(first.fileURL != second.fileURL)
        #expect(first.fileURL.lastPathComponent == "..unsafenamereport.txt")
        #expect(second.fileURL.lastPathComponent == "attachment.bin")
        #expect(try Data(contentsOf: first.fileURL) == bytes)
        #expect(try Data(contentsOf: second.fileURL).isEmpty)
        #expect(try mode(root) == 0o700)
        #expect(try mode(first.fileURL.deletingLastPathComponent()) == 0o700)
        #expect(try mode(first.fileURL) == 0o600)
        #expect(try first.fileURL.resourceValues(forKeys: [.isExcludedFromBackupKey]).isExcludedFromBackup == true)
        try await owner.removeExpired(now: .now.addingTimeInterval(86_400))
        #expect(exists(first.fileURL) && exists(second.fileURL))
        try await owner.release(first)
        try await owner.release(first)
        #expect(!exists(first.fileURL))
        #expect(exists(second.fileURL))
        try await owner.release(second)
        #expect(try FileManager.default.contentsOfDirectory(atPath: root.path).isEmpty)
        do {
            _ = try await owner.prepare(.init(data: Data(count: AttachmentRef.maxBytes + 1), filename: "too-large"), requestID: UUID())
            Issue.record("oversize preparation accepted")
        } catch { #expect(error as? SaveCopyFileLeases.Failure == .invalidSize) }
        #expect(try FileManager.default.contentsOfDirectory(atPath: root.path).isEmpty)
    }

    @Test(arguments: [0, AttachmentRef.maxBytes])
    func inclusiveVerifiedByteBound(count: Int) async throws {
        let base = try temp()
        defer { try? FileManager.default.removeItem(at: base) }
        let owner = try SaveCopyFileLeases(root: base.appendingPathComponent("exports"))
        let lease = try await owner.prepare(.init(data: Data(count: count), filename: "bounded"), requestID: UUID())
        #expect(try Data(contentsOf: lease.fileURL).count == count)
        try await owner.release(lease)
    }

    @Test func closeAmbiguityNeverReclosesAReusedDescriptor() async throws {
        let base = try temp()
        defer { try? FileManager.default.removeItem(at: base) }
        let probe = ReusedDescriptor()
        let root = base.appendingPathComponent("exports")
        let owner = try SaveCopyFileLeases(root: root) { if $0 == .afterClose { try probe.acquireThenFail() } }
        do {
            _ = try await owner.prepare(.init(data: Data([1]), filename: "file"), requestID: UUID())
            Issue.record("ambiguous close failure ignored")
        } catch { #expect(error as? SaveCopyFileLeases.Failure == .filesystem) }
        #expect(probe.stillOpen())
        #expect(try FileManager.default.contentsOfDirectory(atPath: root.path).isEmpty)
    }

    @Test func queuedDuplicateReleaseAndExpiryNeverDeleteAnotherLease() async throws {
        let base = try temp()
        defer { try? FileManager.default.removeItem(at: base) }
        let owner = try SaveCopyFileLeases(root: base.appendingPathComponent("exports"))
        let lease = try await owner.prepare(.init(data: Data([1]), filename: "one"), requestID: UUID())
        let other = try await owner.prepare(.init(data: Data([2]), filename: "two"), requestID: UUID())
        async let first: Void = owner.release(lease)
        async let duplicate: Void = owner.release(lease)
        async let sweep: Void = owner.removeExpired(now: .now.addingTimeInterval(86_400))
        _ = try await (first, duplicate, sweep)
        #expect(!exists(lease.fileURL) && exists(other.fileURL))
        try await owner.release(other)
    }

    @Test func alreadyCancelledPreparationCreatesNoFiles() async throws {
        let base = try temp()
        defer { try? FileManager.default.removeItem(at: base) }
        let root = base.appendingPathComponent("exports")
        let owner = try SaveCopyFileLeases(root: root)
        let task = Task {
            withUnsafeCurrentTask { $0?.cancel() }
            return try await owner.prepare(.init(data: Data([1]), filename: "file"), requestID: UUID())
        }
        do {
            _ = try await task.value
            Issue.record("cancelled request accepted")
        } catch { #expect(error is CancellationError) }
        #expect(try FileManager.default.contentsOfDirectory(atPath: root.path).isEmpty)
    }

    @Test(arguments: [SaveCopyFileLeases.Checkpoint.createdDirectory, .beforeWrite, .afterClose])
    func failedPreparationJoinsOwnedCleanup(at point: SaveCopyFileLeases.Checkpoint) async throws {
        let base = try temp()
        defer { try? FileManager.default.removeItem(at: base) }
        let root = base.appendingPathComponent("exports")
        let owner = try SaveCopyFileLeases(root: root) { if $0 == point { throw SaveCopyFileLeases.Failure.filesystem } }
        do {
            _ = try await owner.prepare(.init(data: Data([1]), filename: "file"), requestID: UUID())
            Issue.record("failed preparation published")
        } catch { #expect(error as? SaveCopyFileLeases.Failure == .filesystem) }
        #expect(try FileManager.default.contentsOfDirectory(atPath: root.path).isEmpty)
    }

    @Test(arguments: [
        SaveCopyFileLeases.Checkpoint.createdDirectory, .beforeFileProtection, .afterFileProtection, .beforeTimestamp, .afterTimestamp,
    ])
    func namedReplacementAtMetadataSeamsCannotTouchOutsideOrPublish(at point: SaveCopyFileLeases.Checkpoint) async throws {
        let base = try temp()
        defer { try? FileManager.default.removeItem(at: base) }
        let root = base.appendingPathComponent("exports")
        let outside = base.appendingPathComponent("outside")
        try FileManager.default.createDirectory(at: outside, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        let outsideFile = outside.appendingPathComponent("report.txt")
        try Data([9]).write(to: outsideFile)
        try FileManager.default.setAttributes(
            [.posixPermissions: 0o600, .modificationDate: Date(timeIntervalSince1970: 4_000)], ofItemAtPath: outsideFile.path)
        let directoryBackup = try outside.resourceValues(forKeys: [.isExcludedFromBackupKey]).isExcludedFromBackup
        let fileBackup = try outsideFile.resourceValues(forKeys: [.isExcludedFromBackupKey]).isExcludedFromBackup
        let preserved = base.appendingPathComponent("preserved")
        let owner = try SaveCopyFileLeases(root: root) { stage in
            guard stage == point else { return }
            let child = try #require(FileManager.default.contentsOfDirectory(at: root, includingPropertiesForKeys: nil).first)
            if stage == .createdDirectory {
                try FileManager.default.moveItem(at: child, to: preserved)
                try FileManager.default.createSymbolicLink(at: child, withDestinationURL: outside)
            } else {
                let file = child.appendingPathComponent("report.txt")
                try FileManager.default.setAttributes([.modificationDate: Date(timeIntervalSince1970: 5_000)], ofItemAtPath: file.path)
                try FileManager.default.moveItem(at: file, to: preserved)
                try FileManager.default.createSymbolicLink(at: file, withDestinationURL: outsideFile)
            }
        }
        do {
            _ = try await owner.prepare(
                .init(data: Data([1, 2, 3]), filename: "report.txt"), requestID: UUID(), now: Date(timeIntervalSince1970: 100))
            Issue.record("replacement published as an owned lease")
        } catch SaveCopyFileLeases.Failure.cleanupRequired {
            // Refusing cleanup of a substitute is correct; no recursive repair.
        }
        #expect(try Data(contentsOf: outsideFile) == Data([9]))
        #expect(try mode(outside) == 0o700 && mode(outsideFile) == 0o600)
        #expect(
            try FileManager.default.attributesOfItem(atPath: outsideFile.path)[.modificationDate] as? Date
                == Date(timeIntervalSince1970: 4_000))
        #expect(try outside.resourceValues(forKeys: [.isExcludedFromBackupKey]).isExcludedFromBackup == directoryBackup)
        #expect(try outsideFile.resourceValues(forKeys: [.isExcludedFromBackupKey]).isExcludedFromBackup == fileBackup)
        if point == .createdDirectory { #expect(try FileManager.default.contentsOfDirectory(atPath: preserved.path).isEmpty) }
        if point == .beforeFileProtection || point == .afterFileProtection { #expect(try Data(contentsOf: preserved).isEmpty) }
        if point == .beforeTimestamp {
            #expect(
                try FileManager.default.attributesOfItem(atPath: preserved.path)[.modificationDate] as? Date
                    == Date(timeIntervalSince1970: 5_000))
        }
    }

    @Test func rootReplacementBeforeDirectoryProtectionRefusesMetadataSideEffects() async throws {
        let base = try temp()
        defer { try? FileManager.default.removeItem(at: base) }
        let root = base.appendingPathComponent("exports")
        let outside = base.appendingPathComponent("outside")
        try FileManager.default.createDirectory(at: outside, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        let before = try outside.resourceValues(forKeys: [.isExcludedFromBackupKey]).isExcludedFromBackup
        let preserved = base.appendingPathComponent("original")
        let owner = try SaveCopyFileLeases(root: root) { point in
            guard point == .createdDirectory else { return }
            try FileManager.default.moveItem(at: root, to: preserved)
            try FileManager.default.createSymbolicLink(at: root, withDestinationURL: outside)
        }
        do {
            _ = try await owner.prepare(.init(data: Data([1]), filename: "report"), requestID: UUID())
            Issue.record("replacement root published")
        } catch SaveCopyFileLeases.Failure.cleanupRequired {}
        #expect(try FileManager.default.contentsOfDirectory(atPath: outside.path).isEmpty)
        #expect(try outside.resourceValues(forKeys: [.isExcludedFromBackupKey]).isExcludedFromBackup == before)
        #expect(try mode(outside) == 0o700)
    }

    @Test func sameProcessSecondActorCannotLockAndForeignOwnerCannotRelease() async throws {
        let base = try temp()
        defer { try? FileManager.default.removeItem(at: base) }
        let root = base.appendingPathComponent("exports")
        let owner = try SaveCopyFileLeases(root: root)
        #expect(throws: SaveCopyFileLeases.Failure.rootBusy) { try SaveCopyFileLeases(root: root) }
        let other = try SaveCopyFileLeases(root: base.appendingPathComponent("other"))
        let lease = try await owner.prepare(.init(data: Data([1]), filename: "file"), requestID: UUID())
        do {
            try await other.release(lease)
            Issue.record("foreign lease accepted")
        } catch { #expect(error as? SaveCopyFileLeases.Failure == .foreignLease) }
        #expect(exists(lease.fileURL))
        try await owner.release(lease)
    }

    @Test func rootSymlinkUnsafePermissionsAndReplacementFailClosed() async throws {
        let base = try temp()
        defer { try? FileManager.default.removeItem(at: base) }
        let outside = base.appendingPathComponent("outside")
        try FileManager.default.createDirectory(at: outside, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        let link = base.appendingPathComponent("link")
        try FileManager.default.createSymbolicLink(at: link, withDestinationURL: outside)
        #expect(throws: SaveCopyFileLeases.Failure.unsafeRoot) { try SaveCopyFileLeases(root: link) }
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: outside.path)
        #expect(throws: SaveCopyFileLeases.Failure.unsafeRoot) { try SaveCopyFileLeases(root: outside) }
        let root = base.appendingPathComponent("exports")
        let owner = try SaveCopyFileLeases(root: root)
        let lease = try await owner.prepare(.init(data: Data([1]), filename: "file"), requestID: UUID())
        let moved = base.appendingPathComponent("original")
        try FileManager.default.moveItem(at: root, to: moved)
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        do {
            try await owner.release(lease)
            Issue.record("replacement root accepted")
        } catch { #expect(error as? SaveCopyFileLeases.Failure == .unsafeRoot) }
        #expect(
            exists(moved.appendingPathComponent(lease.fileURL.deletingLastPathComponent().lastPathComponent).appendingPathComponent("file"))
        )
    }

    @Test func replacementFileSymlinkAndUnexpectedChildrenAreNeverUnlinked() async throws {
        let base = try temp()
        defer { try? FileManager.default.removeItem(at: base) }
        let owner = try SaveCopyFileLeases(root: base.appendingPathComponent("exports"))
        let lease = try await owner.prepare(.init(data: Data([1]), filename: "file"), requestID: UUID())
        let original = base.appendingPathComponent("original")
        try FileManager.default.moveItem(at: lease.fileURL, to: original)
        try Data([9]).write(to: lease.fileURL)
        try FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: lease.fileURL.path)
        do {
            try await owner.release(lease)
            Issue.record("replacement file removed")
        } catch { #expect(error as? SaveCopyFileLeases.Failure == .changedObject) }
        #expect(try Data(contentsOf: lease.fileURL) == Data([9]))
        try FileManager.default.removeItem(at: lease.fileURL)
        try FileManager.default.createSymbolicLink(at: lease.fileURL, withDestinationURL: original)
        do {
            try await owner.release(lease)
            Issue.record("symlink removed")
        } catch { #expect(error as? SaveCopyFileLeases.Failure == .changedObject) }
        #expect(try Data(contentsOf: original) == Data([1]))
        try FileManager.default.removeItem(at: lease.fileURL)
        try FileManager.default.moveItem(at: original, to: lease.fileURL)
        let unexpected = lease.fileURL.deletingLastPathComponent().appendingPathComponent("unexpected")
        try Data([7]).write(to: unexpected)
        do {
            try await owner.release(lease)
            Issue.record("unexpected child recursively deleted")
        } catch { #expect(error as? SaveCopyFileLeases.Failure == .changedObject) }
        #expect(exists(unexpected) && exists(lease.fileURL))
        try FileManager.default.removeItem(at: unexpected)
        try await owner.release(lease)
        let next = try await owner.prepare(.init(data: Data([3]), filename: "file"), requestID: UUID())
        let directory = next.fileURL.deletingLastPathComponent()
        let preserved = base.appendingPathComponent("original-directory")
        try FileManager.default.moveItem(at: directory, to: preserved)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        do {
            try await owner.release(next)
            Issue.record("replacement directory removed")
        } catch { #expect(error as? SaveCopyFileLeases.Failure == .changedObject) }
        #expect(exists(directory) && exists(preserved.appendingPathComponent("file")))
    }

    @Test func cleanupFailureRetainsLeaseAndPartialRemovalCanRetry() async throws {
        let base = try temp()
        defer { try? FileManager.default.removeItem(at: base) }
        let failure = FailOnce()
        let owner = try SaveCopyFileLeases(root: base.appendingPathComponent("exports")) { point in
            if point == .afterUnlink { try failure.fire() }
        }
        let lease = try await owner.prepare(.init(data: Data([1]), filename: "file"), requestID: UUID())
        do {
            try await owner.release(lease)
            Issue.record("injected failure ignored")
        } catch { #expect(error as? SaveCopyFileLeases.Failure == .filesystem) }
        #expect(!exists(lease.fileURL))
        #expect(exists(lease.fileURL.deletingLastPathComponent()))
        try await owner.removeExpired(now: .now.addingTimeInterval(86_400))
        #expect(exists(lease.fileURL.deletingLastPathComponent()))
        try await owner.release(lease)
        #expect(!exists(lease.fileURL.deletingLastPathComponent()))
    }

    @Test func cancelledHeldWriterJoinsAndCleansBeforeThrowing() async throws {
        let base = try temp()
        defer { try? FileManager.default.removeItem(at: base) }
        let held = HeldWrite()
        defer { held.release() }
        let root = base.appendingPathComponent("exports")
        let owner = try SaveCopyFileLeases(root: root) { if $0 == .afterWrite { held.hold() } }
        let task = Task {
            do { return try await owner.prepare(.init(data: Data([1, 2]), filename: "file"), requestID: UUID()) } catch {
                held.failedBeforeEntry()
                throw error
            }
        }
        try #require(await held.entered())
        #expect(try FileManager.default.contentsOfDirectory(atPath: root.path).count == 1)
        task.cancel()
        let sweep = Task { try await owner.removeExpired(now: .now.addingTimeInterval(86_400)) }
        held.release()
        do {
            _ = try await task.value
            Issue.record("cancelled preparation published")
        } catch { #expect(error is CancellationError) }
        try await sweep.value
        #expect(try FileManager.default.contentsOfDirectory(atPath: root.path).isEmpty)
    }

    @Test func failedPreparationCleanupReturnsOwnedCapabilityForRetry() async throws {
        let base = try temp()
        defer { try? FileManager.default.removeItem(at: base) }
        let failure = FailOnce()
        let owner = try SaveCopyFileLeases(root: base.appendingPathComponent("exports")) {
            if $0 == .afterWrite { throw SaveCopyFileLeases.Failure.filesystem }
            if $0 == .beforeUnlink { try failure.fire() }
        }
        let request = UUID()
        do {
            _ = try await owner.prepare(.init(data: Data([1]), filename: "file"), requestID: request)
            Issue.record("failed preparation published")
        } catch SaveCopyFileLeases.Failure.cleanupRequired(let lease) {
            #expect(lease.requestID == request)
            #expect(exists(lease.fileURL))
            try await owner.removeExpired(now: .now.addingTimeInterval(86_400))
            #expect(exists(lease.fileURL))
            try await owner.release(lease)
            #expect(!exists(lease.fileURL))
        }
    }

    @Test func oldOwnerExitAllowsLazyExpiryButNeverUnknownOrLiveContent() async throws {
        let base = try temp()
        defer { try? FileManager.default.removeItem(at: base) }
        let root = base.appendingPathComponent("exports")
        var first: SaveCopyFileLeases? = try SaveCopyFileLeases(root: root)
        weak var weakOwner = first
        let old = Date(timeIntervalSince1970: 100)
        var oldLease: SaveCopyFileLeases.Lease? = try await first!.prepare(
            .init(data: Data([1]), filename: "file"), requestID: UUID(), now: old)
        let oldURL = oldLease!.fileURL
        first = nil
        #expect(weakOwner == nil)
        #expect(throws: SaveCopyFileLeases.Failure.rootBusy) { try SaveCopyFileLeases(root: root) }
        oldLease = nil
        let owner = try SaveCopyFileLeases(root: root)
        let live = try await owner.prepare(.init(data: Data([2]), filename: "live"), requestID: UUID(), now: old)
        let unknown = root.appendingPathComponent("not-a-lease")
        try FileManager.default.createDirectory(at: unknown, withIntermediateDirectories: false)
        let linked = root.appendingPathComponent(UUID().uuidString.lowercased())
        try FileManager.default.createSymbolicLink(at: linked, withDestinationURL: unknown)
        try await owner.removeExpired(now: Date(timeIntervalSince1970: 1_000))
        #expect(!exists(oldURL))
        #expect(exists(live.fileURL) && exists(unknown) && exists(linked))
        try await owner.release(live)
    }
}

private final class FailOnce: @unchecked Sendable {
    private let lock = NSLock()
    private var used = false
    func fire() throws {
        lock.lock()
        defer { lock.unlock() }
        if !used {
            used = true
            throw SaveCopyFileLeases.Failure.filesystem
        }
    }
}
private final class HeldWrite: @unchecked Sendable {
    private let condition = NSCondition()
    private var started = false
    private var released = false
    private var waiter: CheckedContinuation<Bool, Never>?
    private var failed = false
    func hold() {
        condition.lock()
        started = true
        waiter?.resume(returning: true)
        waiter = nil
        while !released { condition.wait() }
        condition.unlock()
    }
    func entered() async -> Bool {
        await withCheckedContinuation { continuation in
            condition.lock()
            if started {
                condition.unlock()
                continuation.resume(returning: true)
            } else if failed {
                condition.unlock()
                continuation.resume(returning: false)
            } else {
                waiter = continuation
                condition.unlock()
            }
        }
    }
    func failedBeforeEntry() {
        condition.lock()
        failed = true
        waiter?.resume(returning: false)
        waiter = nil
        condition.unlock()
    }
    func release() {
        condition.lock()
        released = true
        condition.broadcast()
        condition.unlock()
    }
}

private final class ReusedDescriptor: @unchecked Sendable {
    private let lock = NSLock()
    private var fd: Int32 = -1
    deinit { if fd >= 0 { _ = Darwin.close(fd) } }
    func acquireThenFail() throws {
        lock.lock()
        defer { lock.unlock() }
        fd = Darwin.open("/dev/null", O_RDONLY | O_CLOEXEC)
        guard fd >= 0 else { throw SaveCopyFileLeases.Failure.filesystem }
        throw SaveCopyFileLeases.Failure.filesystem
    }
    func stillOpen() -> Bool {
        lock.lock()
        defer { lock.unlock() }
        return fd >= 0 && fcntl(fd, F_GETFD) >= 0
    }
}
