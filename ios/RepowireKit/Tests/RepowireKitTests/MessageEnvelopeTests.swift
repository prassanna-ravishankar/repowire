import Testing

@testable import RepowireKit

/// What the app makes of a provenance body: the daemon's frame on an answer
/// and its recall block are plumbing, never part of the message.
@Suite struct MessageEnvelopeTests {
    private func envelope(_ sender: Provenance.Sender, _ body: String) -> MessageEnvelope {
        MessageEnvelope(provenance: Provenance(sender: sender, verified: true, messageKind: "notify", body: body), text: body)
    }

    @Test func `an answer's ack frame leaves the body and names the ask`() {
        let acked = envelope(.init(kind: "peer", name: "human"), "[ack #ask-8d66c18f from @human] Yes, ship it tonight.")
        #expect(acked.isFromHuman)
        #expect(acked.answers == "ask-8d66c18f")
        #expect(!acked.declined)
        #expect(acked.body == "Yes, ship it tonight.")
        let relayed = envelope(
            .init(kind: "human", name: "telegram", surface: "telegram"), "[declined #ask-3 from @telegram via @orchestrator] Not now")
        #expect(relayed.answers == "ask-3")
        #expect(relayed.declined)
        #expect(relayed.body == "Not now")
        #expect(envelope(.init(kind: "human", name: "human"), "[ack is a word] here").answers == nil)
    }

    @Test(arguments: ["dashboard", "telegram", "slack", "human"])
    func `a peer message from a human surface counts as the human's`(surface: String) {
        let message = envelope(.init(kind: "peer", name: surface), "Hey you")
        #expect(message.sender == .human(surface: surface))
        #expect(message.isFromHuman)
    }

    /// The live shape from build 8: the daemon put the orchestrator's recall in
    /// front of the human's message, and the message was dropped.
    @Test func `a message after a recall keeps its text`() {
        let text = "[repowire recall]\n- memory/a.md: one\n[/repowire recall]\n\nNice, test"
        #expect(MessageEnvelope.withoutRecall(text) == "Nice, test")
        #expect(MessageEnvelope.withoutRecall("[repowire recall]\n- memory/a.md: one\n[/repowire recall]") == "- memory/a.md: one")
        #expect(MessageEnvelope.withoutRecall("Ship it?") == "Ship it?")
    }

    @Test func `agent turns have no envelope`() {
        var turn = TranscriptTurn(
            role: "assistant", text: "@human → @x: not parsed", timestamp: "t", sessionId: "s", turnId: "1", toolCalls: nil)
        turn.provenance = Provenance(sender: .init(kind: "human", name: "human"))
        #expect(turn.envelope == nil)
    }
}

@Suite struct ReadableErrorTests {
    @Test func `an oversized relay response reads as plain words, with the reason kept`() {
        let error = MeshError.server(status: 502, message: "Response from /jobs is larger than the relay carries (12534784 bytes)")
        #expect(error.errorDescription == "That was too much to send to your phone at once.")
        #expect(error.detail?.contains("/jobs") == true)
    }

    /// Every 409 read as a shared name; one on an ask held on another
    /// machine told the human the wrong thing (#1146).
    @Test func `a conflict reads as the daemon's own sentence`() {
        let held = "Ask ask-1 is held on machine beta (@bob); it closes when answered there."
        #expect(MeshError.server(status: 409, message: held).errorDescription == held)
        #expect(MeshError.server(status: 409, message: "").errorDescription == "More than one agent has that name.")
        #expect(MeshError.server(status: 409, message: "held_elsewhere").errorDescription == "More than one agent has that name.")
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
