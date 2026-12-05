import Foundation
import Testing

@testable import RepowireKit

@MainActor
struct SaveCopyReadTests {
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

    private var homes: [Machine] { [Machine(id: "home", home: true)] }
    private var file: BoundAttachmentFile { BoundAttachmentFile(data: Data("ok".utf8), filename: "report.txt") }
    private var target: SaveCopyHomeTarget {
        SaveCopyHomeTarget.resolve(connection: 1, route: "https://relay.test", machines: homes, homeOffline: false)!
    }

    @Test func onlyOneConfirmedHomeOnAConfiguredHomeRouteIsEligible() {
        #expect(SaveCopyHomeTarget.resolve(connection: 1, route: nil, machines: homes, homeOffline: false) == nil)
        #expect(SaveCopyHomeTarget.resolve(connection: 1, route: "relay", machines: homes, homeOffline: true) == nil)
        #expect(SaveCopyHomeTarget.resolve(connection: 1, route: "relay", machines: homes + homes, homeOffline: false) == nil)
        #expect(SaveCopyHomeTarget.resolve(connection: 1, route: "relay", machines: [Machine(id: "other")], homeOffline: false) == nil)
        let api = RelayAPI(baseURL: URL(string: "https://relay.test")!, key: "test")
        #expect(api.boundAttachmentHomeRoute == "https://relay.test")
        #expect(api.on("other").boundAttachmentHomeRoute == nil)
        let oldService: any MeshService = FixtureMesh()
        #expect(oldService.boundAttachmentHomeRoute == nil)
    }

    @Test func exactCurrentReadUsesFreshRegistryThenVerifiedDownload() async throws {
        let key = target.key(for: try row())
        var order: [String] = []
        let returned = try await SaveCopyHomeRead.perform(
            key: key, target: target, currentKey: { key }, currentTarget: { target },
            registry: {
                order.append("registry")
                return homes
            },
            download: {
                order.append("download")
                return file
            })
        #expect(order == ["registry", "download"])
        #expect(returned.data == file.data)
    }

    @Test func missingSourceStopsBeforeAnyRead() async throws {
        let key = target.key(for: try row())
        var reads = 0
        do {
            _ = try await SaveCopyHomeRead.perform(
                key: key, target: target, currentKey: { nil }, currentTarget: { target },
                registry: {
                    reads += 1
                    return homes
                },
                download: {
                    reads += 1
                    return file
                })
            Issue.record("Missing source was accepted")
        } catch SaveCopyReadError.scopeChanged {}
        #expect(reads == 0)
    }

    @Test func changedFreshHomeCannotStartDownload() async throws {
        let key = target.key(for: try row())
        var downloads = 0
        do {
            _ = try await SaveCopyHomeRead.perform(
                key: key, target: target, currentKey: { key }, currentTarget: { target },
                registry: { [Machine(id: "replacement", home: true)] },
                download: {
                    downloads += 1
                    return file
                })
            Issue.record("Changed home was accepted")
        } catch SaveCopyReadError.homeUnavailable {}
        #expect(downloads == 0)
    }

    @Test func sourceRemovalWhileRegistryIsHeldStopsDownload() async throws {
        let state = HeldRead(key: target.key(for: try row()), target: target)
        var downloads = 0
        let task = Task { @MainActor in
            try await SaveCopyHomeRead.perform(
                key: state.original, target: state.originalTarget,
                currentKey: { state.current }, currentTarget: { state.target },
                registry: { try await state.holdRegistry() },
                download: {
                    downloads += 1
                    return file
                })
        }
        for _ in 0..<100 where state.registry == nil { await Task.yield() }
        let continuation = try #require(state.registry)
        state.current = nil
        continuation.resume(returning: homes)
        do {
            _ = try await task.value
            Issue.record("Held registry published after source removal")
        } catch SaveCopyReadError.scopeChanged {}
        #expect(downloads == 0)
    }

    @Test(arguments: [false, true])
    func heldBytesCannotCrossChangedScopeOrCancellation(_ cancelled: Bool) async throws {
        let state = HeldRead(key: target.key(for: try row()), target: target)
        let task = Task { @MainActor in
            try await SaveCopyHomeRead.perform(
                key: state.original, target: state.originalTarget,
                currentKey: { state.current }, currentTarget: { state.target },
                registry: { homes }, download: { try await state.holdDownload() })
        }
        for _ in 0..<100 where state.download == nil { await Task.yield() }
        let continuation = try #require(state.download)
        if cancelled { task.cancel() } else { state.target = nil }
        continuation.resume(returning: file)
        do {
            _ = try await task.value
            Issue.record("Held bytes crossed cancellation or changed scope")
        } catch {
            if cancelled {
                #expect(error is CancellationError)
            } else {
                guard case SaveCopyReadError.scopeChanged = error else {
                    Issue.record("Wrong error: \(error)")
                    return
                }
            }
        }
    }

    @MainActor
    private final class HeldRead {
        let original: SaveCopyKey
        let originalTarget: SaveCopyHomeTarget
        var current: SaveCopyKey?
        var target: SaveCopyHomeTarget?
        var registry: CheckedContinuation<[Machine], Error>?
        var download: CheckedContinuation<BoundAttachmentFile, Error>?
        init(key: SaveCopyKey, target: SaveCopyHomeTarget) {
            original = key
            originalTarget = target
            current = key
            self.target = target
        }
        func holdRegistry() async throws -> [Machine] {
            try await withCheckedThrowingContinuation { registry = $0 }
        }
        func holdDownload() async throws -> BoundAttachmentFile {
            try await withCheckedThrowingContinuation { download = $0 }
        }
    }
}
