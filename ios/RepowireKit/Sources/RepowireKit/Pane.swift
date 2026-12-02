import Foundation

/// The visible screen of a peer's tmux pane, as the daemon captured it
/// (`GET /peers/{peer_id}/pane`, #665). A snapshot, never a live view.
public struct PaneSnapshot: Decodable, Hashable, Sendable {
    public var paneId: String?
    public var cols: Int
    public var rows: Int
    public var capturedAt: String
    /// Rows joined by newlines; SGR colour escapes kept, other controls stripped.
    public var text: String

    public init(paneId: String?, cols: Int, rows: Int, capturedAt: String, text: String) {
        self.paneId = paneId
        self.cols = cols
        self.rows = rows
        self.capturedAt = capturedAt
        self.text = text
    }

    public var date: Date? { MeshEvent.parseDate(capturedAt) }
}

/// Why there is no snapshot, as the daemon says it: a code to act on and a
/// sentence for a person. Each one is shown as itself, never "No pane".
public struct PaneUnavailable: LocalizedError, Hashable, Sendable {
    /// `missing_pane`, `pane_not_live`, `pane_metadata_mismatch`,
    /// `agent_not_in_pane`, `tmux_failed` or `too_large`; `unsupported`
    /// when the daemon has no pane route at all.
    public var code: String
    public var hint: String

    public init(code: String, hint: String) {
        self.code = code
        self.hint = hint
    }

    /// What the person reads: plain words from the code. The daemon's `hint`
    /// is for operators and stays out of the app.
    public var errorDescription: String? { message }

    public var title: String {
        switch code {
        case "unsupported": "Needs a laptop update"
        case "missing_pane": "No terminal"
        default: "Terminal unavailable"
        }
    }

    public var message: String {
        switch code {
        case "unsupported": "Update Repowire on your computer to see an agent's terminal here."
        case "missing_pane": "This agent doesn't run in a terminal."
        case "peer_not_found": "This agent isn't on the mesh any more."
        case "ownership_unbound", "missing_ownership", "ownership_identity_mismatch", "ownership_peer_mismatch",
            "ownership_machine_mismatch", "pane_identity_mismatch":
            "Repowire can't confirm this terminal belongs to this agent."
        case "pane_not_live": "The agent's terminal isn't running."
        case "pane_changed": "The terminal restarted. Try again."
        case "ambiguous_peer", "cross_host": "This agent runs on another machine, or more than one matches."
        case "too_large": "The terminal window is too big to show."
        case "too_many_viewers": "Too many people are watching this terminal. Try again shortly."
        default: "Couldn't read the terminal."
        }
    }

    /// Worth a retry: a passing state rather than a fact about the agent.
    public var retryable: Bool { !["missing_pane", "peer_not_found", "too_large", "ambiguous_peer", "cross_host"].contains(code) }

    /// The agent has no pane at all (an ACP or app-server session), as
    /// opposed to a pane that could not be read.
    public var noPane: Bool { code == "missing_pane" }

    /// The daemon on the computer predates the terminal view.
    public static let unsupported = PaneUnavailable(code: "unsupported", hint: "the daemon has no pane route")

    public var needsUpdate: Bool { code == Self.unsupported.code }
}

/// One styled stretch of terminal text.
public struct TerminalRun: Hashable, Sendable {
    public enum Colour: Hashable, Sendable {
        /// 0 to 255: the 16 named colours, then the 6×6×6 cube and the grey ramp.
        case indexed(Int)
        case rgb(UInt8, UInt8, UInt8)
    }

    public struct Style: Hashable, Sendable {
        public var foreground: Colour?
        public var background: Colour?
        public var bold = false
        public var dim = false
        public var italic = false
        public var underline = false
        public var inverse = false

        public init() {}
    }

    public var text: String
    public var style: Style
}

/// Splits terminal text into styled runs by its SGR escapes (`ESC[…m`). Any
/// other escape sequence is dropped, so stray controls never reach the screen.
public enum SGR {
    public static func runs(_ text: String) -> [TerminalRun] {
        var runs: [TerminalRun] = []
        var style = TerminalRun.Style()
        var current = ""
        let scalars = Array(text.unicodeScalars)
        var index = 0
        func flush() {
            guard !current.isEmpty else { return }
            if let last = runs.last, last.style == style {
                runs[runs.count - 1].text += current
            } else {
                runs.append(TerminalRun(text: current, style: style))
            }
            current = ""
        }
        while index < scalars.count {
            let scalar = scalars[index]
            guard scalar == "\u{1B}" else {
                current.unicodeScalars.append(scalar)
                index += 1
                continue
            }
            // ESC [ params final: a CSI sequence. Only `m` (SGR) is kept.
            guard index + 1 < scalars.count, scalars[index + 1] == "[" else {
                index += 2
                continue
            }
            var end = index + 2
            while end < scalars.count, !(0x40...0x7E).contains(scalars[end].value) { end += 1 }
            guard end < scalars.count else { break }
            if scalars[end] == "m" {
                flush()
                let params = String(String.UnicodeScalarView(scalars[(index + 2)..<end]))
                apply(params, to: &style)
            }
            index = end + 1
        }
        flush()
        return runs
    }

    static func apply(_ params: String, to style: inout TerminalRun.Style) {
        var codes = params.split(separator: ";", omittingEmptySubsequences: false).map { Int($0) ?? 0 }
        if codes.isEmpty { codes = [0] }
        var index = 0
        func colour() -> TerminalRun.Colour? {
            guard index + 1 < codes.count else { return nil }
            if codes[index + 1] == 5, index + 2 < codes.count {
                defer { index += 2 }
                return .indexed(min(max(codes[index + 2], 0), 255))
            }
            if codes[index + 1] == 2, index + 4 < codes.count {
                defer { index += 4 }
                let clamp = { (value: Int) in UInt8(min(max(value, 0), 255)) }
                return .rgb(clamp(codes[index + 2]), clamp(codes[index + 3]), clamp(codes[index + 4]))
            }
            return nil
        }
        while index < codes.count {
            let code = codes[index]
            switch code {
            case 0: style = TerminalRun.Style()
            case 1: style.bold = true
            case 2: style.dim = true
            case 3: style.italic = true
            case 4: style.underline = true
            case 7: style.inverse = true
            case 22:
                style.bold = false
                style.dim = false
            case 23: style.italic = false
            case 24: style.underline = false
            case 27: style.inverse = false
            case 30...37: style.foreground = .indexed(code - 30)
            case 38: style.foreground = colour()
            case 39: style.foreground = nil
            case 40...47: style.background = .indexed(code - 40)
            case 48: style.background = colour()
            case 49: style.background = nil
            case 90...97: style.foreground = .indexed(code - 90 + 8)
            case 100...107: style.background = .indexed(code - 100 + 8)
            default: break
            }
            index += 1
        }
    }
}
