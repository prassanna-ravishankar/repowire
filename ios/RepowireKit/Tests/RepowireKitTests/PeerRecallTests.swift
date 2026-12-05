import Foundation
import Testing

@testable import RepowireKit

@Suite struct PeerRecallTests {
    private func decode(_ text: String) throws -> PeerRecallPage {
        try RelayAPI.decoder.decode(PeerRecallPage.self, from: Data(text.utf8))
    }

    @Test func `recall sends exact canonical peer and encoded query to the owning machine`() async throws {
        let body = #"{"peer_id":"p-gpu","history_status":"available","history_backend":"codex","results":[]}"#
        let api = StubProtocol.api("recall-route.test") { _ in (200, Data(body.utf8)) }
        let query = "café / 修正 & a+b?"
        _ = try await api.searchPeerTimeline(peerId: "p-gpu", query: query, sessionId: "session:one", machine: .remote("build-box"))
        let request = try #require(StubProtocol.requests("recall-route.test").first)
        #expect(request.url?.path == "/peers/p-gpu/timeline/search")
        let url = try #require(request.url)
        let parameters = try #require(URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems)
        #expect(parameters.first { $0.name == "q" }?.value == query)
        #expect(parameters.first { $0.name == "session_id" }?.value == "session:one")
        #expect(parameters.first { $0.name == "limit" }?.value == "20")
        #expect(request.value(forHTTPHeaderField: "X-Repowire-Machine") == "build-box")
        #expect(request.value(forHTTPHeaderField: "X-API-Key") == "rw_test_key_123")
        _ = try await api.peerTimeline(peerId: "p-gpu", sessionId: nil, machine: .home)
        let home = try #require(StubProtocol.requests("recall-route.test").last)
        #expect(home.url?.path == "/peers/p-gpu/timeline")
        #expect(home.value(forHTTPHeaderField: "X-Repowire-Machine") == nil)
    }

