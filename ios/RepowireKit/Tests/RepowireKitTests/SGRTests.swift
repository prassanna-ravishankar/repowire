import Foundation
import Testing

@testable import RepowireKit

@Suite struct SGRTests {
    private let esc = "\u{1B}["

    @Test func `plain text is one unstyled run`() {
        #expect(SGR.runs("hello") == [TerminalRun(text: "hello", style: .init())])
    }

    @Test func `named, bright, 256 and true colours`() {
        let runs = SGR.runs("\(esc)31mred\(esc)92mgreen\(esc)38;5;75mcube\(esc)38;2;1;2;3mrgb\(esc)0mplain")
        #expect(runs.map(\.text) == ["red", "green", "cube", "rgb", "plain"])
        #expect(runs.map(\.style.foreground) == [.indexed(1), .indexed(10), .indexed(75), .rgb(1, 2, 3), nil])
    }

    @Test func `attributes turn on and off`() {
        let runs = SGR.runs("\(esc)1;4mloud\(esc)22mquiet\(esc)24m\(esc)7minverse")
        #expect(runs[0].style.bold && runs[0].style.underline)
        #expect(!runs[1].style.bold && runs[1].style.underline)
        #expect(runs[2].style.inverse && !runs[2].style.underline)
    }

    @Test func `other escapes are dropped, not shown`() {
        // Cursor moves, title sets and a truncated sequence never reach the screen.
        #expect(SGR.runs("a\(esc)2Kb\(esc)10;5Hc\u{1B}]0;title\u{07}d\(esc)").map(\.text).joined().hasPrefix("abc"))
        #expect(!SGR.runs("x\(esc)2Ky").map(\.text).joined().contains("\u{1B}"))
    }

    @Test func `an empty reset clears the style`() {
        let runs = SGR.runs("\(esc)31mred\(esc)mplain")
        #expect(runs[1].style == TerminalRun.Style())
    }

    @Test func `the fixture pane decodes and parses`() async throws {
        let mesh = FixtureMesh()
        let peers = try await mesh.peers()
        let backend = try #require(peers.first { $0.name == "backend" })
        let pane = try await mesh.pane(peerId: backend.peerId)
        #expect(pane.text.split(separator: "\n", omittingEmptySubsequences: false).count == pane.rows)
        #expect(!SGR.runs(pane.text).isEmpty)
        let other = try #require(peers.first { $0.name != "backend" })
        await #expect(throws: PaneUnavailable.self) { try await mesh.pane(peerId: other.peerId) }
    }
}

@Suite struct PaneUnavailableTests {
    @Test func plainWordsNotTheDaemonsHint() {
        let error = PaneUnavailable(
            code: "ownership_peer_mismatch", hint: "Ownership proof no longer matches the peer backend/path/circle/role.")
        #expect(error.message == "Repowire can't confirm this terminal belongs to this agent.")
        #expect(error.errorDescription == error.message)
        #expect(PaneUnavailable.unsupported.title == "Needs a laptop update")
        #expect(!PaneUnavailable(code: "missing_pane", hint: "").retryable)
        #expect(PaneUnavailable(code: "pane_changed", hint: "").retryable)
    }
}

@Suite struct MeshShareTests {
    @Test func readsTheDaemonsShareAnswer() throws {
        // As the daemon returns it: the relay's token (a Go time, nanoseconds) plus its URL.
        let link = try #require(
            MeshShare(json: [
                "share_id": "sh_abc", "url": "https://repowire.io/s/sh_abc", "peer_name": "backend",
                "permissions": "ro", "created_at": "2026-12-01T03:00:00.123456789Z", "expires_at": "2026-12-31T03:00:00.123456789Z",
            ]))
        #expect(link.id == "sh_abc")
        #expect(link.url.absoluteString == "https://repowire.io/s/sh_abc")
        #expect(link.expiresAt != nil)
    }

    @Test func refusesAnAnswerWithoutALink() {
        #expect(MeshShare(json: ["share_id": "sh_abc"]) == nil)
    }
}

@Suite struct InboxReplyTests {
    @Test func readsTheHumansAnswerFromTheDaemon() throws {
        let json = Data(
            """
            {"id":"inb-1","kind":"ask","from":"orchestrator","text":"Where?","created_at":"2026-12-01T02:00:00Z",
             "read":true,"replied":true,"reply_text":"Here","replied_at":"2026-12-01T02:03:24.123456789Z"}
            """.utf8)
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        let item = try decoder.decode(InboxItem.self, from: json)
        #expect(item.replyText == "Here")
        #expect(item.repliedDate != nil)
    }

    /// One state per ask, from the inbox item alone, as every screen reads it.
    @Test func anAsksStateComesFromItsInboxItem() throws {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        func state(_ fields: String) throws -> InboxItem.AskState? {
            let json =
                #"{"id":"inb-1","kind":"ask","from":"docs","text":"Which host?","created_at":"","read":true,"replied":false,"# + fields
                + "}"
            return try decoder.decode(InboxItem.self, from: Data(json.utf8)).askState
        }
        #expect(try state(#""answerable":true"#) == .open)
        // Read on Telegram stays open: read is not answered.
        #expect(try state(#""answerable":true,"read_surface":"telegram""#) == .open)
        #expect(try state(#""answerable":false,"reply_text":"repowire.io""#) == .answered)
        #expect(try state(#""answerable":false"#) == .closed)
        #expect(try state(#""answerable":false,"resolution":"withdrawn","resolved_by":"repow-1-docs""#) == .withdrawn(by: "repow-1-docs"))
        // The daemon's closes without you (#733), in the web's and Telegram's words.
        #expect(try state(#""answerable":false,"resolution":"expired","resolved_by":"daemon""#) == .expired)
        #expect(try state(#""answerable":false,"resolution":"lost","resolved_by":"daemon""#) == .lost)
        #expect(try state(#""answerable":false,"resolution":"closed","resolved_by":"daemon""#) == .closed)
        let note = try decoder.decode(
            InboxItem.self,
            from: Data(#"{"id":"inb-2","kind":"notify","from":"docs","text":"Done","created_at":"","read":true,"replied":false}"#.utf8))
        #expect(note.askState == nil)
    }
}

@Suite struct QuotedReplyTests {
    @Test func splitsTheQuoteFromTheReply() {
        let reply = QuotedReply.split("> Build 3 is live for internal testing.\n> Told Prass.\n\nGreat, thanks")
        #expect(reply.quote == "Build 3 is live for internal testing. Told Prass.")
        #expect(reply.body == "Great, thanks")
    }

    @Test func leavesPlainTextAndBareQuotesAlone() {
        #expect(QuotedReply.split("No quote here").quote == nil)
        #expect(QuotedReply.split("> only a quote").quote == nil)
    }

    @Test func findsTheOriginalByItsOpeningWords() {
        let original = "Build 3 is live for internal testing.  Told Prass; the relay fix ships next."
        #expect(QuotedReply.matches(original, quote: "Build 3 is live for internal testing. Told Prass; the relay…"))
        #expect(!QuotedReply.matches("Something else entirely", quote: "Build 3 is live"))
    }
}
