import Foundation

/// A terminal colour as a pane gives it (SGR). The 16 named colours (0 to 7,
/// bright 8 to 15) are the theme's to choose; the 256-colour cube, its greys
/// and truecolour are fixed values.
public enum TerminalColor: Hashable, Sendable {
    case indexed(UInt8)
    case rgb(UInt8, UInt8, UInt8)

    /// The colour's fixed value; nil for the 16 named ones, which the theme gives.
    public var components: (red: UInt8, green: UInt8, blue: UInt8)? {
        switch self {
        case .rgb(let red, let green, let blue): return (red, green, blue)
        case .indexed(let index) where index < 16: return nil
        case .indexed(let index) where index < 232:
            // The 6 × 6 × 6 cube, as xterm draws it.
            let levels: [UInt8] = [0, 95, 135, 175, 215, 255]
            let cube = Int(index) - 16
            return (levels[cube / 36], levels[cube / 6 % 6], levels[cube % 6])
        case .indexed(let index):
            let grey = UInt8(8 + 10 * (Int(index) - 232))
            return (grey, grey, grey)
        }
    }
}

/// How a run of a pane's text is drawn: SGR's attributes, nothing else.
public struct TerminalStyle: Hashable, Sendable {
    public var foreground: TerminalColor?
    public var background: TerminalColor?
    public var bold = false
    public var dim = false
    public var italic = false
    public var underline = false
    public var inverse = false
    public var strikethrough = false
    /// Drawn hidden (SGR 8): the text is there, its ink isn't.
    public var conceal = false

    public init() {}

    public static let plain = TerminalStyle()
}

/// A run's TerminalStyle, on a pane line's AttributedString. Plain text has none.
public enum TerminalStyleAttribute: AttributedStringKey {
    public typealias Value = TerminalStyle
    public static let name = "repowire.terminalStyle"
}

/// A pane's screen (#665): its physical rows, each the text it shows with
/// its SGR style, as `GET /peers/{peer}/pane` sends it. Every escape other
/// than SGR, and every control character, is dropped; a malformed or cut
/// sequence is dropped whole, never shown. A row never draws wider than the
/// pane: a character that would cross its last column is left off, as the
/// terminal would.
public struct TerminalScreen: Equatable, Sendable {
    public let cols: Int
    /// Exactly the pane's rows, top to bottom.
    public let lines: [AttributedString]

    public init(text: String, cols: Int, rows: Int) {
        self.cols = cols
        var parser = Parser(cols: cols)
        var lines = text.split(separator: "\n", omittingEmptySubsequences: false).prefix(max(0, rows)).map { parser.line($0) }
        while lines.count < rows { lines.append(AttributedString()) }
        self.lines = lines
    }

    /// A row as VoiceOver should read it, or nil to skip it. A value the
    /// daemon masked (a run of `•`, one per cell) reads "hidden value", not
    /// sixteen bullets. Box drawing and block elements are frame, not words,
    /// so they're dropped, and a row with nothing else to read is skipped.
    public static func spoken(_ row: String) -> String? {
        var words = ""
        var bullets = 0
        func endBullets() {
            if bullets > 1 { words += "hidden value" } else if bullets == 1 { words += "•" }
            bullets = 0
        }
        for character in row {
            if character == "•" {
                bullets += 1
                continue
            }
            endBullets()
            if character.unicodeScalars.allSatisfy({ (0x2500...0x259F).contains($0.value) }) {
                words += " "
            } else {
                words.append(character)
            }
        }
        endBullets()
        let read = words.split(whereSeparator: \.isWhitespace).joined(separator: " ")
        return read.isEmpty ? nil : read
    }

    /// The cells a character takes on a terminal's grid: 2 for East Asian
    /// wide and full-width characters and emoji, 0 for a mark that joins
    /// the character before it, else 1.
    public static func cells(_ character: Character) -> Int {
        let scalars = character.unicodeScalars
        guard let first = scalars.first else { return 0 }
        if scalars.contains(where: { $0.value == 0xFE0F }) { return 2 }
        if scalars.contains(where: { wide($0) || $0.properties.isEmojiPresentation }) { return 2 }
        switch first.properties.generalCategory {
        case .nonspacingMark, .enclosingMark, .format: return 0
        default: return 1
        }
    }

    /// East Asian Wide and Fullwidth, by block.
    private static func wide(_ scalar: Unicode.Scalar) -> Bool {
        switch scalar.value {
        case 0x1100...0x115F, 0x2E80...0x303E, 0x3041...0x33FF, 0x3400...0x4DBF, 0x4E00...0x9FFF, 0xA000...0xA4CF,
            0xAC00...0xD7A3, 0xF900...0xFAFF, 0xFE30...0xFE4F, 0xFF00...0xFF60, 0xFFE0...0xFFE6, 0x20000...0x2FFFD,
            0x30000...0x3FFFD:
            return true
        default:
            return false
        }
    }

    /// Reads lines in order: a style carries from one line to the next, as
    /// on the terminal.
    private struct Parser {
        let cols: Int
        var style = TerminalStyle.plain

        mutating func line(_ raw: Substring) -> AttributedString {
            var out = AttributedString()
            var pending = ""
            var used = 0
            var full = false
            func flush(_ style: TerminalStyle) {
                guard !pending.isEmpty else { return }
                var run = AttributedString(pending)
                if style != .plain { run[TerminalStyleAttribute.self] = style }
                out.append(run)
                pending = ""
            }
            var characters = raw[...]
            while let character = characters.first {
                characters = characters.dropFirst()
                if character == "\u{1B}" {
                    let before = style
                    characters = escape(characters)
                    if style != before { flush(before) }
                    continue
                }
                guard !full,
                    character.unicodeScalars.allSatisfy({ $0.value >= 0x20 && $0.value != 0x7F && !(0x80..<0xA0).contains($0.value) })
                else { continue }
                let width = TerminalScreen.cells(character)
                if used + width > cols {
                    full = true
                    continue
                }
                used += width
                pending.append(character)
            }
            flush(style)
            return out
        }

