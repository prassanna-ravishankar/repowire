import Foundation

/// One tool call read whole (`GET /peers/{peer}/tool-calls/{call_id}`): what
/// it was given and what it did. `kind` says which part is set: an edit's
/// diff, a command's output and exit status, a search's hits, or any other
/// tool's result text. Each part says when the daemon cut it.
public struct ToolCallDetail: Decodable, Hashable, Sendable {
    public var id: String
    public var name: String
    public var server: String?
    public var tool: String?
    public var status: TranscriptTurn.ToolCall.Status?
    public var error: String?
    public var kind: String
    public var input: String
    public var inputTruncated: Bool?
    public var edit: Edit?
    public var bash: Bash?
    public var search: Search?
    public var result: Result?

    public struct Edit: Decodable, Hashable, Sendable {
        public var files: [File]
        public var truncated: Bool?

        public struct File: Decodable, Hashable, Sendable {
            public var path: String
            /// `create`, `update` or `delete`.
            public var change: String
            public var hunks: [Hunk]

            public init(path: String, change: String, hunks: [Hunk]) {
                self.path = path
                self.change = change
                self.hunks = hunks
            }

            /// Lines added and removed, as a diff's header counts them.
            public var counts: (added: Int, removed: Int) {
                hunks.reduce(into: (0, 0)) { total, hunk in
                    for line in hunk.lines {
                        if line.hasPrefix("+") { total.0 += 1 } else if line.hasPrefix("-") { total.1 += 1 }
                    }
                }
            }
        }

        /// A unified diff's hunk: each line keeps its mark, " ", "-" or "+".
        public struct Hunk: Decodable, Hashable, Sendable {
            public var oldStart: Int
            public var newStart: Int
            public var lines: [String]

            public init(oldStart: Int, newStart: Int, lines: [String]) {
                self.oldStart = oldStart
                self.newStart = newStart
                self.lines = lines
            }
        }

        public init(files: [File], truncated: Bool = false) {
            self.files = files
            self.truncated = truncated
        }
    }

    public struct Bash: Decodable, Hashable, Sendable {
        public var command: String
        public var output: String
        /// Nil while running, when interrupted, or when none was recorded.
        public var exitCode: Int?
        public var truncated: Bool?

        public init(command: String, output: String, exitCode: Int?, truncated: Bool = false) {
            self.command = command
            self.output = output
            self.exitCode = exitCode
            self.truncated = truncated
        }
    }

    public struct Search: Decodable, Hashable, Sendable {
        public var pattern: String
        public var hits: [Hit]
        public var truncated: Bool?

        /// A matching line, or a matching file (no line).
        public struct Hit: Decodable, Hashable, Sendable {
            public var path: String
            public var line: Int?
            public var text: String?

            public init(path: String, line: Int? = nil, text: String? = nil) {
                self.path = path
                self.line = line
                self.text = text
            }
        }

        public init(pattern: String, hits: [Hit], truncated: Bool = false) {
            self.pattern = pattern
            self.hits = hits
            self.truncated = truncated
        }
    }

    public struct Result: Decodable, Hashable, Sendable {
        public var text: String
        public var truncated: Bool?

        public init(text: String, truncated: Bool = false) {
            self.text = text
            self.truncated = truncated
        }
    }

    public init(
        id: String, name: String, server: String? = nil, tool: String? = nil, status: TranscriptTurn.ToolCall.Status, error: String? = nil,
        kind: String, input: String, edit: Edit? = nil, bash: Bash? = nil, search: Search? = nil, result: Result? = nil
    ) {
        self.id = id
        self.name = name
        self.server = server
        self.tool = tool
        self.status = status
        self.error = error
        self.kind = kind
        self.input = input
        self.edit = edit
        self.bash = bash
        self.search = search
        self.result = result
    }

    public var state: TranscriptTurn.ToolCall.Status { status ?? .done }
}
