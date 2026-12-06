import Foundation
import Testing

@testable import RepowireKit

@Suite struct ConversationWindowTests {
    private func scope(_ epoch: UInt64 = 1, peer: String = "peer-a", zoom: String = "direct", types: [String] = []) -> ConversationReadScope
    {
        .init(connection: epoch, peer: peer, zoom: zoom, types: types)
    }
    private func projection(_ status: String) throws -> AttachmentProjection {
        try JSONDecoder().decode(
            AttachmentProjection.self, from: Data("{\"version\":1,\"scope\":\"loaded_direct_items\",\"status\":\"\(status)\"}".utf8))
    }
    private func page(_ key: ConversationReadScope, projection: AttachmentProjection? = nil, older: String? = "old", newer: String? = "new")
        -> ConversationPage
    {
        .init(
            peer: key.peer, zoom: Zoom(rawValue: key.zoom) ?? .direct, items: [], older: older, newer: newer, openAsks: [],
            attachmentProjection: projection)
    }

    @Test func `held completion cannot cross account peer zoom or filter scope`() throws {
        for changed in [scope(2), scope(peer: "peer-b"), scope(zoom: "all"), scope(types: ["notify"])] {
            var window = ConversationWindow()
            let old = window.begin(scope: scope(), direction: .replace)!
            #expect({ !window.receive(page(scope()), for: old, current: changed) }())
            #expect({ !window.finish(old, current: changed) }())
            let fresh = window.begin(scope: changed, direction: .replace)!
            #expect(window.items.isEmpty)
            #expect({ window.receive(page(changed), for: fresh, current: changed) }())
            #expect({ !window.receive(page(scope()), for: old, current: scope()) }())
        }
    }

    @Test func `refresh invalidates pending page and cannot clear fresh loading`() {
        var window = ConversationWindow()
        let key = scope()
        let first = window.begin(scope: key, direction: .replace)!
        #expect({ window.receive(page(key), for: first, current: key) }())
        let older = window.begin(scope: key, direction: .older("old"))!
        let refresh = window.begin(scope: key, direction: .replace)!
        #expect({ !window.finish(older, current: key) }())
        #expect(window.active == refresh)
        #expect({ !window.receive(page(key), for: older, current: key) }())
        #expect({ window.receive(page(key), for: refresh, current: key) }())
    }

    @Test func `duplicate cursor and opposite page serialize then both can complete`() {
        var window = ConversationWindow()
        let key = scope()
        let first = window.begin(scope: key, direction: .replace)!
        #expect({ window.receive(page(key), for: first, current: key) }())
        let older = window.begin(scope: key, direction: .older("old"))!
        #expect({ window.begin(scope: key, direction: .older("old")) == nil }())
        #expect({ window.begin(scope: key, direction: .newer("new")) == nil }())
        #expect({ window.receive(page(key, older: nil), for: older, current: key) }())
        #expect({ !window.receive(page(key), for: older, current: key) }())
        #expect({ window.begin(scope: key, direction: .older("old")) == nil }())
        let newer = window.begin(scope: key, direction: .newer("new"))!
        #expect({ window.receive(page(key, newer: nil), for: newer, current: key) }())
        #expect(window.older == nil && window.newer == nil)
    }

    @Test func `mixed capability remains limited until full replacement`() throws {
        var window = ConversationWindow()
        let key = scope()
        let complete = try projection("complete")
        let first = window.begin(scope: key, direction: .replace)!
        #expect({ window.receive(page(key, projection: complete), for: first, current: key) }())
        let older = window.begin(scope: key, direction: .older("old"))!
        #expect({ window.receive(page(key), for: older, current: key) }())
        #expect(window.projection?.status == "limited")
        let newer = window.begin(scope: key, direction: .newer("new"))!
        #expect({ window.receive(page(key, projection: complete), for: newer, current: key) }())
        #expect(window.projection?.status == "limited")
        let refresh = window.begin(scope: key, direction: .replace)!
        #expect({ window.receive(page(key, projection: complete), for: refresh, current: key) }())
        #expect(window.projection?.status == "complete")
    }
    @Test func `source actions retain exact occurrence and reject changed scope or reference`() throws {
        let data = Data(
            #"{"peer":"peer-a","zoom":"direct","attachment_projection":{"version":1,"scope":"loaded_direct_items","status":"complete"},"items":[{"id":"item-a","source":"inbox","kind":"message","type":"message","peer":"peer-a","from":{"name":"human"},"excerpt":"original","created_at":"","attachment_evidence":{"status":"complete","references":[{"slot":0,"filename":"report.txt","metadata_limited":false}]}}]}"#
                .utf8)
        let page = try RelayAPI.decoder.decode(ConversationPageWire.self, from: data).page
        var window = ConversationWindow()
        let key = scope()
        let request = window.begin(scope: key, direction: .replace)!
        #expect({ window.receive(page, for: request, current: key) }())
        let index = AttachmentEvidenceIndex(scope: key.evidenceKey, projection: window.projection, items: window.items)
        let row = try #require(index.rows.first)
        #expect(window.containsSource(row, current: key))
        #expect(!window.containsSource(row, current: scope(2)))
        #expect(!window.containsSource(row, current: scope(peer: "peer-b")))
        var changed = page
        changed.items[0].attachmentEvidence = nil
        let refresh = window.begin(scope: key, direction: .replace)!
        #expect({ window.receive(changed, for: refresh, current: key) }())
        #expect(!window.containsSource(row, current: key))
    }

    @Test func `unsupported page cannot contribute decoded file references`() throws {
        let data = Data(
            #"{"peer":"peer-a","zoom":"direct","items":[{"id":"item-a","source":"inbox","kind":"message","type":"message","peer":"peer-a","from":{"name":"human"},"excerpt":"original","created_at":"","attachment_evidence":{"status":"complete","references":[{"slot":0,"filename":"report.txt","metadata_limited":false}]}}]}"#
                .utf8)
        let page = try RelayAPI.decoder.decode(ConversationPageWire.self, from: data).page
        var window = ConversationWindow()
        let key = scope()
        let request = window.begin(scope: key, direction: .replace)!
        #expect({ window.receive(page, for: request, current: key) }())
        #expect(window.items.first?.excerpt == "original")
        #expect(window.items.first?.attachmentEvidence == nil)
    }

}
