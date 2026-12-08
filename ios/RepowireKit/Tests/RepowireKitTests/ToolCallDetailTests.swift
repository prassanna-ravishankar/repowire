import Foundation
import Testing

@testable import RepowireKit

struct ToolCallDetailTests {
    /// The daemon's `GET /peers/{peer}/tool-calls/{id}` (#1029), each kind.
    @Test func decodesEachKind() throws {
        let edit = try decode(
            #"{"id":"e1","name":"Edit","status":"done","kind":"edit","input":"{}","input_truncated":false,"edit":{"files":[{"path":"/w/a.go","change":"update","hunks":[{"old_start":4,"new_start":4,"lines":[" f() {","-\tx := 1","+\tx := 2","+\ty := 3"," }"]}]}],"truncated":true}}"#
        )
        let file = try #require(edit.edit?.files.first)
        #expect(file.path == "/w/a.go" && file.hunks.first?.newStart == 4 && edit.edit?.truncated == true)
        #expect(file.counts == (added: 2, removed: 1))

        let bash = try decode(
            #"{"id":"b1","name":"Bash","status":"failed","error":"Exit code 2","kind":"bash","input":"{}","bash":{"command":"go vet","output":"vet: bad","exit_code":2,"truncated":false}}"#
        )
        #expect(bash.state == .failed && bash.bash?.exitCode == 2 && bash.bash?.output == "vet: bad")
        let running = try decode(
            #"{"id":"b2","name":"Bash","status":"running","kind":"bash","input":"{}","bash":{"command":"make","output":"","exit_code":null,"truncated":false}}"#
        )
        #expect(running.state == .running && running.bash?.exitCode == nil)

        let search = try decode(
            #"{"id":"g1","name":"Grep","status":"done","kind":"search","input":"{}","search":{"pattern":"func B","hits":[{"path":"b.go","line":3,"text":"func B() {}"},{"path":"c.go","line":null}],"truncated":false}}"#
        )
        #expect(search.search?.hits.map(\.line) == [3, nil] && search.search?.hits.first?.text == "func B() {}")

        let other = try decode(
            #"{"id":"m1","name":"mcp__repowire__list_peers","server":"repowire","tool":"list_peers","status":"done","kind":"other","input":"{}","result":{"text":"3 peers","truncated":false}}"#
        )
        #expect(other.server == "repowire" && other.result?.text == "3 peers" && other.edit == nil)
    }

    private func decode(_ json: String) throws -> ToolCallDetail {
        try RelayAPI.decoder.decode(ToolCallDetail.self, from: Data(json.utf8))
    }
}
