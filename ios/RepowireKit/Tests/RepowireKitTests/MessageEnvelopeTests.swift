import Testing

@testable import RepowireKit

/// Formats are the daemon's own (`formatInboundMessage`, daemon-go/hooks/ws.go)
/// plus Claude Code's inbox preamble, as seen in live transcripts.
@Suite struct MessageEnvelopeTests {
    @Test func `a peer message names its sender, kind and correlation id`() {
        let raw = """
            Another Claude session sent a message:
            <peer-message from="@orchestrator-claude-code" to="@backend" type="ask" correlation-id="ask-1" message-id="msg-1">
            Run the gates &amp; push &lt;now&gt;
            </peer-message>

            This came from another Claude session — not typed by your user.
            """
        let envelope = MessageEnvelope.parse(raw)
        #expect(envelope.sender == .peer("orchestrator-claude-code"))
        #expect(envelope.kind == .ask)
        #expect(envelope.correlationId == "ask-1")
        #expect(envelope.body == "Run the gates & push <now>")
        #expect(!envelope.isFromHuman)
    }

    @Test(arguments: ["dashboard", "telegram", "slack", "human"])
    func `a human surface's message is the human's`(surface: String) {
        let envelope = MessageEnvelope.parse("Another Claude session sent a message:\n@\(surface) → @backend: ship it\n↳ ack(\"ask-9\")")
        #expect(envelope.sender == .human(surface: surface))
        #expect(envelope.body == "ship it")
        #expect(envelope.isFromHuman)
    }

    @Test func `an answer's ack frame leaves the body and names the ask`() {
        let raw = """
            Another Claude session sent a message:
            <peer-message from="@human" to="@orchestrator" type="notify" message-id="msg-2">
            [ack #ask-8d66c18f from @human] Yes, ship it tonight.
            </peer-message>
            """
        let envelope = MessageEnvelope.parse(raw)
        #expect(envelope.isFromHuman)
        #expect(envelope.answers == "ask-8d66c18f")
        #expect(!envelope.declined)
        #expect(envelope.body == "Yes, ship it tonight.")
        let relayed = MessageEnvelope.parse("@telegram → @backend: [declined #ask-3 from @telegram via @orchestrator] Not now")
        #expect(relayed.answers == "ask-3")
        #expect(relayed.declined)
        #expect(relayed.body == "Not now")
        #expect(MessageEnvelope.parse("@human: [ack is a word] here").answers == nil)
    }

    @Test func `a human line without a recipient still parses`() {
        #expect(MessageEnvelope.parse("@telegram: hello").sender == .human(surface: "telegram"))
    }

    @Test func `a recall folds into its own kind, without the markers`() {
        let envelope = MessageEnvelope.parse(
            "Another Claude session sent a message:\n@human → @orchestrator: [repowire recall]\n- memory/a.md: one\n[/repowire recall]")
        #expect(envelope.kind == .recall)
        #expect(envelope.body == "- memory/a.md: one")
    }

    /// The live shape from build 8: the daemon puts the orchestrator's recall in
    /// front of the human's message, and the message was dropped.
    @Test(arguments: ["dashboard", "telegram", "human"])
    func `a human message after a recall keeps its text`(surface: String) {
        let raw = """
            Another Claude session sent a message:
            @\(surface) → @orchestrator-claude-code: [repowire recall]
            - memory/dashboard_notify_by_default.md: # Dashboard send defaults to notify
            [/repowire recall]

            Nice, test
            ↳ ack("ask-6731225c")
            """
        let envelope = MessageEnvelope.parse(raw)
        #expect(envelope.sender == .human(surface: surface))
        #expect(envelope.kind == .message)
        #expect(envelope.body == "Nice, test")
        #expect(envelope.recall == "- memory/dashboard_notify_by_default.md: # Dashboard send defaults to notify")
    }

