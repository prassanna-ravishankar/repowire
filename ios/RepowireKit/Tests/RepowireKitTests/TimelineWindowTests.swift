import Foundation
import Testing

@testable import RepowireKit

/// The agent screen's paging (#986), as the web's `useTimeline` keeps it.
struct TimelineWindowTests {
    private func item(_ index: Int) -> RecallItem {
        RecallItem(
            id: "history:s:\(index)", kind: "turn", source: "history", timestamp: nil, sessionId: "s", turnId: "\(index)",
            role: "assistant", text: "step \(index)", toolCalls: nil, eventIds: nil, provenance: nil)
    }

    private func page(_ range: ClosedRange<Int>, older: String?) -> TimelinePage {
        TimelinePage(items: range.map(item), nextBefore: older)
    }

    private func ids(_ window: TimelineWindow) -> [String] { window.items.map(\.id) }

    @Test func olderPageGoesAboveAndDeepensTheReread() {
        var window = TimelineWindow()
        window.reread(page(30...129, older: "c30"))
        #expect(window.readLimit == 100)
        window.prepend(page(0...29, older: nil))
        #expect(ids(window) == (0...129).map { item($0).id })
        #expect(window.older == nil)
        #expect(window.readLimit == 130)
    }

    @Test func newWorkKeepsPagedInRowsAndTheirCursor() {
        var window = TimelineWindow()
        window.reread(page(30...129, older: "c30"))
        window.prepend(page(10...29, older: "c10"))
        // Two new turns push a 120-item read's window forward by two.
        window.reread(page(12...131, older: "c12"))
        #expect(ids(window) == (10...131).map { item($0).id })
        #expect(Set(ids(window)).count == window.items.count)
        #expect(window.older == "c10")
    }

    @Test func aReadThatReachesTheStartReplacesTheWindow() {
        var window = TimelineWindow()
        window.reread(page(30...129, older: "c30"))
        window.prepend(page(0...29, older: nil))
        window.reread(page(0...131, older: nil))
        #expect(ids(window) == (0...131).map { item($0).id })
        #expect(window.older == nil)
    }

    @Test func aWindowThatMovedPastEverythingLoadedStartsOver() {
        var window = TimelineWindow()
        window.reread(page(0...99, older: "c0"))
        window.reread(page(200...299, older: "c200"))
        #expect(ids(window) == (200...299).map { item($0).id })
        #expect(window.older == "c200")
    }

    @Test func anOlderPageSkipsRowsAlreadyLoaded() {
        var window = TimelineWindow()
        window.reread(page(30...129, older: "c30"))
        window.prepend(page(20...31, older: "c20"))
        #expect(ids(window) == (20...129).map { item($0).id })
    }

    @Test func theReadLimitStopsAtTheDaemonsCeiling() {
        var window = TimelineWindow()
        window.reread(page(0...99, older: "a"))
        for start in stride(from: -100, through: -600, by: -100) {
            window.prepend(page(start...(start + 99), older: "b"))
        }
        #expect(window.items.count == 700)
        #expect(window.readLimit == TimelineWindow.most)
    }

    @Test func timelineDecodesNextBefore() throws {
        let json = #"{"items":[{"id":"history:s:1","kind":"turn","source":"history","text":"hi","role":"user"}],"next_before":"abc"}"#
        let page = try RelayAPI.decoder.decode(TimelinePage.self, from: Data(json.utf8))
        #expect(page.items?.first?.turn.role == "user")
        #expect(page.nextBefore == "abc")
        let end = try RelayAPI.decoder.decode(TimelinePage.self, from: Data(#"{"items":[],"next_before":null}"#.utf8))
        #expect(end.nextBefore == nil)
    }

    @Test func timelineAsksAroundATurn() async throws {
        let api = StubProtocol.api("timeline-around.test") { _ in (200, Data(#"{"items":[],"next_before":null}"#.utf8)) }
        _ = try await api.timeline(peerId: "p-gpu", limit: 100, before: nil, around: "s1:a7", machine: nil)
        let request = try #require(StubProtocol.requests("timeline-around.test").first)
        let url = try #require(request.url)
        let parameters = try #require(URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems)
        #expect(parameters.first { $0.name == "around" }?.value == "s1:a7")
        #expect(parameters.first { $0.name == "before" } == nil)
    }

    /// Around a turn: from five items before it to the newest, at least a
    /// page, with a cursor for what is older; a turn it doesn't hold is a 404.
    @Test func theFixtureReadsAroundATurnAsTheDaemonDoes() async throws {
        let mesh = FixtureMesh(longWork: true)
        let all = try #require(try await mesh.timeline(peerId: "p-backend", limit: 500, before: nil, machine: nil).items)
        try #require(all.count > 13)
        let target = all[all.count - 8]
        let anchor = "\(target.sessionId ?? ""):\(target.turnId ?? "")"
        let page = try await mesh.timeline(peerId: "p-backend", limit: 2, before: nil, around: anchor, machine: nil)
        #expect(page.items?.first?.id == all[all.count - 13].id)
        #expect(page.items?.last?.id == all.last?.id)
        #expect(page.nextBefore == all[all.count - 13].id)
        await #expect(throws: MeshError.self) {
            try await mesh.timeline(peerId: "p-backend", limit: 2, before: nil, around: "nope:0", machine: nil)
        }
    }

    @Test func timelineAsksTheOwningMachineWithTheCursor() async throws {
        let api = StubProtocol.api("timeline-route.test") { _ in (200, Data(#"{"items":[],"next_before":null}"#.utf8)) }
        _ = try await api.timeline(peerId: "p-gpu", limit: 120, before: "a+b/=", machine: "build-box")
        let request = try #require(StubProtocol.requests("timeline-route.test").first)
        #expect(request.url?.path == "/peers/p-gpu/timeline")
        let url = try #require(request.url)
        let parameters = try #require(URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems)
        #expect(parameters.first { $0.name == "limit" }?.value == "120")
        #expect(parameters.first { $0.name == "before" }?.value == "a+b/=")
        #expect(request.value(forHTTPHeaderField: "X-Repowire-Machine") == "build-box")
        await #expect(throws: MeshError.invalidURL) { try await api.timeline(peerId: "../x", limit: 1, before: nil, machine: nil) }
    }

    @Test func fixturePagesWithoutOverlapAndRefusesABadCursor() async throws {
        let mesh = FixtureMesh(longWork: true)
        var seen: [String] = []
        var cursor: String?
        repeat {
            let page = try await mesh.timeline(peerId: "p-backend", limit: 50, before: cursor, machine: nil)
            seen = (page.items ?? []).map(\.id) + seen
            cursor = page.nextBefore
        } while cursor != nil
        #expect(seen.count == Set(seen).count)
        #expect(seen.count > 130)
        await #expect(throws: MeshError.self) {
            try await mesh.timeline(peerId: "p-backend", limit: 50, before: "not-a-cursor", machine: nil)
        }
    }
}
