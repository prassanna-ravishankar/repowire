import Testing

@testable import RepowireKit

@Suite struct PeerNameTests {
    @Test(arguments: [("Orchestrator", "O"), ("Repowire 3", "R3"), ("Torale landing 20", "TL"), ("", "")])
    func `initials take up to two words`(name: String, expected: String) {
        #expect(PeerName.initials(name) == expected)
    }
}
