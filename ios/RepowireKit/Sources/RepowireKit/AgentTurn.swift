import Foundation

/// One agent turn as the daemon summarises it from the agent's transcript,
/// on the last item the agent sent in it (`turn` on a Direct item, #1013).
public struct AgentTurn: Codable, Hashable, Sendable {
    public var sessionId: String
    public var turnId: String
    public var startedAt: String
    /// Absent while the turn runs.
    public var endedAt: String?
    /// The turn's own tool calls; a subagent's are not counted.
    public var tools: Int
    /// The calls that started a subagent.
    public var subagents: Int
    /// A finished turn's done card, from its own tool calls; absent while it
    /// runs or when it changed, tested and opened nothing.
    public var result: Result?

    public init(
        sessionId: String, turnId: String, startedAt: String, endedAt: String? = nil, tools: Int, subagents: Int, result: Result? = nil
    ) {
        self.sessionId = sessionId
        self.turnId = turnId
        self.startedAt = startedAt
        self.endedAt = endedAt
        self.tools = tools
        self.subagents = subagents
        self.result = result
    }

    /// What the turn did, each part absent when it didn't.
    public struct Result: Codable, Hashable, Sendable {
        public var changes: Changes?
        public var tests: Tests?
        public var pr: String?

        public init(changes: Changes? = nil, tests: Tests? = nil, pr: String? = nil) {
            self.changes = changes
            self.tests = tests
            self.pr = pr
        }

        public struct Changes: Codable, Hashable, Sendable {
            public var added: Int
            public var removed: Int
            public var files: Int

            public init(added: Int, removed: Int, files: Int) {
                self.added = added
                self.removed = removed
                self.files = files
            }
        }

        /// The turn's last test run. `passed` is nil when its result isn't
        /// known (a pipe or a later step after it): it ran, no verdict.
        public struct Tests: Codable, Hashable, Sendable {
            public var command: String
            public var passed: Bool?

            public init(command: String, passed: Bool?) {
                self.command = command
                self.passed = passed
            }
        }

        /// The pull request's number, from its URL: "#1072".
        public var prNumber: String? {
            guard let pr, let last = URL(string: pr)?.lastPathComponent, Int(last) != nil else { return nil }
            return "#\(last)"
        }
    }

    /// The timeline's anchor for it (`around`), as its items name turns.
    public var anchor: String { "\(sessionId):\(turnId)" }
    public var start: Date? { MeshEvent.parseDate(startedAt) }
    public var end: Date? { endedAt.flatMap(MeshEvent.parseDate) }
    public var isRunning: Bool { endedAt == nil }
}

/// A turn in one line, in the web's words (docs/use/features/dashboard.md):
/// "Worked 3m · 6 tools · 1 subagent · 14:32", or "Working 1m · 3 tools"
/// while it runs. The clock time is the caller's, in the phone's format.
public enum TurnSummary {
    public static func line(_ turn: AgentTurn, now: Date, clock: (Date) -> String) -> String {
        var parts: [String] = []
        let verb = turn.isRunning ? "Working" : "Worked"
        if let start = turn.start, let end = turn.end ?? (turn.isRunning ? now : nil) {
            parts.append("\(verb) \(duration(end.timeIntervalSince(start)))")
        } else {
            parts.append(verb)
        }
        if let counts = counts(tools: turn.tools, subagents: turn.subagents) { parts.append(counts) }
        if let end = turn.end { parts.append(clock(end)) }
        return parts.joined(separator: " · ")
    }

    /// Seconds under a minute, then "3m", "1h 02m": a summary drops seconds
    /// past a minute; each call keeps its precise time.
    public static func duration(_ seconds: TimeInterval) -> String {
        let total = Int(max(0, seconds))
        if total < 60 { return "\(total)s" }
        let minutes = total / 60
        if minutes < 60 { return "\(minutes)m" }
        return "\(minutes / 60)h " + String(format: "%02dm", minutes % 60)
    }

    /// "6 tools · 1 subagent": a zero part is left out; nil when both are.
    public static func counts(tools: Int, subagents: Int) -> String? {
        var parts: [String] = []
        if tools > 0 { parts.append(tools == 1 ? "1 tool" : "\(tools) tools") }
        if subagents > 0 { parts.append(subagents == 1 ? "1 subagent" : "\(subagents) subagents") }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }

    /// When a running turn's line next changes: each second under a minute,
    /// then on each minute of its age.
    public static func nextTick(_ turn: AgentTurn, after now: Date) -> Date? {
        guard turn.isRunning, let start = turn.start else { return nil }
        let age = now.timeIntervalSince(start)
        if age < 60 { return now.addingTimeInterval(1 - age.truncatingRemainder(dividingBy: 1)) }
        return now.addingTimeInterval(60 - age.truncatingRemainder(dividingBy: 60))
    }
}
