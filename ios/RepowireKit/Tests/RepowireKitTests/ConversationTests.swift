import Foundation
import Testing

@testable import RepowireKit

/// The daemon's conversations contract (chat-activity-gateway.md, section 2a),
/// decoded from its own examples.
@Suite struct ConversationTests {
    let decoder = RelayAPI.decoder

    @Test func `an item decodes with its answer, resolution and parties`() throws {
        let json = #"""
            {"peer":"repow-1-1915fb4c","zoom":"direct","older":"c2xvdA","items":[
             {"id":"inb-1a2b3c4d","source":"inbox","kind":"ask","type":"message","peer":"repow-1-1915fb4c",
              "peer_name":"orchestrator-claude-code",
              "from":{"peer_id":"repow-1-1915fb4c","name":"orchestrator-claude-code","role":"orchestrator"},
              "to":{"peer_id":"repow-default-114abe66","name":"human","role":"human"},
              "excerpt":"Build the Direct | Chatter | All design?","created_at":"2026-12-01T15:11:29.366Z","unread":false,
              "state":"open","correlation_id":"ask-793badb3","message_id":"msg-5e6f7a8b","thread_id":"ask-793badb3","in_reply_to":"inb-0f0e2c38",
              "question_kind":"text",
              "answer":{"text":"go","option_id":null,"surface":"telegram","at":"2026-12-01T15:20:02Z"},
              "resolution":{"state":"withdrawn","by":"repow-1-1915fb4c","by_name":"orchestrator-claude-code","reason":"found it","at":"2026-12-01T15:30:00Z"},
              "surface":"telegram","direct_anchor":"inb-1a2b3c4d"},
             {"id":"evt-9","source":"event","kind":"teleport","type":"quantum","peer":"p","from":{"name":"x"},"excerpt":"new","created_at":""}
            ],
            "open_asks":[{"id":"inb-1a2b3c4d","peer":"repow-1-1915fb4c","peer_name":"orchestrator-claude-code",
              "correlation_id":"ask-793badb3","excerpt":"Build the design?","created_at":"2026-12-01T15:11:29.366Z","question_kind":"text"}]}
            """#
        let page = try decoder.decode(ConversationPageWire.self, from: Data(json.utf8)).page
        #expect(page.zoom == .direct)
        #expect(page.older == "c2xvdA")
        let item = try #require(page.items.first)
        #expect(item.kind == .ask && item.isOpenAsk)
        #expect(item.to?.isHuman == true && !item.isFromHuman)
        #expect(item.answer?.text == "go" && item.answer?.surface == "telegram")
        #expect(item.resolution?.byName == "orchestrator-claude-code")
        #expect(item.directAnchor == "inb-1a2b3c4d")
        // The msg- id the send became (#892); an older daemon's item has none.
        #expect(item.messageId == "msg-5e6f7a8b" && page.items[1].messageId == nil)
        // A kind or type a newer daemon adds keeps the item.
        #expect(page.items.count == 2)
        #expect(page.items[1].kind == .activity && page.items[1].type == .system)
        #expect(page.openAsks.map(\.correlationId) == ["ask-793badb3"])
    }

    /// Your send whose delivery to another machine is uncertain carries it on
    /// its record (daemon #1435), so every read of the thread says so.
    @Test func `a send's uncertain delivery is on its record`() throws {
        let json = #"""
            {"peer":"remote:beta:p9","zoom":"direct","items":[
             {"id":"inb-h-4","source":"inbox","kind":"message","type":"message","peer":"remote:beta:p9",
              "from":{"peer_id":"p-human","name":"human","role":"human"},"excerpt":"hi","created_at":"","state":"sent",
              "delivery":"uncertain",
              "delivery_warning":"delivery to bob@beta is uncertain (its connection ended before it confirmed); do not resend; wait on the thread"},
             {"id":"inb-h-5","source":"inbox","kind":"message","type":"message","peer":"remote:beta:p9",
              "from":{"peer_id":"p-human","name":"human","role":"human"},"excerpt":"later","created_at":"","state":"sent"}
            ]}
            """#
        let items = try decoder.decode(ConversationPageWire.self, from: Data(json.utf8)).page.items
        #expect(items[0].deliveryCaveat?.hasPrefix("delivery to bob@beta is uncertain") == true)
        #expect(items[1].delivery == nil && items[1].deliveryCaveat == nil)
    }

    @Test func `the picker starts with every agent`() throws {
        let json = #"""
            {"conversations":[
             {"peer":"*","display_name":"Every agent","last_item_at":"2026-12-01T17:47:40Z","unread_count":3,"open_asks_count":1},
             {"peer":"repow-1-1915fb4c","display_name":"orchestrator-claude-code","role":"orchestrator","online":true,
              "last_item_at":"2026-12-01T17:47:40Z","unread_count":2,"open_asks_count":1}]}
            """#
        let rows = try decoder.decode(ConversationsWire.self, from: Data(json.utf8)).conversations.elements
        #expect(rows.first?.isEveryAgent == true)
        #expect(rows.map(\.unreadCount) == [3, 2])
        #expect(rows.last?.openAsksCount == 1)
    }

    @Test func `the fixture serves the contract's shapes`() async throws {
        let mesh = FixtureMesh()
        let rows = try await mesh.conversations().conversations
        #expect(rows.first?.isEveryAgent == true)
        let everyone = try await mesh.conversation(peer: "*", zoom: .direct, types: [], cursor: .newest, limit: 50)
        #expect(everyone.openAsks.count == rows.first?.openAsksCount)
        #expect(everyone.items.map(\.createdAt) == everyone.items.map(\.createdAt).sorted())
    }
}

@Suite struct UnloadedAsksTests {
    private func ask(_ id: String, _ peer: String, _ at: String) -> OpenAsk {
        OpenAsk(id: id, peer: peer, peerName: nil, correlationId: "c-\(id)", excerpt: id, createdAt: at, questionKind: nil)
    }

    @Test func `an open ask older than the loaded page is still shown`() {
        let asks = [
            ask("inb-9", "p-a", "2026-12-06T10:00:00Z"), ask("inb-1", "p-a", "2026-12-01T10:00:00Z"),
            ask("inb-5", "p-b", "2026-12-02T10:00:00Z"),
        ]
        let unloaded = OpenAsk.unloaded(asks, peer: "p-a", loaded: ["inb-9"])
        #expect(unloaded.map(\.id) == ["inb-1"], "loaded asks show in the thread, other agents' in theirs")
    }

    @Test func `the open pill steps through open asks oldest first and wraps`() {
        func item(_ id: String, _ kind: ConversationItem.Kind, _ state: String?) -> ConversationItem {
            ConversationItem(
                id: id, source: "inbox", kind: kind, peer: "p-a", peerName: "a", from: Party(peerId: "p-a", name: "a", role: "agent"),
                to: nil, excerpt: id, createdAt: "2026-12-01T00:00:00Z", state: state)
        }
        let items = [item("q1", .ask, "open"), item("m", .message, nil), item("q2", .ask, "answered"), item("q3", .ask, "open")]
        #expect(items.openAsks.map(\.id) == ["q1", "q3"])
        #expect(items.nextOpenAsk(after: nil)?.id == "q1")
        #expect(items.nextOpenAsk(after: "q1")?.id == "q3")
        #expect(items.nextOpenAsk(after: "q3")?.id == "q1", "past the newest, back to the oldest")
        #expect(items.nextOpenAsk(after: "gone")?.id == "q1", "an answered stop starts over")
        #expect([item("m", .message, nil)].nextOpenAsk(after: nil) == nil)
    }

    @Test func `oldest first`() {
        let asks = [ask("b", "p", "2026-12-02T00:00:00Z"), ask("a", "p", "2026-12-01T00:00:00Z")]
        #expect(OpenAsk.unloaded(asks, peer: "p", loaded: []).map(\.id) == ["a", "b"])
    }
}
