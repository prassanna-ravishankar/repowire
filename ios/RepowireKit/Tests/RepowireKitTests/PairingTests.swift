import Foundation
import Testing

@testable import RepowireKit

/// The relay's pairing contract (#1143, relay #1154).
@Suite struct PairingTests {
    @Test func `a typed code ignores case, dashes and spaces, and reads O, I and L as digits`() throws {
        let code = try #require(PairingCode("abcde-fgh0l"))
        #expect(code.symbols == "ABCDEFGH01")
        #expect(code.display == "ABCDE-FGH01")
        #expect(code.relay == nil)
        #expect(PairingCode(" o1i2l 34567 ")?.symbols == "0112134567")
    }

    @Test(arguments: ["ABCDE-FGH0", "ABCDE-FGH0123", "ABCDE-FGHU1", "", "rw_abcdefghij"])
    func `anything but ten Crockford symbols is no code`(raw: String) {
        #expect(PairingCode(raw) == nil)
    }

    @Test func `a scanned payload names its relay`() throws {
        let code = try #require(PairingCode("repowire-pair:v1?relay=https://relay.example.com&code=ABCDE-FGH01"))
        #expect(code.symbols == "ABCDEFGH01")
        #expect(code.relay == URL(string: "https://relay.example.com"))
        #expect(PairingCode("repowire-pair:v2?relay=https://relay.example.com&code=ABCDE-FGH01") == nil)
        #expect(PairingCode("repowire-pair:v1?code=ABCDE-FGH01") == nil)
    }

    private func pairing(_ host: String, _ handler: @escaping (URLRequest) -> (Int, Data)) -> (RelayPairing, URL) {
        let api = StubProtocol.api(host, handler)
        return (RelayPairing(session: api.session), api.baseURL)
    }

    private func body(_ request: URLRequest) -> [String: Any] {
        (request.httpBody.flatMap { try? JSONSerialization.jsonObject(with: $0) } as? [String: Any]) ?? [:]
    }

    @Test func `a claim sends the code and the device's name, with no key, and keeps the secret`() async throws {
        let (pairing, relay) = pairing("pair-claim.test") { _ in
            (200, Data(#"{"state":"claimed","claim_secret":"pc_s1","expires_at":"2026-12-09T12:05:00Z"}"#.utf8))
        }
        let claim = try await pairing.claim(try #require(PairingCode("ABCDE-FGH01")), relay: relay, deviceName: "Prass's iPhone")
        #expect(claim.secret == "pc_s1")
        #expect(claim.expiresAt != nil)
        let sent = try #require(StubProtocol.requests("pair-claim.test").last)
        #expect(sent.url?.path() == "/api/v1/pair/claim")
        #expect(sent.value(forHTTPHeaderField: "X-API-Key") == nil && sent.value(forHTTPHeaderField: "Authorization") == nil)
        #expect(body(sent)["code"] as? String == "ABCDEFGH01")
        #expect(body(sent)["device_name"] as? String == "Prass's iPhone")
    }

    @Test(arguments: [(404, PairingFailure.invalidCode), (429, PairingFailure.tooManyTries), (503, PairingFailure.cannotPair("no state"))])
    func `a refused claim says why`(status: Int, failure: PairingFailure) async throws {
        let (pairing, relay) = pairing("pair-refused-\(status).test") { _ in (status, Data(#"{"detail":"no state"}"#.utf8)) }
        await #expect(throws: failure) {
            try await pairing.claim(try #require(PairingCode("ABCDE-FGH01")), relay: relay, deviceName: "iPhone")
        }
    }

    @Test func `a collect waits, then gives the key once`() async throws {
        nonisolated(unsafe) var calls = 0
        let (pairing, relay) = pairing("pair-collect.test") { _ in
            calls += 1
            return calls == 1
                ? (200, Data(#"{"state":"claimed","expires_at":"2026-12-09T12:05:00Z"}"#.utf8))
                : (200, Data(#"{"state":"collected","api_key":"rw_device_key","key_id":"dk_1"}"#.utf8))
        }
        let claim = PairingClaim(relay: relay, secret: "pc_s1", expiresAt: nil)
        #expect(try await pairing.collect(claim) == .waiting)
        #expect(try await pairing.collect(claim) == .collected(key: "rw_device_key", keyId: "dk_1"))
        let sent = try #require(StubProtocol.requests("pair-collect.test").last)
        #expect(sent.url?.path() == "/api/v1/pair/collect")
        #expect(body(sent)["claim_secret"] as? String == "pc_s1")
        #expect(body(sent)["wait"] as? Int == 55)
    }

    @Test(arguments: ["denied", "expired", "cancelled", "collected"])
    func `an ended pairing says how it ended`(state: String) async throws {
        let (pairing, relay) = pairing("pair-gone-\(state).test") { _ in (410, Data(#"{"state":"\#(state)","detail":"gone"}"#.utf8)) }
        await #expect(throws: PairingFailure.ended(state)) {
            try await pairing.collect(PairingClaim(relay: relay, secret: "pc_s1", expiresAt: nil))
        }
        #expect(PairingFailure.ended(state).errorDescription?.isEmpty == false)
    }

    @Test func `signing out revokes the device's own key`() async throws {
        let api = StubProtocol.api("pair-revoke.test") { _ in (200, Data(#"{"revoked":1,"push_tokens_dropped":1}"#.utf8)) }
        try await api.revokeDevice(keyId: "dk_1")
        let sent = try #require(StubProtocol.requests("pair-revoke.test").last)
        #expect(sent.httpMethod == "DELETE")
        #expect(sent.url?.path() == "/api/v1/devices/dk_1")
        #expect(sent.value(forHTTPHeaderField: "X-API-Key") == "rw_test_key_123")
    }

    @Test func `with a cue, the fixture's computer answers only on it, past its clock`() async {
        let cue = FixtureCue()
        let pairing = FixturePairing(cue: cue)
        let claim = PairingClaim(relay: URL(string: "https://relay.example.com")!, secret: "pc_DENYD00000", expiresAt: .now)
        let start = ContinuousClock.now
        Task {
            try await Task.sleep(for: .seconds(2))
            await cue.fire()
        }
        await #expect(throws: PairingFailure.ended("denied")) { try await pairing.collect(claim) }
        #expect(ContinuousClock.now - start >= .seconds(2))
    }

    @Test func `a cue that comes before the wait is kept for it`() async {
        let cue = FixtureCue()
        await cue.fire()
        await cue.wait()
    }
}
