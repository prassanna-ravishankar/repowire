import Testing

@testable import RepowireKit

@Suite struct PeerNameTests {
    @Test(arguments: [
        ("orchestrator-claude-code", true, "Orchestrator"),
        ("repowire-3-claude-code", false, "Repowire 3"),
        ("torale-landing-20", false, "Torale landing 20"),
        ("design-repowire-app-icon", false, "Design repowire app icon"),
        ("backend", false, "Backend"),
        ("codex", false, "Codex"),
        ("pim_setup-codex", false, "Pim setup"),
    ])
    func `a display name reads as words`(label: String, orchestrator: Bool, expected: String) {
        #expect(PeerName.friendly(label: label, isOrchestrator: orchestrator) == expected)
    }

    @Test func `a name two agents would share is not used for either`() {
        let peers = [
            Peer.fixture(id: "a", name: "api-claude-code"),
            Peer.fixture(id: "b", name: "api-codex"),
            Peer.fixture(id: "c", name: "web-claude-code"),
        ]
        let names = PeerName.friendly(for: peers)
        #expect(names["a"] == "api-claude-code")
        #expect(names["b"] == "api-codex")
        #expect(names["c"] == "Web")
    }

    @Test func `two orchestrators keep their own names`() {
        let peers = [
            Peer.fixture(id: "a", name: "orchestrator-claude-code", role: "orchestrator"),
            Peer.fixture(id: "b", name: "review-standby", role: "orchestrator"),
        ]
        #expect(PeerName.friendly(for: peers) == ["a": "orchestrator-claude-code", "b": "review-standby"])
    }

    @Test(arguments: [("Orchestrator", "O"), ("Repowire 3", "R3"), ("Torale landing 20", "TL"), ("", "")])
    func `initials take up to two words`(name: String, expected: String) {
        #expect(PeerName.initials(name) == expected)
    }
}

extension Peer {
    fileprivate static func fixture(id: String, name: String, role: String? = nil) -> Peer {
        var peer = Peer(peerId: id, name: name, status: .online)
        peer.role = role
        return peer
    }
}
