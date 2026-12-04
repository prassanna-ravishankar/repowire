import Foundation
import Testing

@testable import RepowireKit

/// A retry uploads only the files that did not land (#896).
@Suite struct UploadsTests {
    final class Daemon {
        var uploads: [String] = []
        var failNext: Set<String> = []
        var kept: [String: AttachmentRef] = [:]
        var steps: [String] = []

        func send(_ files: [String]) async throws -> [AttachmentRef] {
            try await Uploads.refs(
                files, key: { $0 }, done: { self.kept[$0] }, starting: { self.steps.append("\($0) of \($1)") },
                upload: { file in
                    self.uploads.append(file)
                    if self.failNext.remove(file) != nil { throw URLError(.timedOut) }
                    return AttachmentRef(
                        id: "id-\(file)-\(self.uploads.count)", path: nil, filename: file, size: 1, contentType: "image/jpeg")
                },
                landed: { self.kept[$0] = $1 })
        }
    }

    @Test func aRetryUploadsOnlyWhatDidNotLand() async throws {
        let daemon = Daemon()
        daemon.failNext = ["photo-2"]
        await #expect(throws: Uploads.Failed.self) { try await daemon.send(["photo-1", "photo-2"]) }
        #expect(daemon.uploads == ["photo-1", "photo-2"])
        let first = try #require(daemon.kept["photo-1"])
        // The retry: photo 1 is not uploaded again, and its first upload is the one sent.
        let refs = try await daemon.send(["photo-1", "photo-2"])
        #expect(daemon.uploads == ["photo-1", "photo-2", "photo-2"])
        #expect(refs.map(\.id) == [first.id, "id-photo-2-3"])
    }

    @Test func aSendRetryKeepsEveryLandedRefInOrder() async throws {
        let daemon = Daemon()
        let first = try await daemon.send(["photo-1", "photo-2"])
        daemon.steps = []
        // A later message POST failed: its retry has no missing uploads.
        let retry = try await daemon.send(["photo-1", "photo-2"])
        #expect(retry.map(\.id) == first.map(\.id))
        #expect(daemon.uploads == ["photo-1", "photo-2"])
        #expect(daemon.steps.isEmpty)
    }

    @Test func aFailureSaysWhichFileAndWhy() async {
        let daemon = Daemon()
        daemon.failNext = ["photo-2"]
        do {
            _ = try await daemon.send(["photo-1", "photo-2"])
            Issue.record("photo 2 timed out")
        } catch {
            #expect("\(error)" == "Attachment 2 of 2 didn't upload (timed out)")
        }
        #expect(daemon.steps == ["1 of 2", "2 of 2"])
    }
}