        /// Reads an escape after its ESC and returns what follows it. A CSI
        /// ending in m sets the style; any other sequence (an OSC to its BEL
        /// or ST, a two-character escape), or a cut one, is dropped, as the
        /// daemon's own pane filter reads them.
        mutating func escape(_ rest: Substring) -> Substring {
            guard rest.first == "[" else { return Self.other(rest) }
            var parameters = ""
            var index = rest.index(after: rest.startIndex)
            while index < rest.endIndex {
                let character = rest[index]
                guard let scalar = character.unicodeScalars.first, character.unicodeScalars.count == 1 else { return rest[index...] }
                switch scalar.value {
                case 0x30...0x3F:
                    parameters.unicodeScalars.append(scalar)
                case 0x20...0x2F:
                    // An intermediate byte: not SGR. Read to its end, apply nothing.
                    parameters = "\u{0}"
                case 0x40...0x7E:
                    if scalar == "m", !parameters.contains("\u{0}") { apply(parameters) }
                    return rest[rest.index(after: index)...]
                default:
                    // Not part of a CSI: the sequence was cut here.
                    return rest[index...]
                }
                index = rest.index(after: index)
            }
            return rest[rest.endIndex...]
        }

        /// An escape that isn't a CSI: an OSC runs to BEL or ST (ESC \); any other
        /// is intermediates (space to /) and one final character.
        static func other(_ rest: Substring) -> Substring {
            var rest = rest
            if rest.first == "]" {
                while let character = rest.first {
                    rest = rest.dropFirst()
                    if character == "\u{7}" { break }
                    if character == "\u{1B}" {
                        if rest.first == "\\" { rest = rest.dropFirst() }
                        break
                    }
                }
                return rest
            }
            while let scalar = rest.first?.unicodeScalars.first, (0x20...0x2F).contains(scalar.value) { rest = rest.dropFirst() }
            if let scalar = rest.first?.unicodeScalars.first, (0x30...0x7E).contains(scalar.value) { rest = rest.dropFirst() }
            return rest
        }

        /// SGR's parameters: `;` between them, `:` between one's sub-parameters.
        mutating func apply(_ parameters: String) {
            guard !parameters.contains(where: { $0 == "<" || $0 == "=" || $0 == ">" || $0 == "?" }) else { return }
            let groups = parameters.split(separator: ";", omittingEmptySubsequences: false).map { group in
                group.split(separator: ":", omittingEmptySubsequences: false).map { Int($0.prefix(6)) ?? 0 }
            }
            var index = 0
            while index < groups.count {
                let group = groups[index]
                index += 1
                switch group[0] {
                case 0: style = .plain
                case 1: style.bold = true
                case 2: style.dim = true
                case 3: style.italic = true
                case 4: style.underline = group.count < 2 || group[1] != 0
                case 7: style.inverse = true
                case 8: style.conceal = true
                case 9: style.strikethrough = true
                case 21: style.underline = true
                case 22: (style.bold, style.dim) = (false, false)
                case 23: style.italic = false
                case 24: style.underline = false
                case 27: style.inverse = false
                case 28: style.conceal = false
                case 29: style.strikethrough = false
                case 30...37: style.foreground = .indexed(UInt8(group[0] - 30))
                case 39: style.foreground = nil
                case 40...47: style.background = .indexed(UInt8(group[0] - 40))
                case 49: style.background = nil
                case 90...97: style.foreground = .indexed(UInt8(group[0] - 90 + 8))
                case 100...107: style.background = .indexed(UInt8(group[0] - 100 + 8))
                case 38, 48, 58:
                    // An extended colour: in its sub-parameters, or in the
                    // parameters after it. 58 (underline colour) is read and
                    // dropped, so its numbers aren't taken for attributes.
                    let color: TerminalColor?
                    if group.count > 1 {
                        color = Self.extended(Array(group.dropFirst()), colon: true).color
                    } else {
                        let read = Self.extended(groups[index...].map { $0[0] }, colon: false)
                        color = read.color
                        index += read.used
                        if read.used == 0 { return }
                    }
                    if group[0] == 38 { style.foreground = color ?? style.foreground }
                    if group[0] == 48 { style.background = color ?? style.background }
                default: break
                }
            }
        }

        /// `5;n` or `2;r;g;b` (with `:`, `2` may carry a colour space id
        /// first). Returns the colour, if valid, and how many parameters it
        /// read; 0 read means the rest can't be told apart, so it stops.
        static func extended(_ values: [Int], colon: Bool) -> (color: TerminalColor?, used: Int) {
            guard let kind = values.first else { return (nil, 0) }
            func byte(_ value: Int) -> UInt8? { (0...255).contains(value) ? UInt8(value) : nil }
            switch kind {
            case 5:
                guard values.count >= 2 else { return (nil, 0) }
                return (byte(values[1]).map(TerminalColor.indexed), 2)
            case 2:
                let channels = colon && values.count >= 5 ? Array(values.suffix(3)) : Array(values.dropFirst().prefix(3))
                guard channels.count == 3 else { return (nil, 0) }
                let used = colon ? values.count : 4
                guard let red = byte(channels[0]), let green = byte(channels[1]), let blue = byte(channels[2]) else { return (nil, used) }
                return (.rgb(red, green, blue), used)
            default:
                return (nil, 0)
            }
        }
    }
}
