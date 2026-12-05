import Foundation
import Testing

@testable import RepowireKit

/// Synthetic daemon14651 source-contract examples, not provider recordings.
@Suite struct RuntimeActivityTests {
    private func event(
        _ phase: String = "started", subject: String = "subject", exit: Int? = nil,
        status: String? = nil, marker: Bool = false, output: String? = nil
    ) throws -> MeshEvent {
        let ended = phase == "completed"
        let status = status ?? (ended ? "completed" : "inProgress")
        let outcome =
            marker
            ? "unknown"
            : status == "declined"
                ? "declined" : status == "failed" || exit.map({ $0 != 0 }) == true ? "failed" : exit == 0 ? "succeeded" : "unknown"
        var root: [String: Any] = [
            "id": "event-\(subject)-\(phase)" + (marker ? "-conflict" : ""), "type": "runtime_activity",
            "timestamp": "2026-12-05T14:00:00Z",
            "peer_id": "peer", "session_id": "durable", "version": 1, "family": "tool", "kind": "command", "subject_id": subject,
            "runtime_session_id": "runtime", "repowire_session_id": "durable", "turn_id": "turn",
            "authority": marker ? "daemon_recorded" : "bridge_observed", "coverage": "partial", "freshness": "last_observed",
            "state": ["lifecycle": marker ? "unknown" : ended ? "ended" : "running", "outcome": outcome, "conflict": marker],
        ]
        if marker {
            root["conflict_phase"] = phase
        } else {
            root["observation"] = [
                "type": "activity_observation", "profile": "codex-command-0.172.0-v1", "runtime_session_id": "runtime",
                "turn_id": "turn", "item_id": "item", "phase": phase, "status": status, "command": "printf fixture",
                "output": output as Any? ?? NSNull(), "exit_code": exit as Any? ?? NSNull(),
                "command_truncated": false, "output_truncated": false,
            ]
        }
        return try RelayAPI.decoder.decode(ReceivedMeshEvent.self, from: JSONSerialization.data(withJSONObject: root)).event
    }
    private func scope(machine: String? = nil, generation: UInt64 = 1) -> ActivityReadScope {
        ActivityReadScope(generation: generation, machine: machine, peerId: "peer", binding: .init(durable: "durable", runtime: "runtime"))
    }

    @Test func `decoder isolates malformed and future typed payloads without losing legacy events or cursor`() throws {
        let raw =
            #"[{"id":"legacy","type":"chat_turn","timestamp":"2026-12-05T14:00:00Z","text":"Still here"},{"id":"future","type":"runtime_activity","timestamp":"2026-12-05T14:00:01Z","family":"new-family","version":99} ,{"id":"after","type":"peer_status","timestamp":"2026-12-05T14:00:02Z"}]"#
        let decoded = try RelayAPI.decoder.decode(Lossy<ReceivedMeshEvent>.self, from: Data(raw.utf8)).elements.map(\.event)
        #expect(decoded.map(\.id) == ["legacy", "future", "after"])
        #expect(decoded[1].runtimeActivity == nil)
        let batch = ActivityEventBatch(Array(decoded.prefix(2)))
        #expect(batch.cursor == "future")
        #expect(batch.legacy.map(\.id) == ["legacy"])
        #expect(batch.typed.map(\.id) == ["future"])
    }

    @Test(arguments: [(0, "completed", "succeeded"), (4, "completed", "failed"), (0, "declined", "declined"), (0, "failed", "failed")])
    func `explicit result facts keep lifecycle separate from outcome`(exit: Int, status: String, expected: String) throws {
        var window = ActivityWindow()
        window.ingest(try event("completed", exit: exit, status: status), scope: scope())
        let row = try #require(window.rows(for: scope()).first)
        #expect(row.state.lifecycle == "ended")
        #expect(row.state.outcome == expected)
    }

    @Test func `completion with no exit remains unknown and late start cannot reopen`() throws {
        var window = ActivityWindow()
        let end = try event("completed", output: "")
        window.ingest(end, scope: scope())
        window.ingest(try event(), scope: scope())
        window.ingest(end, scope: scope())
        #expect(window.rows(for: scope()).count == 1)
        let row = try #require(window.rows(for: scope()).first)
        #expect(row.state == CommandActivityState(lifecycle: "ended", outcome: "unknown", conflict: false))
        #expect(row.observation?.commandValue?.output == "")
        #expect(row.observation?.commandValue?.exitCode == nil)
    }

