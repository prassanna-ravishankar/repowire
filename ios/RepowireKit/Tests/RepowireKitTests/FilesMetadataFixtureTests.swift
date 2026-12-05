import Testing

@testable import RepowireKit

@Suite struct FilesMetadataFixtureTests {
    @Test func `metadata fixtures retain exact source and honest capability`() async throws {
        for mode in [FilesMetadataFixture.complete, .limited, .unsupported] {
            let mesh = FixtureMesh(filesMetadataFixture: mode)
            let page = try await mesh.conversation(peer: "p-orch", zoom: .direct, types: [], cursor: .newest, limit: 20)
            #expect(page.items.count == 1)
            #expect(page.items.first?.id == "files-source-original")
            #expect(page.items.first?.text == "Files fixture original source message.")
            let scope = ConversationReadScope(connection: 1, peer: "p-orch", zoom: "direct", types: [])
            var window = ConversationWindow()
            let request = try #require({ window.begin(scope: scope, direction: .replace) }())
            #expect({ window.receive(page, for: request, current: scope) }())
            let index = AttachmentEvidenceIndex(scope: scope.evidenceKey, projection: window.projection, items: window.items)
            #expect(index.supported == (mode != .unsupported))
            #expect(index.limited == (mode == .limited))
            if mode == .unsupported {
                #expect(index.rows.isEmpty)
                #expect(window.items.first?.attachmentEvidence == nil)
            } else {
                let row = try #require(index.rows.first)
                #expect(row.reference.filename == "release-notes.txt")
                #expect(row.reference.storageOrigin.state == "unknown")
                #expect(window.containsSource(row, current: scope))
                #expect(!window.containsSource(row, current: .init(connection: 2, peer: "p-orch", zoom: "direct", types: [])))
            }
        }
    }
    @Test func `default fixture still serves ordinary conversation without a metadata promise`() async throws {
        let page = try await FixtureMesh().conversation(peer: "p-orch", zoom: .direct, types: [], cursor: .newest, limit: 20)
        #expect(page.attachmentProjection == nil)
        #expect(!page.items.contains { $0.id == "files-source-original" })
    }
}
