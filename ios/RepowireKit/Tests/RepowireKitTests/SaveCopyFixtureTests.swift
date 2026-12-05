import Foundation
import Testing

@testable import RepowireKit

struct SaveCopyFixtureTests {
    @Test func onlyTheExplicitSaveModeSuppliesBoundHomeBytes() async throws {
        let mesh = FixtureMesh(filesMetadataFixture: .saveCopy)
        let page = try await mesh.conversation(peer: "p-orch", zoom: .direct, types: [], cursor: .newest, limit: 20)
        let index = AttachmentEvidenceIndex(scope: "save-fixture", projection: page.attachmentProjection, items: page.items)
        let target = try #require(
            SaveCopyHomeTarget.resolve(
                connection: 1, route: mesh.boundAttachmentHomeRoute, machines: try await mesh.machines(), homeOffline: false))
        #expect(index.rows.count == 2)
        let bound = try #require(index.rows.first { $0.reference.slot == 0 })
        let unbound = try #require(index.rows.first { $0.reference.slot == 1 })
        #expect(target.key(for: bound).hasCandidateBinding)
        #expect(!target.key(for: unbound).hasCandidateBinding)
        let id = try #require(bound.reference.attachmentId)
        let binding = try #require(bound.reference.localOpenBinding)
        let file = try await mesh.boundAttachment(id: id, binding: binding)
        #expect(file.filename == bound.reference.filename)
        #expect(Int64(file.data.count) == bound.reference.size)
        #expect(bound.reference.storageOrigin.state == "unknown")
        for mode in [FilesMetadataFixture.complete, .limited, .unsupported] {
            let old = FixtureMesh(filesMetadataFixture: mode)
            #expect(old.boundAttachmentHomeRoute == nil)
            do {
                _ = try await old.boundAttachment(id: id, binding: binding)
                Issue.record("Ordinary metadata mode returned save bytes")
            } catch BoundAttachmentError.unavailable {}
        }
    }

    @Test func syntheticReaderStillRefusesAMismatchedStore() async throws {
        let mesh = FixtureMesh(filesMetadataFixture: .saveCopy)
        let data = Data(
            """
            {"version":1,"store_id":"33333333-3333-4333-8333-333333333333",
             "instance_id":"22222222-2222-4222-8222-222222222222"}
            """.utf8)
        let binding = try RelayAPI.decoder.decode(LocalAttachmentBinding.self, from: data)
        do {
            _ = try await mesh.boundAttachment(id: binding.instanceId, binding: binding)
            Issue.record("Mismatched fixture store was accepted")
        } catch BoundAttachmentError.unconfirmed {}
    }
}