    @Test func `references-only conflicts stay unknown in every replay order`() throws {
        let start = try event()
        let end = try event("completed", exit: 0)
        let marker = try event("completed", marker: true)
        for sequence in [[marker, start, end], [start, marker, end], [start, end, marker]] {
            var window = ActivityWindow()
            for value in sequence { window.ingest(value, scope: scope()) }
            let row = try #require(window.rows(for: scope()).first)
            #expect(row.state.lifecycle == "ended")
            #expect(row.state.outcome == "unknown")
            #expect(row.state.conflict)
        }
        var markerOnly = ActivityWindow()
        markerOnly.ingest(marker, scope: scope())
        #expect(markerOnly.rows(for: scope()).first?.observation == nil)
    }

    @Test func `daemon conflict markers require unknown states and a valid phase`() throws {
        let original = try event("completed", marker: true)
        let marker = try #require(original.runtimeActivity)
        for lifecycle in ["running", "ended"] {
            var invalid = marker
            invalid.state.lifecycle = lifecycle
            #expect(!invalid.supported)
        }
        for outcome in ["succeeded", "failed", "declined"] {
            var invalid = marker
            invalid.state.outcome = outcome
            #expect(!invalid.supported)
        }
        for phase in [nil, "", "future"] as [String?] {
            var invalid = marker
            invalid.conflictPhase = phase
            #expect(!invalid.supported)
        }
    }

    @Test func `many inconsistent repeats create bounded local evidence without daemon event fabrication`() throws {
        var window = ActivityWindow(observationLimit: 1)
        let original = try event("completed", exit: 0)
        window.ingest(original, scope: scope())
        for index in 1...100 {
            var conflicting = original
            if var observation = conflicting.runtimeActivity?.observation?.commandValue {
                observation.command = "different \(index)"
                conflicting.runtimeActivity?.observation = .command(observation)
            }
            window.ingest(conflicting, scope: scope())
        }
        let row = try #require(window.rows(for: scope()).first)
        #expect(row.state.conflict && row.localConflict && row.state.outcome == "unknown")
        #expect(row.observation?.commandValue?.command == "printf fixture")
        #expect(!window.clipped)
    }

    @Test func `eviction followed by a late terminal cannot resurrect clean success`() throws {
        var window = ActivityWindow(subjectLimit: 1)
        window.ingest(try event("completed", marker: true), scope: scope())
        window.ingest(try event(subject: "other"), scope: scope())
        window.ingest(try event("completed", exit: 0), scope: scope())
        let row = try #require(window.rows(for: scope()).first)
        #expect(row.state.lifecycle == "ended" && row.state.outcome == "unknown" && row.clippedUncertainty)
        window.remove(scope: scope())
        window.ingest(try event("completed", exit: 0), scope: scope())
        #expect(window.rows(for: scope()).first?.state.outcome == "succeeded")
    }

    @Test func `same IDs on different machine or account scopes never merge`() throws {
        var window = ActivityWindow()
        window.ingest(try event(), scope: scope())
        window.ingest(try event("completed", exit: 0), scope: scope(machine: "remote"))
        #expect(window.rows(for: scope()).first?.state.lifecycle == "running")
        #expect(window.rows(for: scope(machine: "remote")).first?.state.lifecycle == "ended")
        #expect(window.rows(for: scope(generation: 2)).isEmpty)
    }

    @Test func `whole-subject eviction cannot leave a success after discarding its conflict`() throws {
        var window = ActivityWindow(subjectLimit: 1)
        window.ingest(try event("completed", exit: 0), scope: scope())
        window.ingest(try event("completed", marker: true), scope: scope())
        window.ingest(try event(subject: "new"), scope: scope())
        #expect(window.clipped)
        #expect(window.rows(for: scope()).map(\.id.subject) == ["new"])
        var tiny = ActivityWindow(byteLimit: 10)
        tiny.ingest(try event(), scope: scope())
        #expect(tiny.rows(for: scope()).isEmpty && tiny.clipped)
    }

    @Test func `empty-turn binding metadata works while inactive or absent metadata never confirms`() {
        var page = TranscriptPage(turns: [], nextBefore: nil, repowireSessionId: "durable")
        #expect(page.activityBinding == nil)
        page.runtimeSessionId = "runtime"
        page.historyBackend = "codex"
        page.bindingStatus = "active"
        #expect(page.activityBinding == ActivityBinding(durable: "durable", runtime: "runtime"))
        for status in ["detached", "superseded", "future"] {
            page.bindingStatus = status
            #expect(page.activityBinding == nil)
        }
    }

