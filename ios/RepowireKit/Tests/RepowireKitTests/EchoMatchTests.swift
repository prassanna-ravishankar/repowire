import Foundation
import Testing

@testable import RepowireKit

/// A thread draws each of the human's messages once, and a real repeat twice.
@Suite struct EchoMatchTests {
    struct Record: Equatable {
        var id: String?
        var text: String
        var at: TimeInterval
    }

    let start = Date(timeIntervalSince1970: 1_800_000_000)

    func kept(_ records: [Record], _ echoes: [EchoMatch.Echo], window: ClosedRange<TimeInterval> = EchoMatch.delivered) -> [Record] {
        EchoMatch.unmatched(
            records, id: \.id, text: \.text, date: { start.addingTimeInterval($0.at) }, echoes: echoes, window: window
        ).records
    }

    func echo(_ text: String, at: TimeInterval, id: String? = nil) -> EchoMatch.Echo {
        EchoMatch.Echo(messageId: id, text: text, date: start.addingTimeInterval(at))
    }

    @Test func aMessageItsTranscriptShowsIsNotDrawnAgain() {
        #expect(kept([Record(text: "ship it", at: 0)], [echo("ship it", at: 0.4)]).isEmpty)
    }

    @Test func twoIdenticalMessagesAMinuteApartBothShowWhenTheTranscriptHasOne() {
        let first = Record(text: "ok", at: 0)
        let second = Record(text: "ok", at: 60)
        // The transcript has only the second so far: the first still shows.
        #expect(kept([first, second], [echo("ok", at: 60.3)]) == [first])
        // Both echoed: neither is drawn again.
        #expect(kept([first, second], [echo("ok", at: 0.2), echo("ok", at: 60.2)]).isEmpty)
        // Neither echoed: both show.
        #expect(kept([first, second], []) == [first, second])
    }

    @Test func oneEchoStandsForOneMessageOnly() {
        let records = [Record(text: "ok", at: 0), Record(text: "ok", at: 0.5)]
        #expect(kept(records, [echo("ok", at: 0.6)]).count == 1)
    }

    @Test func aMessageSentWhileTheAgentWasBusyMatchesItsLaterTurn() {
        #expect(kept([Record(text: "stop", at: 0)], [echo("stop", at: 240)]).isEmpty)
        // A turn before the message, or long after, is not its echo.
        #expect(kept([Record(text: "stop", at: 0)], [echo("stop", at: -5)]).count == 1)
        #expect(kept([Record(text: "stop", at: 0)], [echo("stop", at: 3600)]).count == 1)
    }

    @Test func idsDecideWhenBothSidesHaveOne() {
        let record = Record(id: "msg-1", text: "ok", at: 0)
        #expect(kept([record], [echo("ok", at: 0.1, id: "msg-1")]).isEmpty)
        // Same words, another message's id: not this one's echo.
        #expect(kept([record], [echo("ok", at: 0.1, id: "msg-2")]) == [record])
        // A record that names its id never matches by words, not even an
        // unverified echo's (its sender is only claimed).
        #expect(kept([record], [echo("ok", at: 0.1)]) == [record])
        // An older daemon's record, without a msg- id, falls back to words, even against a verified echo.
        #expect(kept([Record(text: "ok", at: 0)], [echo("ok", at: 0.1, id: "msg-2")]).isEmpty)
    }

    @Test func thePhonesClockCanDifferFromTheDaemons() {
        let sent = Record(text: "ok", at: 0)
        #expect(kept([sent], [echo("ok", at: -12)], window: EchoMatch.recorded).isEmpty)
        #expect(kept([sent], [echo("ok", at: 90)], window: EchoMatch.recorded) == [sent])
    }

    @Test func wordsCompareTrimmed() {
        #expect(kept([Record(text: "  ok\n", at: 0)], [echo("ok", at: 0)]).isEmpty)
    }
}
