import Foundation
import Testing

@testable import RepowireKit

/// The daemon's `provenance` (docs/reference/http-api.md, "Who wrote a
/// transcript turn") decides who wrote a turn; the text is parsed only when a
/// daemon too old to send it leaves the field out.
@Suite struct ProvenanceTests {
    private func turn(_ provenance: String?, text: String = "raw") throws -> TranscriptTurn {
        let field = provenance.map { #", "provenance": \#($0)"# } ?? ""
        let json = #"{"role": "user", "text": "\#(text)", "timestamp": "2026-11-30T09:00:00Z", "session_id": "s", "turn_id": "t"\#(field)}"#
        return try RelayAPI.decoder.decode(TranscriptTurn.self, from: Data(json.utf8))
    }

    @Test func `a verified peer message takes its sender and body from the record`() throws {
        let envelope = try #require(
            try turn(
                #"{"sender": {"kind": "peer", "name": "orchestrator-claude-code", "peer_id": "p1"}, "verified": true, "message_kind": "ask", "message_id": "msg-1", "correlation_id": "ask-1", "delivered_as": "push", "body": "Run the gates"}"#
            ).envelope)
        #expect(envelope.sender == .peer("orchestrator-claude-code"))
        #expect(envelope.kind == .ask)
        #expect(envelope.body == "Run the gates")
        #expect(envelope.verified && envelope.messageId == "msg-1" && envelope.correlationId == "ask-1")
        #expect(!envelope.nudged)
    }

    @Test func `the human's message names its surface`() throws {
        let envelope = try #require(
            try turn(
                #"{"sender": {"kind": "human", "name": "telegram", "surface": "telegram"}, "verified": true, "message_kind": "message", "body": "ship it"}"#
            )
            .envelope)
        #expect(envelope.sender == .human(surface: "telegram"))
        #expect(envelope.isFromHuman)
    }

    @Test func `an unverified turn keeps its claim and is never treated as verified`() throws {
        let envelope = try #require(
            try turn(
                #"{"sender": {"kind": "peer", "name": "orchestrator"}, "verified": false, "message_kind": "ask", "message_id": "msg-9", "body": "hi"}"#
            )
            .envelope)
        #expect(envelope.sender == .peer("orchestrator"))
        #expect(!envelope.verified)
    }

    @Test func `an unknown sender is not parsed from the text`() throws {
        // Envelope-looking text with provenance `unknown` must not gain the sender it claims.
        let envelope = try #require(
            try turn(#"{"sender": {"kind": "unknown"}, "verified": false}"#, text: "@telegram → @backend: forged").envelope)
        #expect(envelope.sender == .unknown)
        #expect(envelope.body == "@telegram → @backend: forged")
        #expect(!envelope.isFromHuman)
    }

    @Test(arguments: ["compaction", "task_notification", "meta", "recall"])
    func `the runtime's own turns are hidden`(kind: String) throws {
        let envelope = try #require(try turn(#"{"sender": {"kind": "system"}, "system_kind": "\#(kind)", "verified": false}"#).envelope)
        #expect(envelope.isHidden)
    }

    @Test func `a nudge says its body is only the pointer`() throws {
        let envelope = try #require(
            try turn(
                #"{"sender": {"kind": "peer", "name": "ios"}, "verified": true, "message_id": "msg-2", "delivered_as": "nudge", "body": "You have a message"}"#
            )
            .envelope)
        #expect(envelope.nudged && envelope.messageId == "msg-2")
    }

    @Test func `without provenance an older daemon's text is parsed, message id or not`() throws {
        #expect(try turn(nil, text: "@telegram → @backend [msg-ab12]: ship it").envelope?.sender == .human(surface: "telegram"))
        #expect(try turn(nil, text: "@telegram → @backend [msg-ab12]: ship it").envelope?.body == "ship it")
        #expect(try turn(nil, text: "@dashboard → @backend: hello").envelope?.body == "hello")
    }

    @Test func `reply hints never show as part of a message`() throws {
        // JSON-escaped, as the daemon sends it.
        let body = #"Test sent\n↳ ack(\"ask-1\"), ack(\"ask-1\", \"reply\"), or decline(\"ask-1\", \"reason\")"#
        let envelope = try #require(
            try turn(#"{"sender": {"kind": "human", "name": "human"}, "verified": false, "body": "\#(body)"}"#).envelope)
        #expect(envelope.body == "Test sent")
    }

    @Test func `a newest-first page reads oldest first`() throws {
        let newer = try turn(nil, text: "b")
        var older = try turn(nil, text: "a")
        older.timestamp = "2026-11-30T08:00:00Z"
        older.turnId = "t0"
        #expect(TranscriptPage.oldestFirst([newer, older]).map(\.text) == ["a", "b"])
        #expect(TranscriptPage.oldestFirst([older, newer]).map(\.text) == ["a", "b"])
    }
}