    @MainActor @Test func `held authenticated reads fail closed across account replacement`() async throws {
        let held = HeldActivityRead()
        var generation: UInt64 = 1
        let response = Task {
            try await ActivityReadGuard.read(
                generation: generation, currentGeneration: { generation },
                operation: {
                    await held.wait()
                    return [try event()]
                })
        }
        await held.started()
        generation = 2
        await held.release()
        await #expect(throws: ActivityReadChanged.self) { try await response.value }
    }

    @Test func `owning-machine retained read decodes typed data and preserves cursor without legacy reload entries`() async throws {
        let original = try event()
        let encoder = JSONEncoder()
        encoder.keyEncodingStrategy = .convertToSnakeCase
        let activity = try #require(original.runtimeActivity)
        let encoded = try encoder.encode(activity)
        var root = try #require(JSONSerialization.jsonObject(with: encoded) as? [String: Any])
        root["id"] = original.id
        root["type"] = original.type
        root["timestamp"] = original.timestamp
        let data = try JSONSerialization.data(withJSONObject: [root])
        let api = StubProtocol.api("activity-read.test") { _ in (200, data) }
        let received = try await api.events(since: "old-cursor", machine: "build-box")
        let request = try #require(StubProtocol.requests("activity-read.test").first)
        #expect(request.value(forHTTPHeaderField: "X-Repowire-Machine") == "build-box")
        #expect(request.url?.path == "/events")
        let url = try #require(request.url)
        #expect(URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems?.first?.value == "old-cursor")
        let batch = ActivityEventBatch(received)
        #expect(batch.cursor == original.id && batch.legacy.isEmpty && batch.typed.count == 1)
        #expect(received.first?.runtimeActivity != nil)
    }

    @Test func `oversized provided output is not admitted but its ordinary event survives`() throws {
        let value = try event("completed", exit: 0, output: String(repeating: "x", count: 16385))
        #expect(value.type == "runtime_activity" && !value.id.isEmpty)
        #expect(value.runtimeActivity == nil)
        #expect(ActivityEventBatch([value]).cursor == value.id)
    }

    @MainActor @Test func `a completed transcript snapshot cannot install a binding after a later suspension changes account`() async throws
    {
        var generation: UInt64 = 1
        let captured = generation
        var page = TranscriptPage(turns: [], nextBefore: nil, repowireSessionId: "old-durable")
        page.runtimeSessionId = "old-runtime"
        page.historyBackend = "codex"
        page.bindingStatus = "active"
        let returned = try await ActivityReadGuard.read(generation: captured, currentGeneration: { generation }, operation: { page })
        #expect(returned.activityBinding != nil)
        // The read has already completed. This is the later landing/handoff
        // boundary, not another check inside the network operation.
        generation = 2
        #expect(throws: ActivityReadChanged.self) {
            try ActivityReadGuard.requireCurrent(generation: captured, currentGeneration: generation)
        }
    }

    @Test func `retained read failure is explicit and an intentional later retry can recover`() async throws {
        let mesh = FixtureMesh(commandActivityFixture: .readUnavailable)
        await #expect(throws: MeshError.self) { try await mesh.events(since: nil, machine: nil) }
        let retry = try await mesh.events(since: nil, machine: nil)
        #expect(retry.contains { $0.runtimeActivity != nil })
    }

    @Test func `fixture tool-only transcript carries independent binding and retained command events`() async throws {
        let mesh = FixtureMesh(commandActivityFixture: .conflict)
        let transcript = try await mesh.transcript(peerId: "p-orch", limit: 50, before: nil)
        #expect(transcript.turns.isEmpty && transcript.activityBinding != nil)
        let events = try await mesh.events(since: nil, machine: nil)
        #expect(events.filter { $0.runtimeActivity != nil }.count == 3)
    }
}

private actor HeldActivityRead {
    private var pending: CheckedContinuation<Void, Never>?
    private var waiting: CheckedContinuation<Void, Never>?
    func wait() async {
        await withCheckedContinuation {
            pending = $0
            waiting?.resume()
            waiting = nil
        }
    }
    func started() async { if pending == nil { await withCheckedContinuation { waiting = $0 } } }
    func release() {
        pending?.resume()
        pending = nil
    }
}