    @Test func `requested echoes and absent metadata do not establish a confirmed binding`() throws {
        let echoed = try decode(#"{"peer_id":"p","session_id":"s","runtime_session_id":"s","history_backend":"codex","items":[]}"#)
        #expect(echoed.confirmedBinding == nil)
        let unknown = try decode(
            #"{"peer_id":"p","items":[{"id":"history:s:t","kind":"turn","source":"history","session_id":"s","text":"known item session"}]}"#
        )
        #expect(unknown.confirmedBinding == nil)
        let known = try decode(
            #"{"peer_id":"p","repowire_session_id":"binding","runtime_session_id":"s","history_backend":"codex","binding_status":"active","items":[]}"#
        )
        let binding = try #require(known.confirmedBinding)
        let changed = try decode(
            #"{"peer_id":"p","session_id":"s","repowire_session_id":"other-binding","runtime_session_id":"s","history_backend":"codex","items":[]}"#
        )
        #expect(throws: RecallFailure.scopeChanged) { try changed.validate(peerId: "p", binding: binding) }
        #expect(throws: RecallFailure.scopeChanged) { try known.validate(peerId: "other-peer", binding: nil) }
    }

    @Test func `degraded zero is not complete no-match and unknown status stays visible`() throws {
        let limited = try decode(
            #"{"peer_id":"p","history_status":"unavailable","history_message":"History missing","degraded":true,"results":[]}"#)
        #expect(limited.availabilityNote == "History missing")
        let future = try decode(#"{"peer_id":"p","history_status":"future-state","results":[]}"#)
        #expect(future.availabilityNote != nil)
        let complete = try decode(#"{"peer_id":"p","history_status":"available","degraded":false,"results":[]}"#)
        #expect(complete.availabilityNote == nil)
    }

    @Test func `duplicate IDs fail and evolved same-ID payload cannot borrow captured neighbors`() throws {
        let page = try decode(
            #"{"peer_id":"p","items":[{"id":"same","kind":"turn","source":"history","session_id":"s","turn_id":"t","text":"first snapshot"}]}"#
        )
        let item = try #require(page.items?.first)
        #expect(page.capturedContext(for: item)?.count == 1)
        var changed = item
        changed.text = "changed delta payload"
        #expect(page.capturedContext(for: changed) == nil)
        changed = item
        changed.sessionId = "other-session"
        #expect(page.capturedContext(for: changed) == nil)
        var duplicate = page
        duplicate.items = [item, item]
        #expect(throws: RecallFailure.ambiguousItems) { try duplicate.validate(peerId: "p", binding: nil) }
    }

    @Test func `fixture same-name machines preserve exact body scope and context limits`() async throws {
        let mesh = FixtureMesh(recallFixture: .available)
        let home = try await mesh.searchPeerTimeline(peerId: "p-orch", query: "café", sessionId: nil, machine: .home)
        let remote = try await mesh.searchPeerTimeline(peerId: "p-gpu", query: "café", sessionId: nil, machine: .remote("build-box"))
        #expect(home.results?.first?.id == remote.results?.first?.id)
        #expect(home.results?.first?.item.text.contains("studio") == true)
        #expect(remote.results?.first?.item.text.contains("build-box") == true)
        let recent = try await mesh.peerTimeline(peerId: "p-gpu", sessionId: nil, machine: .remote("build-box"))
        #expect(recent.capturedContext(for: try #require(remote.results?.first?.item)) == nil)
        #expect(recent.capturedContext(for: try #require(remote.results?.last?.item))?.count == 3)
        let replaced = FixtureMesh(recallFixture: .sessionChanged)
        let initial = try await replaced.peerTimeline(peerId: "p-orch", sessionId: nil, machine: .home)
        let response = try await replaced.searchPeerTimeline(
            peerId: "p-orch", query: "Recall", sessionId: initial.confirmedBinding?.runtime, machine: .home)
        #expect(throws: RecallFailure.scopeChanged) { try response.validate(peerId: "p-orch", binding: initial.confirmedBinding) }
    }

    @Test func `transport failures never become successful empty recall`() async throws {
        let api = StubProtocol.api("recall-missing.test") { _ in (404, Data(#"{"error":"Peer not found"}"#.utf8)) }
        await #expect(throws: MeshError.self) { try await api.peerTimeline(peerId: "removed", sessionId: nil, machine: .home) }
        let mesh = FixtureMesh(recallFixture: .offline)
        await #expect(throws: MeshError.machineOffline("build-box")) {
            try await mesh.peerTimeline(peerId: "p-gpu", sessionId: nil, machine: .remote("build-box"))
        }
    }
    @Test func `retired and unknown binding statuses are identity snapshots not confirmed current sessions`() throws {
        for status in ["detached", "resumable", "archived", "lost", "superseded", "future-state"] {
            let body =
                "{\"peer_id\":\"p\",\"repowire_session_id\":\"b\",\"runtime_session_id\":\"s\",\"history_backend\":\"codex\",\"binding_status\":\"\(status)\",\"items\":[]}"
            #expect(try decode(body).confirmedBinding == nil)
        }
        let mismatch = try decode(#"{"peer_id":"p","query":"other","results":[]}"#)
        #expect(throws: RecallFailure.scopeChanged) { try mismatch.validate(peerId: "p", binding: nil, query: "expected") }
    }

    @Test func `canonical peer paths cannot escape one segment`() async throws {
        let api = StubProtocol.api("recall-segment.test") { _ in (500, Data()) }
        for id in ["../other", "p/other", "p%2Fother", "p?x=1", "p#fragment"] {
            await #expect(throws: MeshError.invalidURL) { try await api.peerTimeline(peerId: id, sessionId: nil, machine: .home) }
        }
        #expect(StubProtocol.requests("recall-segment.test").isEmpty)
    }

    @MainActor @Test func `a delayed old-account read cannot publish after identical identities reconnect`() async throws {
        let gate = DelayedRecallRead()
        var connection: UInt64 = 1
        let response = try decode(#"{"peer_id":"same-peer","history_status":"available","items":[]}"#)
        let read = Task {
            try await RecallConnectionRead.perform(
                generation: connection, currentGeneration: { connection },
                operation: {
                    await gate.wait()
                    return response
                })
        }
        await gate.untilStarted()
        // Sign-out/attach advance the model's generation even if the new
        // account has the exact same peer and machine strings.
        connection = 3
        await gate.finish()
        await #expect(throws: RecallFailure.scopeChanged) { try await read.value }
        let current = try await RecallConnectionRead.perform(
            generation: connection, currentGeneration: { connection }, operation: { response })
        #expect(current.peerId == "same-peer")
    }

}

private actor DelayedRecallRead {
    private var held: CheckedContinuation<Void, Never>?
    private var started: CheckedContinuation<Void, Never>?
    func wait() async {
        await withCheckedContinuation { continuation in
            held = continuation
            started?.resume()
            started = nil
        }
    }
    func untilStarted() async {
        if held != nil { return }
        await withCheckedContinuation { started = $0 }
    }
    func finish() {
        held?.resume()
        held = nil
    }
}
