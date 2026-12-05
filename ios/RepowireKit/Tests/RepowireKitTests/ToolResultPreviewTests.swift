import Foundation
import Testing

@testable import RepowireKit

@Suite struct ToolResultPreviewTests {
    private func examples() throws -> [[String: Any]] {
        let path = URL(filePath: #filePath).deletingLastPathComponent()
            .appending(path: "../../../../testdata/runtime-activity/result-preview-v2.json").standardizedFileURL
        let root = try #require(JSONSerialization.jsonObject(with: Data(contentsOf: path)) as? [String: Any])
        return try #require(root["examples"] as? [[String: Any]])
    }
    private func decode(_ value: [String: Any]) throws -> ToolObservation {
        try RelayAPI.decoder.decode(ToolObservation.self, from: JSONSerialization.data(withJSONObject: value))
    }
    private func first() throws -> [String: Any] {
        try #require(examples().first?["observation"] as? [String: Any])
    }
    private func event(_ fields: [String: Any], subject: String = "v2-subject") throws -> MeshEvent {
        let observation = try decode(fields)
        let state = observation.expectedState
        let root: [String: Any] = [
            "id": "event-\(subject)-\(observation.phase)", "type": "runtime_activity", "timestamp": "2026-12-05T14:00:00Z",
            "version": 1, "family": "tool", "kind": "mcp", "subject_id": subject, "peer_id": "fixture-peer",
            "session_id": "fixture-durable", "repowire_session_id": "fixture-durable",
            "runtime_session_id": observation.runtimeSessionId, "turn_id": observation.turnId,
            "observation": fields, "state": ["lifecycle": state.lifecycle, "outcome": state.outcome, "conflict": state.conflict],
            "authority": "bridge_observed", "coverage": "partial", "freshness": "last_observed",
        ]
        return try RelayAPI.decoder.decode(ReceivedMeshEvent.self, from: JSONSerialization.data(withJSONObject: root)).event
    }
    private var scope: ActivityReadScope {
        .init(generation: 1, machine: nil, peerId: "fixture-peer", binding: .init(durable: "fixture-durable", runtime: "fixture-thread"))
    }

    @Test func `all 26 canonical semantic fixtures preserve preview facts and per observation state`() throws {
        let values = try examples()
        #expect(values.count == 26)
        for row in values {
            let fields = try #require(row["observation"] as? [String: Any])
            let observation = try decode(fields)
            #expect(observation.supported(kind: try #require(row["kind"] as? String)))
            #expect(observation.resultPreview != nil && !observation.resultTextOmitted)
            let expected = try #require(row["state"] as? [String: Any])
            #expect(observation.expectedState.lifecycle == expected["lifecycle"] as? String)
            #expect(observation.expectedState.outcome == expected["outcome"] as? String)
            let encoder = JSONEncoder()
            encoder.keyEncodingStrategy = .convertToSnakeCase
            let encoded = try #require(JSONSerialization.jsonObject(with: encoder.encode(observation)) as? [String: Any])
            #expect(encoded.count == 17 && encoded["result_text_omitted"] == nil)
            #expect(try decode(encoded) == observation)
        }
    }

    @Test func `exact preview and atom field sets and nullability reject malformed data`() throws {
        let original = try first()
        let preview = try #require(original["result_preview"] as? [String: Any])
        for key in preview.keys {
            var fields = original
            var modified = preview
            modified.removeValue(forKey: key)
            fields["result_preview"] = modified
            #expect(throws: (any Error).self) { try decode(fields) }
        }
        for key in ["availability", "entries_scanned", "atoms", "limited"] {
            var fields = original
            var modified = preview
            modified[key] = NSNull()
            fields["result_preview"] = modified
            #expect(throws: (any Error).self) { try decode(fields) }
        }
        var atom = try #require((preview["atoms"] as? [[String: Any]])?.first)
        atom["extra"] = true
        var modified = preview
        modified["atoms"] = [atom]
        var fields = original
        fields["result_preview"] = modified
        #expect(throws: (any Error).self) { try decode(fields) }
    }

    @Test func `count state UTF8 atom aggregate and eligibility mutations fail closed`() throws {
        let original = try first()
        let preview = try #require(original["result_preview"] as? [String: Any])
        let mutations: [[String: Any]] = [
            ["entries_total": -1], ["entries_total": 8_388_609], ["entries_scanned": 33], ["entries_unscanned": 2],
            ["text_seen_scanned": 0], ["text_omitted_scanned": 1], ["unsupported_entries_scanned": 1],
            ["limited": true], ["scan_limited": true], ["source_issue": "missing"],
            ["atoms": [["entry_index": 1, "text": "bad", "limited": false]]],
            ["atoms": [["entry_index": 0, "text": String(repeating: "界", count: 1366), "limited": false]]],
            ["atoms": Array(repeating: ["entry_index": 0, "text": "x", "limited": false], count: 9)],
        ]
        for change in mutations {
            var fields = original
            fields["result_preview"] = preview.merging(change) { _, new in new }
            #expect(try !decode(fields).supported(kind: "mcp"))
        }
        var fields = original
        fields["error_present"] = NSNull()
        #expect(try !decode(fields).supported(kind: "mcp"))
        fields = original
        fields["profile"] = "codex-mcp-v1"
        #expect(throws: (any Error).self) { try decode(fields) }
        // Five valid per-atom strings can still exceed the shared text bound.
        var large = preview
        large["entries_total"] = 5
        large["entries_scanned"] = 5
        large["text_seen_scanned"] = 5
        large["atoms"] = (0..<5).map { ["entry_index": $0, "text": String(repeating: "x", count: 4096), "limited": false] }
        fields = original
        fields["result_preview"] = large
        #expect(try !decode(fields).supported(kind: "mcp"))
    }

    @Test func `eligible end text survives an inconsistent start while row remains unknown in both orders`() throws {
        let end = try first()
        var start = end
        start["phase"] = "started"
        start["status"] = "inProgress"
        start["error_present"] = true
        start["source_inconsistent"] = true
        start["result_preview"] = [
            "availability": "not_captured_start", "source_issue": NSNull(), "entries_total": NSNull(),
            "entries_scanned": 0, "entries_unscanned": NSNull(), "text_seen_scanned": 0,
            "text_omitted_scanned": 0, "unsupported_entries_scanned": 0, "atoms": [], "scan_limited": false, "limited": false,
        ]
        for values in [[start, end], [end, start]] {
            var window = ActivityWindow()
            for fields in values { window.ingest(try event(fields), scope: scope) }
            let row = try #require(window.rows(for: scope).first)
            #expect(row.sourceInconsistent && row.state.outcome == "unknown")
            #expect(row.observation?.toolValue?.resultPreview?.atoms.first?.text == "Private provider text FAKE_SECRET_ALLOWED")
        }
    }

    @Test func `profiles remain separate and same subject mismatched profiles preserve first with uncertainty`() throws {
        let v2 = try first()
        var v1 = v2
        v1["profile"] = "codex-mcp-v1"
        v1.removeValue(forKey: "result_preview")
        v1["result_text_omitted"] = true
        var window = ActivityWindow()
        window.ingest(try event(v1, subject: "v1-subject"), scope: scope)
        window.ingest(try event(v2, subject: "v2-subject"), scope: scope)
        #expect(window.rows(for: scope).count == 2)
        window = ActivityWindow()
        window.ingest(try event(v1), scope: scope)
        window.ingest(try event(v2), scope: scope)
        let row = try #require(window.rows(for: scope).first)
        #expect(row.localConflict && row.state.outcome == "unknown")
        #expect(row.observation?.toolValue?.profile == "codex-mcp-v1")
    }
    @Test func `all observation and atom fields are required and unknown profiles preserve ordinary root`() throws {
        let original = try first()
        for key in original.keys {
            var fields = original
            fields.removeValue(forKey: key)
            #expect(throws: (any Error).self) { try decode(fields) }
        }
        let preview = try #require(original["result_preview"] as? [String: Any])
        let atom = try #require((preview["atoms"] as? [[String: Any]])?.first)
        for key in atom.keys {
            var fields = original
            var modified = preview
            var value = atom
            value.removeValue(forKey: key)
            modified["atoms"] = [value]
            fields["result_preview"] = modified
            #expect(throws: (any Error).self) { try decode(fields) }
        }
        var fields = original
        fields["profile"] = "codex-mcp-v3"
        var root: [String: Any] = [
            "id": "unknown-cursor", "type": "runtime_activity", "timestamp": "2026-12-05T14:00:00Z",
            "kind": "mcp", "observation": fields,
        ]
        root["body"] = "ordinary legacy retained"
        let value = try RelayAPI.decoder.decode(ReceivedMeshEvent.self, from: JSONSerialization.data(withJSONObject: root)).event
        #expect(value.id == "unknown-cursor" && value.runtimeActivity == nil)
    }

    @Test func `preview consumes shared window bytes replay stays bounded and scope removal clears plaintext`() throws {
        let fields = try first()
        let value = try event(fields)
        var window = ActivityWindow()
        for _ in 0..<100 { window.ingest(value, scope: scope) }
        #expect(window.rows(for: scope).count == 1)
        let other = ActivityReadScope(generation: 2, machine: nil, peerId: scope.peerId, binding: scope.binding)
        #expect(window.rows(for: other).isEmpty)
        window.remove(scope: scope)
        #expect(window.rows(for: scope).isEmpty)
        window = ActivityWindow(byteLimit: 32)
        window.ingest(value, scope: scope)
        #expect(window.clipped && window.rows(for: scope).isEmpty)
    }

    @Test func `nullable empty unavailable and scanned prefix limitation states stay distinct`() throws {
        let values = try examples()
        func observation(_ name: String) throws -> ToolObservation {
            try decode(try #require(values.first { $0["case"] as? String == name }?["observation"] as? [String: Any]))
        }
        let empty = try #require(observation("mcp-empty-array").resultPreview)
        let null = try #require(observation("mcp-null-not-an-empty-array").resultPreview)
        let missing = try #require(observation("mcp-missing-result").resultPreview)
        #expect(empty.availability == "available" && empty.entriesTotal == 0 && !empty.limited)
        #expect(null.availability == "not_provided" && null.entriesTotal == nil && !null.limited)
        #expect(missing.availability == "unavailable" && missing.sourceIssue == "missing" && missing.limited)
        let prefix = try #require(observation("mcp-unscanned-text-after-nontext-prefix").resultPreview)
        #expect(prefix.entriesScanned == 32 && prefix.entriesUnscanned == 1 && prefix.textSeenScanned == 0)
        #expect(prefix.atoms.isEmpty && prefix.scanLimited && prefix.limited)
    }

    @Test func `results fixture is opt in uses production decoder binding and preserves old modes`() async throws {
        let fixture = FixtureMesh(commandActivityFixture: .results)
        let page = try await fixture.transcript(peerId: "p-orch", limit: 100, before: nil)
        let binding = try #require(page.activityBinding)
        let current = ActivityReadScope(generation: 1, machine: nil, peerId: "p-orch", binding: binding)
        var window = ActivityWindow()
        let events = try await fixture.events(since: nil, machine: nil)
        #expect(events.filter { $0.type == "runtime_activity" }.allSatisfy { $0.runtimeActivity?.supported == true })
        for event in events { window.ingest(event, scope: current) }
        let rows = window.rows(for: current)
        #expect(rows.count == 4)
        #expect(rows.first { $0.id.subject == "cmd-fixture" }?.state.outcome == "succeeded")
        let empty = try #require(rows.first { $0.id.subject == "result-empty" })
        #expect(empty.observation?.toolValue?.resultPreview?.entriesTotal == 0)
        let inconsistent = try #require(rows.first { $0.id.subject == "result-inconsistent" })
        #expect(inconsistent.sourceInconsistent && inconsistent.state.outcome == "unknown")
        #expect(inconsistent.observation?.toolValue?.resultPreview?.atoms.first?.text.hasSuffix("RESULT_END") == true)
        for mode in [CommandActivityFixture.metadata, .completed, .running, .conflict] {
            let old = FixtureMesh(commandActivityFixture: mode)
            let values = try await old.events(since: nil, machine: nil)
            #expect(values.allSatisfy { $0.runtimeActivity?.observation?.toolValue?.resultPreview == nil })
        }
        let unavailable = FixtureMesh(commandActivityFixture: .readUnavailable)
        do {
            _ = try await unavailable.events(since: nil, machine: nil)
            Issue.record("Expected unchanged synthetic retained read failure")
        } catch let error as MeshError {
            if case .server(let status, _) = error { #expect(status == 503) } else { Issue.record("Unexpected error classification") }
        }
    }

}
