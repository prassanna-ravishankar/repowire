import Foundation

/// Which of the human's messages a thread still has to draw: those another
/// record of the same send does not already show. That other record is an
/// echo: the agent's transcript turn, or the daemon's record of a message
/// this phone sent. A verified echo names the message's id. Any other
/// matches by its words, inside the window its source can lag the record
/// by, nearest first, and stands for one message only. So "ok" sent twice a
/// minute apart stays twice even when only one of them has an echo yet.
// TODO(#891): once the daemon sends `message_id` on Direct items, match by
// ids only, with words kept just for an older daemon without the field.
public enum EchoMatch {
    public struct Echo: Hashable, Sendable {
        public var messageId: String?
        public var text: String
        public var date: Date?

        public init(messageId: String?, text: String, date: Date?) {
            self.messageId = messageId
            self.text = text
            self.date = date
        }
    }

    /// How long a transcript turn can follow the daemon's record of the
    /// message it delivered: a message sent while the agent is busy lands
    /// when its turn ends.
    public static let delivered: ClosedRange<TimeInterval> = -1...600
    /// Clock difference between this phone and the daemon.
    public static let recorded: ClosedRange<TimeInterval> = -30...30

    /// The records no echo stands for, in their order, and the echoes left
    /// over. `window` bounds an echo's time minus its record's.
    public static func unmatched<Record>(
        _ records: [Record], id: (Record) -> String?, text: (Record) -> String, date: (Record) -> Date?, echoes: [Echo],
        window: ClosedRange<TimeInterval>
    ) -> (records: [Record], echoes: [Echo]) {
        var matchedRecords = Set<Int>()
        var matchedEchoes = Set<Int>()
        // Ids first: exact.
        for (r, record) in records.enumerated() {
            guard let recordId = id(record),
                let e = echoes.indices.first(where: { !matchedEchoes.contains($0) && echoes[$0].messageId == recordId })
            else { continue }
            matchedRecords.insert(r)
            matchedEchoes.insert(e)
        }
        // Then words, nearest pair first. An undated side matches at any distance.
        var pairs: [(r: Int, e: Int, distance: TimeInterval)] = []
        for (r, record) in records.enumerated() where !matchedRecords.contains(r) {
            let words = normalized(text(record))
            let when = date(record)
            // A record with an id is matched by it alone when the echo has one too.
            let named = id(record) != nil
            for (e, echo) in echoes.enumerated()
            where !matchedEchoes.contains(e) && !(named && echo.messageId != nil) && echo.text == words {
                guard let when, let then = echo.date else {
                    pairs.append((r, e, .infinity))
                    continue
                }
                let lag = then.timeIntervalSince(when)
                if window.contains(lag) { pairs.append((r, e, abs(lag))) }
            }
        }
        for pair in pairs.sorted(by: { $0.distance < $1.distance })
        where !matchedRecords.contains(pair.r) && !matchedEchoes.contains(pair.e) {
            matchedRecords.insert(pair.r)
            matchedEchoes.insert(pair.e)
        }
        let kept = records.enumerated().filter { !matchedRecords.contains($0.offset) }.map(\.element)
        let left = echoes.enumerated().filter { !matchedEchoes.contains($0.offset) }.map(\.element)
        return (kept, left)
    }

    public static func normalized(_ text: String) -> String { text.trimmingCharacters(in: .whitespacesAndNewlines) }
}