    @Test func `a peer message after a recall keeps its text`() {
        let raw =
            "<peer-message from=\"@ios\" type=\"ask\" correlation-id=\"ask-2\">\n[repowire recall]\n- memory/a.md: one\n[/repowire recall]\n\nShip it?\n</peer-message>"
        let envelope = MessageEnvelope.parse(raw)
        #expect(envelope.sender == .peer("ios"))
        #expect(envelope.kind == .ask)
        #expect(envelope.body == "Ship it?")
        #expect(envelope.recall == "- memory/a.md: one")
    }

    @Test func `text without an envelope was typed in the terminal`() {
        let envelope = MessageEnvelope.parse("Move the session store to SQLite.")
        #expect(envelope.sender == .terminal)
        #expect(envelope.kind == .message)
        #expect(envelope.body == "Move the session store to SQLite.")
        #expect(envelope.isFromHuman)
    }

    @Test func `a peer message from a human surface counts as the human's`() {
        let envelope = MessageEnvelope.parse("<peer-message from=\"@dashboard\" type=\"ask\">\nHey you\n</peer-message>")
        #expect(envelope.sender == .human(surface: "dashboard"))
        #expect(envelope.kind == .ask)
    }

    @Test func `agent turns have no envelope`() {
        let turn = TranscriptTurn(
            role: "assistant", text: "@human → @x: not parsed", timestamp: "t", sessionId: "s", turnId: "1", toolCalls: nil)
        #expect(turn.envelope == nil)
    }
}

@Suite struct ReadableErrorTests {
    @Test func `an oversized relay response reads as plain words, with the reason kept`() {
        let error = MeshError.server(status: 502, message: "Response from /jobs is larger than the relay carries (12534784 bytes)")
        #expect(error.errorDescription == "That was too much to send to your phone at once.")
        #expect(error.detail?.contains("/jobs") == true)
    }

    @Test(arguments: [502, 503, 504, 500])
    func `gateway failures never surface raw relay text`(status: Int) {
        let error = MeshError.server(
            status: status, message: "The origin web server returned an invalid or incomplete response to Cloudflare.")
        #expect(error.errorDescription?.contains("Cloudflare") == false)
    }

    @Test func `an open ask needs a reply until someone answers it`() {
        var item = InboxItem(id: "i", kind: "ask", from: "orch", text: "ok?", answerable: true)
        #expect(item.needsReply)
        item.replied = true
        #expect(!item.needsReply)
        #expect(!InboxItem(id: "j", kind: "answer", from: "orch", text: "done").needsReply)
        #expect(!InboxItem(id: "k", kind: "ask", from: "orch", text: "old", answerable: false).needsReply)
    }
}

@Suite struct TimestampTests {
    @Test(arguments: [
        ("2026-11-30T03:25:40Z", 1_796_009_140.0),
        ("2026-11-30T03:46:58.039Z", 1_796_010_418.039),
        ("2026-11-30T03:25:40.94053Z", 1_796_009_140.94),
        ("2026-11-30T03:25:40.962551+00:00", 1_796_009_140.962),
    ])
    func `parses every form the daemon sends`(stamp: String, seconds: Double) throws {
        let date = try #require(MeshEvent.parseDate(stamp))
        #expect(abs(date.timeIntervalSince1970 - seconds) < 0.01)
    }

    @Test func `sorting a conversation by date stays cheap`() {
        // The regression behind the build 5 crash: a formatter per comparison.
        let stamps = (0..<150).map { "2026-11-30T03:\(10 + $0 % 40):\(10 + $0 % 50).94053Z" }
        let clock = ContinuousClock()
        let elapsed = clock.measure {
            for _ in 0..<20 { _ = stamps.sorted { (MeshEvent.parseDate($0) ?? .distantPast) < (MeshEvent.parseDate($1) ?? .distantPast) } }
        }
        #expect(elapsed < .milliseconds(200), "20 sorts of 150 timestamps took \(elapsed)")
    }
}
