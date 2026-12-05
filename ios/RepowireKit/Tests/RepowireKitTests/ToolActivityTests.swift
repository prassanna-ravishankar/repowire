import Foundation
import Testing

@testable import RepowireKit

@Suite struct ToolActivityTests {
    private func roots() throws -> [String: [String: Any]] {
        let path = URL(filePath: #filePath).deletingLastPathComponent()
            .appending(path: "../../../../testdata/runtime-activity/metadata-events-v1.json").standardizedFileURL
        let data = try Data(contentsOf: path)
        let fixture = try #require(JSONSerialization.jsonObject(with: data) as? [String: Any])
        let rows = try #require(fixture["examples"] as? [[String: Any]])
        return try Dictionary(
            uniqueKeysWithValues: rows.map { row in
                (try #require(row["case"] as? String), try #require(row["synthetic_event"] as? [String: Any]))
            })
    }
    private func decode(_ root: [String: Any]) throws -> MeshEvent {
        try RelayAPI.decoder.decode(ReceivedMeshEvent.self, from: JSONSerialization.data(withJSONObject: root)).event
    }
    private func scope(generation: UInt64 = 1, machine: String? = nil) -> ActivityReadScope {
        .init(
            generation: generation, machine: machine, peerId: "fixture-peer",
            binding: .init(durable: "fixture-durable", runtime: "fixture-thread"))
    }
    private func command() throws -> MeshEvent {
        var root = try #require(roots()["dynamic-start"])
        root["kind"] = "command"
        root["subject_id"] = "command-existing"
        root["id"] = "command-existing-started"
        root["observation"] = [
            "type": "activity_observation", "profile": "codex-command-0.172.0-v1", "runtime_session_id": "fixture-thread",
            "turn_id": "fixture-turn", "item_id": "command-item", "phase": "started", "status": "inProgress",
            "command": "printf fixture", "output": NSNull(), "exit_code": NSNull(), "command_truncated": false, "output_truncated": false,
        ]
        return try decode(root)
    }

    @Test func `all canonical source examples decode kind before observation without inventing command previews`() throws {
        let values = try roots()
        #expect(values.count == 30)
        for (name, root) in values {
            let event = try decode(root)
            let typed = try #require(event.runtimeActivity, Comment(rawValue: name))
            #expect(typed.supported)
            #expect(typed.observation?.commandValue == nil)
            if typed.state.conflict {
                #expect(typed.observation == nil)
            } else {
                let observation = try #require(typed.observation?.toolValue)
                #expect(observation.inputOmitted && observation.resultTextOmitted && observation.errorTextOmitted)
                #expect(typed.state == observation.expectedState)
                let encoder = JSONEncoder()
                encoder.keyEncodingStrategy = .convertToSnakeCase
                let encoded = try #require(JSONSerialization.jsonObject(with: encoder.encode(observation)) as? [String: Any])
                #expect(encoded.count == 17)
                for key in ["server", "namespace", "success", "error_present"] { #expect(encoded.keys.contains(key)) }
                #expect(encoded["command"] == nil && encoded["output"] == nil && encoded["arguments"] == nil)
            }
        }
    }

    @Test func `required nullable fields cannot disappear or coerce malformed and extra body data`() throws {
        let original = try #require(roots()["dynamic-explicit-success"])
        let observation = try #require(original["observation"] as? [String: Any])
        for key in observation.keys {
            var invalid = original
            var fields = observation
            fields.removeValue(forKey: key)
            invalid["observation"] = fields
            #expect(try decode(invalid).runtimeActivity == nil, Comment(rawValue: "missing \(key)"))
        }
        for (key, value) in [
            ("success", "true" as Any), ("source_inconsistent", 1 as Any), ("input_omitted", false as Any),
            ("result_text_omitted", false as Any), ("error_text_omitted", false as Any),
            ("arguments", "private" as Any), ("result", "private" as Any), ("error", "private" as Any),
            ("output", "private" as Any), ("profile", "codex-dynamic-v2" as Any), ("server", "wrong family" as Any),
        ] {
            var invalid = original
            var fields = observation
            fields[key] = value
            invalid["observation"] = fields
            #expect(try decode(invalid).runtimeActivity == nil, Comment(rawValue: key))
        }
        var wrongKind = original
        wrongKind["kind"] = "mcp"
        #expect(try decode(wrongKind).runtimeActivity == nil)
        wrongKind["kind"] = "command"
        #expect(try decode(wrongKind).runtimeActivity == nil)
        var wrongState = original
        wrongState["state"] = ["lifecycle": "ended", "outcome": "failed", "conflict": false]
        #expect(try decode(wrongState).runtimeActivity == nil)
    }

    @Test func `metadata labels honor UTF8 bounds and plaintext controls without admitting bodies`() throws {
        let original = try #require(roots()["dynamic-start"])
        for (label, supported) in [
            (String(repeating: "界", count: 42), true), (String(repeating: "界", count: 43), false), ("read\nsecret", false), ("", false),
        ] {
            var root = original
            var fields = try #require(root["observation"] as? [String: Any])
            fields["tool"] = label
            fields["labels_limited"] = true
            root["observation"] = fields
            #expect((try decode(root).runtimeActivity != nil) == supported)
        }
    }

    @Test func `unknown and malformed typed roots preserve ordinary cursor and legacy neighbors`() throws {
        var unknown = try #require(roots()["mcp-start-null-error"])
        unknown["kind"] = "future-tool"
        unknown["id"] = "future"
        let legacy: [String: Any] = ["id": "legacy", "type": "chat_turn", "timestamp": "2026-12-05T00:00:00Z", "text": "Still here"]
        let bytes = try JSONSerialization.data(withJSONObject: [legacy, unknown])
        let events = try RelayAPI.decoder.decode(Lossy<ReceivedMeshEvent>.self, from: bytes).elements.map(\.event)
        #expect(events.count == 2 && events[1].runtimeActivity == nil)
        let batch = ActivityEventBatch(events)
        #expect(batch.cursor == "future" && batch.legacy.map(\.id) == ["legacy"] && batch.typed.map(\.id) == ["future"])
    }

    @Test func `source inconsistency is sticky in both orders and replay and is not journal conflict`() throws {
        let values = try roots()
        let start = try decode(#require(values["dynamic-start-unexpected-success-inconsistent"]))
        let end = try decode(#require(values["dynamic-explicit-success"]))
        for sequence in [[start, end, end], [end, start, end], [start, start, end]] {
            var window = ActivityWindow()
            for event in sequence { window.ingest(event, scope: scope()) }
            let row = try #require(window.rows(for: scope()).first)
            #expect(row.sourceInconsistent && !row.state.conflict && !row.localConflict)
            #expect(row.state.lifecycle == "ended" && row.state.outcome == "unknown")
        }
        var window = ActivityWindow()
        window.ingest(end, scope: scope())
        window.ingest(try decode(#require(values["dynamic-refs-only-journal-conflict"])), scope: scope())
        let conflict = try #require(window.rows(for: scope()).first)
        #expect(conflict.state.conflict && !conflict.sourceInconsistent && conflict.state.outcome == "unknown")
    }

    @Test func `metadata conflict markers require absent observation exact unknown state and known phase`() throws {
        let original = try #require(roots()["mcp-refs-only-journal-conflict"])
        for key in ["observation", "conflict_phase", "state"] {
            var root = original
            switch key {
            case "observation": root[key] = NSNull()
            case "conflict_phase": root[key] = "future"
            default: root[key] = ["lifecycle": "running", "outcome": "unknown", "conflict": true]
            }
            #expect(try decode(root).runtimeActivity == nil)
        }
    }

    @Test func `all families share subject observation and byte budgets and lost evidence stays uncertain`() throws {
        let values = try roots()
        let events = [try command(), try decode(#require(values["mcp-start-null-error"])), try decode(#require(values["dynamic-start"]))]
        for limit in [ActivityWindow(subjectLimit: 2), ActivityWindow(observationLimit: 2)] {
            var window = limit
            for event in events { window.ingest(event, scope: scope()) }
            #expect(window.clipped && window.rows(for: scope()).count == 2)
            #expect(Set(window.rows(for: scope()).map(\.kind)) == ["mcp", "dynamic"])
        }
        let first = events[0]
        let second = events[1]
        func bytes(_ event: MeshEvent) throws -> Int {
            try JSONEncoder().encode(#require(event.runtimeActivity)).count + event.id.utf8.count + event.timestamp.utf8.count
                + scope().peerId.utf8.count
        }
        var byteWindow = ActivityWindow(byteLimit: try bytes(first) + bytes(second) - 1)
        byteWindow.ingest(first, scope: scope())
        byteWindow.ingest(second, scope: scope())
        #expect(byteWindow.clipped && byteWindow.rows(for: scope()).count == 1 && byteWindow.rows(for: scope())[0].kind == "mcp")
        var clipped = ActivityWindow(subjectLimit: 1)
        clipped.ingest(try decode(#require(values["dynamic-refs-only-journal-conflict"])), scope: scope())
        clipped.ingest(events[1], scope: scope())
        clipped.ingest(try decode(#require(values["dynamic-explicit-success"])), scope: scope())
        let row = try #require(clipped.rows(for: scope()).first)
        #expect(row.clippedUncertainty && row.state.outcome == "unknown" && !row.sourceInconsistent)
        #expect(clipped.rows(for: scope(generation: 2)).isEmpty && clipped.rows(for: scope(machine: "other")).isEmpty)
    }

    @Test func `existing command encoding and semantic values remain flat and unchanged`() throws {
        let typed = try #require(command().runtimeActivity)
        let observation = try #require(typed.observation)
        let encoder = JSONEncoder()
        encoder.keyEncodingStrategy = .convertToSnakeCase
        let encoded = try #require(JSONSerialization.jsonObject(with: encoder.encode(observation)) as? [String: Any])
        #expect(
            Set(encoded.keys) == [
                "type", "profile", "runtime_session_id", "turn_id", "item_id", "phase", "status", "command", "command_truncated",
                "output_truncated",
            ])
        #expect(encoded["profile"] as? String == "codex-command-0.172.0-v1")
        #expect(encoded["command"] as? String == "printf fixture")
        encoder.outputFormatting = .sortedKeys
        let originalCommand = try #require(observation.commandValue)
        #expect(try encoder.encode(observation) == encoder.encode(originalCommand))
        #expect(typed.subjectId == "command-existing" && typed.kind == "command")
    }
    @Test func `metadata fixture is opt in and uses the same canonical binding decoder and mixed window`() async throws {
        let fixture = FixtureMesh(commandActivityFixture: .metadata)
        let page = try await fixture.transcript(peerId: "p-orch", limit: 100, before: nil)
        #expect(page.turns.isEmpty)
        let binding = try #require(page.activityBinding)
        let fixtureScope = ActivityReadScope(generation: 1, machine: nil, peerId: "p-orch", binding: binding)
        var window = ActivityWindow()
        for event in try await fixture.events(since: nil, machine: nil) { window.ingest(event, scope: fixtureScope) }
        let rows = window.rows(for: fixtureScope)
        #expect(rows.count == 4)
        #expect(Set(rows.map(\.kind)) == ["command", "mcp", "dynamic"])
        #expect(rows.first { $0.id.subject == "cmd-fixture" }?.state.outcome == "succeeded")
        #expect(rows.first { $0.id.subject == "mcp-fixture" }?.state.outcome == "unknown")
        #expect(rows.first { $0.id.subject == "dynamic-fixture" }?.state.outcome == "succeeded")
        let inconsistent = try #require(rows.first { $0.id.subject == "inconsistent-fixture" })
        #expect(inconsistent.sourceInconsistent && inconsistent.state.outcome == "unknown" && !inconsistent.state.conflict)
        let ordinary = FixtureMesh()
        #expect(try await ordinary.events(since: nil).allSatisfy { $0.runtimeActivity == nil })
    }

    @Test func `an inconsistent repeated event retains bounded source uncertainty without replacing the first preview`() throws {
        let values = try roots()
        let original = try decode(#require(values["mcp-completed-result-not-success"]))
        var repeated = try #require(values["mcp-completed-error-inconsistent"])
        repeated["id"] = original.id
        var window = ActivityWindow(observationLimit: 1)
        window.ingest(original, scope: scope())
        window.ingest(try decode(repeated), scope: scope())
        let row = try #require(window.rows(for: scope()).first)
        #expect(row.localConflict && row.sourceInconsistent && row.state.outcome == "unknown")
        #expect(row.observation == original.runtimeActivity?.observation && !window.clipped)
    }

    @Test func `a cross-kind subject collision cannot replace the first family preview`() throws {
        let original = try command()
        var metadata = try #require(roots()["dynamic-explicit-success"])
        metadata["subject_id"] = original.runtimeActivity?.subjectId
        var window = ActivityWindow()
        window.ingest(original, scope: scope())
        window.ingest(try decode(metadata), scope: scope())
        let row = try #require(window.rows(for: scope()).first)
        #expect(row.kind == "command" && row.observation?.commandValue?.command == "printf fixture")
        #expect(row.localConflict && row.state.conflict && row.state.outcome == "unknown")
    }

    @Test func `new metadata markers validate native runtime and turn IDs even without observations`() throws {
        for name in ["mcp-refs-only-journal-conflict", "dynamic-refs-only-journal-conflict"] {
            let original = try #require(roots()[name])
            for field in ["runtime_session_id", "turn_id"] {
                for invalid in ["", String(repeating: "x", count: 129), "bad\r\nID", "bad\0ID"] {
                    var root = original
                    root[field] = invalid
                    #expect(try decode(root).runtimeActivity == nil)
                }
            }
        }
    }

    @Test func `same kind subject collisions preserve the first known native item and turn in either order`() throws {
        let values = try roots()
        let firstRoot = try #require(values["dynamic-start"])
        let first = try decode(firstRoot)
        for field in ["item_id", "turn_id"] {
            var otherRoot = try #require(values["dynamic-explicit-success"])
            var observation = try #require(otherRoot["observation"] as? [String: Any])
            observation[field] = "different-native-identity"
            otherRoot["observation"] = observation
            if field == "turn_id" { otherRoot["turn_id"] = "different-native-identity" }
            let other = try decode(otherRoot)
            for sequence in [[first, other], [other, first]] {
                var window = ActivityWindow()
                for event in sequence { window.ingest(event, scope: scope()) }
                let row = try #require(window.rows(for: scope()).first)
                #expect(row.observation == sequence[0].runtimeActivity?.observation)
                #expect(row.localConflict && row.state.conflict && row.state.outcome == "unknown")
                #expect(row.state.lifecycle == sequence[0].runtimeActivity?.state.lifecycle)
            }
        }
    }

    @Test func `marker prefix has no item until the first observation and bounded mismatched replays never replace it`() throws {
        let values = try roots()
        let marker = try decode(#require(values["dynamic-refs-only-journal-conflict"]))
        let first = try decode(#require(values["dynamic-start"]))
        var otherRoot = try #require(values["dynamic-explicit-success"])
        var observation = try #require(otherRoot["observation"] as? [String: Any])
        observation["item_id"] = "other-item"
        otherRoot["observation"] = observation
        let other = try decode(otherRoot)
        for order in [[first, other], [other, first]] {
            var window = ActivityWindow(observationLimit: 3)
            window.ingest(marker, scope: scope())
            window.ingest(order[0], scope: scope())
            let compatible = try #require(window.rows(for: scope()).first)
            #expect(!compatible.localConflict && compatible.observation == order[0].runtimeActivity?.observation)
            for _ in 0..<100 { window.ingest(order[1], scope: scope()) }
            let row = try #require(window.rows(for: scope()).first)
            #expect(row.localConflict && row.state.outcome == "unknown" && !window.clipped)
            #expect(row.observation == order[0].runtimeActivity?.observation)
        }
    }

    @Test func `same event ID with another native identity cannot attribute its source flag to the retained call`() throws {
        let values = try roots()
        let original = try decode(#require(values["dynamic-start"]))
        for mismatch in ["item_id", "turn_id", "kind"] {
            var other = try #require(values[mismatch == "kind" ? "mcp-start-null-error" : "dynamic-start-unexpected-success-inconsistent"])
            var observation = try #require(other["observation"] as? [String: Any])
            if mismatch == "kind" {
                observation["error_present"] = true
                observation["source_inconsistent"] = true
            } else {
                observation[mismatch] = "different-native-identity"
                if mismatch == "turn_id" { other["turn_id"] = "different-native-identity" }
            }
            other["observation"] = observation
            other["subject_id"] = original.runtimeActivity?.subjectId
            other["id"] = original.id
            let conflicting = try decode(other)
            #expect(conflicting.runtimeActivity?.observation?.toolValue?.sourceInconsistent == true)
            var window = ActivityWindow(observationLimit: 1)
            window.ingest(original, scope: scope())
            for _ in 0..<100 { window.ingest(conflicting, scope: scope()) }
            let row = try #require(window.rows(for: scope()).first)
            #expect(row.localConflict && row.state.outcome == "unknown" && !row.sourceInconsistent && !window.clipped)
            #expect(row.observation == original.runtimeActivity?.observation)
        }
    }

}
