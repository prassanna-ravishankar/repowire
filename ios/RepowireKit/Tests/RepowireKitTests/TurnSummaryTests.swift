import Foundation
import Testing

@testable import RepowireKit

struct TurnSummaryTests {
    @Test func `a finished turn reads its done card, an unknown verdict as nil`() throws {
        let raw = #"""
            {"session_id":"s1","turn_id":"a7","started_at":"2026-12-08T10:00:00Z","ended_at":"2026-12-08T10:03:00Z","tools":6,"subagents":1,
             "result":{"changes":{"added":120,"removed":34,"files":5},
                       "tests":{"command":"go test ./...","passed":null},"pr":"https://github.com/o/r/pull/1072"}}
            """#
        let turn = try RelayAPI.decoder.decode(AgentTurn.self, from: Data(raw.utf8))
        #expect(turn.result?.changes == AgentTurn.Result.Changes(added: 120, removed: 34, files: 5))
        #expect(turn.result?.tests == AgentTurn.Result.Tests(command: "go test ./...", passed: nil))
        #expect(turn.result?.prNumber == "#1072")
        let bare = #"{"session_id":"s1","turn_id":"a8","started_at":"2026-12-08T10:00:00Z","tools":0,"subagents":0}"#
        let plain = try RelayAPI.decoder.decode(AgentTurn.self, from: Data(bare.utf8))
        #expect(plain.result == nil)
    }

    private let clock: (Date) -> String = { _ in "5:38" }

    private func turn(_ start: String, _ end: String?, tools: Int, subagents: Int) -> AgentTurn {
        AgentTurn(sessionId: "s1", turnId: "a7", startedAt: start, endedAt: end, tools: tools, subagents: subagents)
    }

    /// The daemon's live output (#1013) reads as the web renders it.
    @Test func finishedReadsAsTheWebDoes() throws {
        let finished = turn("2026-12-07T05:35:13.211Z", "2026-12-07T05:38:37.211Z", tools: 3, subagents: 1)
        #expect(TurnSummary.line(finished, now: .now, clock: clock) == "Worked 3m · 3 tools · 1 subagent · 5:38")
    }

    @Test func runningCountsUpWithNoClockTime() throws {
        let running = turn("2026-12-07T05:38:42.211Z", nil, tools: 1, subagents: 0)
        let now = try #require(MeshEvent.parseDate("2026-12-07T05:39:35.211Z"))
        #expect(TurnSummary.line(running, now: now, clock: clock) == "Working 53s · 1 tool")
    }

    @Test func aZeroPartIsLeftOut() {
        let quiet = turn("2026-12-07T05:35:13Z", "2026-12-07T05:35:25Z", tools: 0, subagents: 0)
        #expect(TurnSummary.line(quiet, now: .now, clock: clock) == "Worked 12s · 5:38")
        #expect(TurnSummary.counts(tools: 0, subagents: 2) == "2 subagents")
        #expect(TurnSummary.counts(tools: 6, subagents: 1) == "6 tools · 1 subagent")
        #expect(TurnSummary.counts(tools: 0, subagents: 0) == nil)
    }

    @Test(arguments: [(12.0, "12s"), (59.9, "59s"), (60, "1m"), (185, "3m"), (3720, "1h 02m"), (-4, "0s")])
    func durationsDropSecondsPastAMinute(seconds: Double, text: String) {
        #expect(TurnSummary.duration(seconds) == text)
    }

    @Test func aRunningLineTicksEachSecondThenEachMinute() throws {
        let start = try #require(MeshEvent.parseDate("2026-12-07T05:00:00Z"))
        let running = turn("2026-12-07T05:00:00Z", nil, tools: 0, subagents: 0)
        #expect(TurnSummary.nextTick(running, after: start.addingTimeInterval(10.25)) == start.addingTimeInterval(11))
        #expect(TurnSummary.nextTick(running, after: start.addingTimeInterval(130)) == start.addingTimeInterval(180))
        #expect(TurnSummary.nextTick(turn("2026-12-07T05:00:00Z", "2026-12-07T05:01:00Z", tools: 0, subagents: 0), after: start) == nil)
    }

    @Test func decodesTheDaemonsField() throws {
        let json = #"{"session_id":"s1","turn_id":"a8","started_at":"2026-12-07T05:38:42.211Z","tools":1,"subagents":0}"#
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        let decoded = try decoder.decode(AgentTurn.self, from: Data(json.utf8))
        #expect(decoded.anchor == "s1:a8" && decoded.isRunning && decoded.tools == 1)
    }
}
