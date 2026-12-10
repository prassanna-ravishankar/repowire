import Foundation
import Testing

@testable import RepowireKit

/// Panes as tmux 3.5a captured them (`capture-pane -p -e`), in the shared
/// pane corpus (testdata/pane/), and SGR's edge cases by hand.
struct TerminalScreenTests {
    private static func corpus(_ name: String) throws -> String {
        let url = URL(filePath: #filePath).deletingLastPathComponent()
            .appending(path: "../../../../testdata/pane/\(name)").standardizedFileURL
        return try String(contentsOf: url, encoding: .utf8)
    }

    /// A line as its runs: text, and its style (nil: plain).
    private static func runs(_ line: AttributedString) -> [(text: String, style: TerminalStyle?)] {
        line.runs.map { (String(line[$0.range].characters), $0[TerminalStyleAttribute.self]) }
    }

    private static func style(_ edit: (inout TerminalStyle) -> Void) -> TerminalStyle {
        var style = TerminalStyle()
        edit(&style)
        return style
    }

    private static func screen(_ text: String, cols: Int = 80) -> TerminalScreen {
        TerminalScreen(text: text, cols: cols, rows: text.split(separator: "\n", omittingEmptySubsequences: false).count)
    }

    private static func text(_ line: AttributedString) -> String { String(line.characters) }

    private static func rgb(_ color: TerminalColor) -> [UInt8]? { color.components.map { [$0.red, $0.green, $0.blue] } }

    @Test func `a captured screen keeps its rows, its text and every colour, and shows no escape`() throws {
        let screen = TerminalScreen(text: try Self.corpus("colours.txt"), cols: 80, rows: 12)
        #expect(screen.lines.count == 12)
        #expect(screen.lines.allSatisfy { !Self.text($0).contains("\u{1B}") })
        #expect(Self.text(screen.lines[0]) == "Plain text, then the 16 colours:")
        #expect(Self.runs(screen.lines[0]).allSatisfy { $0.style == nil })

        let named = Self.runs(screen.lines[1]).filter { $0.style != nil }
        #expect(named.map(\.text) == ["30", "31", "32", "33", "34", "35", "36", "37"])
        #expect(named.map { $0.style?.foreground } == (0...7).map { TerminalColor.indexed(UInt8($0)) })
        let bright = Self.runs(screen.lines[2]).filter { $0.style != nil }
        #expect(bright.map { $0.style?.foreground } == (8...15).map { TerminalColor.indexed(UInt8($0)) })

        let backgrounds = Self.runs(screen.lines[3])
        #expect(backgrounds.first { $0.text == " red bg " }?.style == Self.style { $0.background = .indexed(1) })
        #expect(
            backgrounds.first { $0.text == " black on white " }?.style
                == Self.style {
                    $0.foreground = .indexed(0)
                    $0.background = .indexed(7)
                })
        #expect(backgrounds.first { $0.text == " inverse " }?.style == Self.style { $0.inverse = true })

        let looks = Dictionary(Self.runs(screen.lines[4]).map { ($0.text, $0.style) }, uniquingKeysWith: { first, _ in first })
        #expect(looks["bold"] == Self.style { $0.bold = true })
        #expect(looks["dim"] == Self.style { $0.dim = true })
        #expect(looks["italic"] == Self.style { $0.italic = true })
        #expect(looks["underline"] == Self.style { $0.underline = true })
        #expect(looks["strike"] == Self.style { $0.strikethrough = true })
        #expect(
            looks["all three"]
                == Self.style {
                    $0.bold = true
                    $0.italic = true
                    $0.underline = true
                })

        let extended = Self.runs(screen.lines[5])
        #expect(extended.first { $0.text == "256 orange" }?.style?.foreground == .indexed(208))
        #expect(extended.first { $0.text == "256 green bg" }?.style?.background == .indexed(22))
        let truecolour = Self.runs(screen.lines[6])
        #expect(truecolour.first { $0.text == "truecolour" }?.style?.foreground == .rgb(255, 100, 0))
        #expect(truecolour.first { $0.text == " truecolour bg " }?.style?.background == .rgb(20, 40, 80))

