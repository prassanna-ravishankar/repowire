import Foundation
import Testing

@testable import RepowireKit

/// The daemon's tool-call tree (#965), decoded as the timeline and transcript send it.
@Suite struct ToolTreeTests {
    private func turn(_ json: String) throws -> TranscriptTurn {
        try RelayAPI.decoder.decode(TranscriptTurn.self, from: Data(json.utf8))
    }

    @Test func aSubagentNestsUnderTheCallThatStartedIt() throws {
        let decoded = try turn(
            """
            {"role":"assistant","text":"","timestamp":"2026-11-27T03:26:04Z","session_id":"s","turn_id":"t1",
             "tool_calls":[{"id":"toolu_1","name":"Agent","input":"{\\"description\\":\\"Verify\\"}","status":"done",
               "started_at":"2026-11-27T03:25:52.226Z","ended_at":"2026-11-27T03:26:03.137Z",
               "subagent":{"id":"a9a8","type":"web-fetch","description":"Verify","status":"done",
                 "started_at":"2026-11-27T03:25:52.255Z","ended_at":"2026-11-27T03:26:03.069Z","text":"**Source:** docs",
                 "tool_calls":[{"id":"toolu_2","name":"WebFetch","input":"{}","status":"running","started_at":"2026-11-27T03:25:53Z"}]}}]}
            """)
        #expect(decoded.text.isEmpty)
        let call = try #require(decoded.toolCalls?.first)
        #expect(call.state == .done)
        #expect(call.duration.map { abs($0 - 10.911) < 0.01 } == true)
        #expect(call.subagent?.type == "web-fetch")
        #expect(call.subagent?.toolCalls?.first?.name == "WebFetch")
        // A call that finished whose subagent still works counts as running.
        #expect(call.isRunning)
    }

    @Test func aFailedCallCarriesItsError() throws {
        let decoded = try turn(
            """
            {"role":"assistant","text":"x","timestamp":"2026-11-27T03:26:04Z","session_id":"s","turn_id":"t1",
             "tool_calls":[{"id":"exec-1","name":"exec_command","input":"go test","status":"failed","error":"FAIL hub"}]}
            """)
        let call = try #require(decoded.toolCalls?.first)
        #expect(call.state == .failed)
        #expect(call.error == "FAIL hub")
        #expect(!call.isRunning)
        #expect(call.duration == nil)
    }

    @Test func anOlderDaemonsCallsReadAsDone() throws {
        let decoded = try turn(
            """
            {"role":"assistant","text":"x","timestamp":"2026-11-27T03:26:04Z","session_id":"s","turn_id":"t1",
             "tool_calls":[{"name":"Bash","input":"ls"}]}
            """)
        let call = try #require(decoded.toolCalls?.first)
        #expect(call.state == .done)
        #expect(call.id == nil && call.subagent == nil)
    }
}
