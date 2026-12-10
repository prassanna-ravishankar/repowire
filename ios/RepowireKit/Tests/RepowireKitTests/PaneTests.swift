import Foundation
import Testing

@testable import RepowireKit

/// A peer's pane through the relay (#665): the daemon's shapes, its refusals,
/// and nothing kept on the phone.
struct PaneTests {
    private static let screen = #"""
        {"pane_id":"%3","cols":80,"rows":2,"captured_at":"2026-12-10T09:30:12.123456789Z","text":"\u001b[32mok\u001b[0m\n$ ","redacted":2}
        """#

    @Test func `a snapshot is read on the agent's machine, as the daemon shapes it`() async throws {
        let api = StubProtocol.api("pane.test") { _ in (200, Data(Self.screen.utf8)) }
        let capture = try await api.pane(peerId: "p-1", machine: "build-box")
        #expect(capture.paneId == "%3")
        #expect(capture.redacted == 2)
        #expect(capture.capturedDate != nil)
        #expect(capture.screen.lines.map { String($0.characters) } == ["ok", "$ "])
        let request = try #require(StubProtocol.requests("pane.test").first)
        #expect(request.url?.path() == "/peers/p-1/pane")
        #expect(request.value(forHTTPHeaderField: "X-Repowire-Machine") == "build-box")
    }

    @Test func `a daemon before redaction says nothing hidden, not zero`() async throws {
        let api = StubProtocol.api("pane-old.test") { _ in
            (200, Data(#"{"pane_id":"%3","cols":4,"rows":1,"captured_at":"2026-12-10T09:30:12Z","text":"ok"}"#.utf8))
        }
        #expect(try await api.pane(peerId: "p-1", machine: nil).redacted == nil)
    }

    @Test func `a refused view says why, and the relay's own errors stay as they are`() async throws {
        let refused = StubProtocol.api("pane-refused.test") { _ in
            (409, Data(#"{"error":"agent_not_in_pane","hint":"The peer's agent is not running in its pane any more."}"#.utf8))
        }
        await #expect(
            throws: PaneRefusal(error: "agent_not_in_pane", hint: "The peer's agent is not running in its pane any more.")
        ) { try await refused.pane(peerId: "p-1", machine: nil) }

        let unauthorized = StubProtocol.api("pane-401.test") { _ in (401, Data(#"{"detail":"bad key"}"#.utf8)) }
        await #expect(throws: MeshError.unauthorized) { try await unauthorized.pane(peerId: "p-1", machine: nil) }
        await #expect(throws: MeshError.invalidURL) { try await unauthorized.pane(peerId: "..", machine: nil) }
    }

    @Test func `the stream yields each screen and ends with the daemon's refusal`() async throws {
        let body =
            "data: \(Self.screen)\n\n: keepalive\n\ndata: {\"error\":\"pane_not_live\",\"hint\":\"The peer's pane is no longer open in tmux.\"}\n\n"
        let api = StubProtocol.api("pane-stream.test") { _ in (200, Data(body.utf8)) }
        var screens: [PaneCapture] = []
        await #expect(throws: PaneRefusal(error: "pane_not_live", hint: "The peer's pane is no longer open in tmux.")) {
            for try await capture in api.paneStream(peerId: "p-1", machine: "build-box") { screens.append(capture) }
        }
        #expect(screens.map(\.paneId) == ["%3"])
        let request = try #require(StubProtocol.requests("pane-stream.test").first)
        #expect(request.url?.path() == "/peers/p-1/pane/stream")
        #expect(request.value(forHTTPHeaderField: "Accept") == "text/event-stream")
        #expect(request.value(forHTTPHeaderField: "X-Repowire-Machine") == "build-box")
    }

    @Test func `a stream refused before it starts says why`() async throws {
        let api = StubProtocol.api("pane-busy.test") { _ in
            (429, Data(#"{"error":"too_many_viewers","hint":"At most 8 pane views can be open at once."}"#.utf8))
        }
        await #expect(throws: PaneRefusal(error: "too_many_viewers", hint: "At most 8 pane views can be open at once.")) {
            for try await _ in api.paneStream(peerId: "p-1", machine: nil) {}
        }
    }

    @Test func `a pane is read with no cache, cookie or credential store`() {
        let api = StubProtocol.api("pane-store.test") { _ in (200, Data()) }
        let config = api.paneSession().configuration
        #expect(config.urlCache == nil)
        #expect(config.httpCookieStorage == nil)
        #expect(config.urlCredentialStorage == nil)
        #expect(config.requestCachePolicy == .reloadIgnoringLocalAndRemoteCacheData)
    }
}