        #expect(Self.text(screen.lines[7]) == "  ✔ Tests passed: go test -race ./...")
        #expect(Self.runs(screen.lines[7]).first { $0.text == "✔" }?.style?.foreground == .indexed(2))
        // tmux carries the prompt's style as two sequences; they make one run.
        #expect(
            Self.runs(screen.lines[9]).first { $0.text == ">" }?.style
                == Self.style {
                    $0.bold = true
                    $0.foreground = .indexed(4)
                })
        #expect(screen.lines[10...].allSatisfy { $0.characters.isEmpty })
    }

    @Test func `wide characters take two cells, joining marks none, and a row never draws past the pane`() throws {
        let screen = TerminalScreen(text: try Self.corpus("wide.txt"), cols: 40, rows: 7)
        #expect(Self.text(screen.lines[0]) == "CJK: 漢字かなカナ한글 end")
        #expect(Self.text(screen.lines[1]) == "Emoji: 🚀 ✅ 👩‍💻 🇬🇧 end")
        #expect(Self.text(screen.lines[2]) == "Combining: e\u{301} n\u{303} a\u{30A} end")
        #expect(Self.runs(screen.lines[3]).first?.text == "黄色い文字")
        #expect(Self.runs(screen.lines[3]).first?.style?.foreground == .indexed(3))
        #expect(Self.text(screen.lines[4]) == "│ boxed │ ─── ┌┐└┘ ├┤ end")
        for line in screen.lines {
            #expect(Self.text(line).reduce(0) { $0 + TerminalScreen.cells($1) } <= 40)
        }

        #expect(TerminalScreen.cells("a") == 1)
        #expect(TerminalScreen.cells("漢") == 2)
        #expect(TerminalScreen.cells("한") == 2)
        #expect(TerminalScreen.cells("🚀") == 2)
        #expect(TerminalScreen.cells("👩‍💻") == 2)
        #expect(TerminalScreen.cells("🇬🇧") == 2)
        #expect(TerminalScreen.cells("❤️") == 2)
        #expect(TerminalScreen.cells("e\u{301}") == 1)
        #expect(TerminalScreen.cells("\u{301}") == 0)
        #expect(TerminalScreen.cells("│") == 1)

        // Cut at the pane's width; a wide character that would cross it is left off.
        #expect(Self.text(Self.screen("abcdef", cols: 4).lines[0]) == "abcd")
        #expect(Self.text(Self.screen("漢字", cols: 3).lines[0]) == "漢")
        #expect(Self.text(Self.screen("a漢b", cols: 4).lines[0]) == "a漢b")
    }

    @Test func `the screen has exactly the pane's rows`() {
        #expect(TerminalScreen(text: "one\ntwo\nthree", cols: 10, rows: 2).lines.map(Self.text) == ["one", "two"])
        #expect(TerminalScreen(text: "one", cols: 10, rows: 3).lines.map(Self.text) == ["one", "", ""])
        #expect(TerminalScreen(text: "", cols: 10, rows: 0).lines.isEmpty)
    }

    @Test func `a style carries from one line to the next until it is reset`() {
        let screen = Self.screen("\u{1B}[31mred\nstill red\u{1B}[0m plain")
        #expect(Self.runs(screen.lines[0]).map(\.style) == [Self.style { $0.foreground = .indexed(1) }])
        #expect(Self.runs(screen.lines[1]).map(\.text) == ["still red", " plain"])
        #expect(Self.runs(screen.lines[1]).map(\.style) == [Self.style { $0.foreground = .indexed(1) }, nil])
    }

    /// Each malformed, cut or foreign sequence, and what the line shows.
    @Test(arguments: [
        ("a\u{1B}[31", "a"),
        ("a\u{1B}", "a"),
        ("\u{1B}[3x1mhi", "1mhi"),
        ("\u{1B}[?25hX", "X"),
        ("\u{1B}[2 qX", "X"),
        ("\u{1B}]8;;https://example.com\u{7}link\u{1B}]8;;\u{1B}\\", "link"),
        ("\u{1B}(BX", "X"),
        ("\u{1B}7X\u{1B}8", "X"),
        ("\u{7}\u{8}\tX\u{7F}\u{9B}", "X"),
        ("\u{1B}[38;5mX", "X"),
        ("\u{1B}[38;5;300mX", "X"),
        ("\u{1B}[38;2;1;2mX", "X"),
        ("\u{1B}[38;7;1mX", "X"),
        ("\u{1B}[1;31;mX", "X"),
        ("\u{1B}[31m\u{1B}[mX", "X"),
        ("\u{1B}[\(String(repeating: "9", count: 400))mX", "X"),
        ("\u{1B}[4m\u{1B}[4:0mX", "X"),
    ])
    func `a malformed or foreign sequence is dropped whole and never shown`(raw: String, shown: String) {
        let line = Self.screen(raw).lines[0]
        #expect(Self.text(line) == shown)
        #expect(Self.runs(line).allSatisfy { $0.style == nil })
    }

    @Test func `extended colours read in either form, and their numbers are never taken for attributes`() {
        func first(_ raw: String) -> TerminalStyle? { Self.runs(Self.screen(raw).lines[0]).first?.style }
        #expect(first("\u{1B}[38:5:208mX")?.foreground == .indexed(208))
        #expect(first("\u{1B}[38:2::10:20:30mX")?.foreground == .rgb(10, 20, 30))
        #expect(first("\u{1B}[38:2:10:20:30mX")?.foreground == .rgb(10, 20, 30))
        #expect(
            first("\u{1B}[48;2;1;2;3;1mX")
                == Self.style {
                    $0.background = .rgb(1, 2, 3)
                    $0.bold = true
                })
        // An underline colour is read and dropped: its 1 is not bold, the next 1 is.
        #expect(first("\u{1B}[58;5;1;3mX") == Self.style { $0.italic = true })
        #expect(first("\u{1B}[4:3mX") == Self.style { $0.underline = true })
        #expect(first("\u{1B}[1;2;22mX") == nil)
        #expect(first("\u{1B}[8mX") == Self.style { $0.conceal = true })
    }

    @Test func `the 256 colours past the named 16 have xterm's values, and the named ones are the theme's`() {
        #expect(Self.rgb(.indexed(1)) == nil)
        #expect(Self.rgb(.indexed(15)) == nil)
        #expect(Self.rgb(.indexed(16)) == [0, 0, 0])
        #expect(Self.rgb(.indexed(22)) == [0, 95, 0])
        #expect(Self.rgb(.indexed(208)) == [255, 135, 0])
        #expect(Self.rgb(.indexed(231)) == [255, 255, 255])
        #expect(Self.rgb(.indexed(232)) == [8, 8, 8])
        #expect(Self.rgb(.indexed(255)) == [238, 238, 238])
        #expect(Self.rgb(.rgb(1, 2, 3)) == [1, 2, 3])
    }

    /// VoiceOver reads a masked value as "hidden value" and skips frame-only rows.
    @Test func spokenRows() {
        #expect(TerminalScreen.spoken("export RELAY_KEY=••••••••••••••••") == "export RELAY_KEY=hidden value")
        #expect(TerminalScreen.spoken("a ••• and b ••") == "a hidden value and b hidden value")
        #expect(TerminalScreen.spoken("• one item") == "• one item")
        #expect(TerminalScreen.spoken("╭──────────╮") == nil)
        #expect(TerminalScreen.spoken("│ >        │") == ">")
        #expect(TerminalScreen.spoken("▀▄█ ░▒▓") == nil)
        #expect(TerminalScreen.spoken("   ") == nil)
        #expect(TerminalScreen.spoken("  ⎿  asks  events") == "⎿ asks events")
    }
}
