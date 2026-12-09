import Foundation
import Testing

@testable import RepowireKit

/// The shared GFM sample (testdata/markdown/gfm-sample.md), the same input
/// the web's renderer tests read.
@Suite struct MarkdownBlocksTests {
    let blocks: [MarkdownBlock]

    init() throws {
        let sample = URL(filePath: #filePath).deletingLastPathComponent()
            .appending(path: "../../../../testdata/markdown/gfm-sample.md").standardizedFileURL
        blocks = MarkdownBlocks.parse(try String(contentsOf: sample, encoding: .utf8))
    }

    private func block(containing text: String) -> MarkdownBlock? {
        blocks.first { String($0.text.characters).contains(text) }
    }

    @Test func `headings keep their level`() throws {
        #expect(try #require(block(containing: "Release status")).kind == .heading(1))
        #expect(try #require(block(containing: "Steps")).kind == .heading(3))
        #expect(try #require(block(containing: "Small heading")).kind == .heading(4))
    }

    @Test func `inline styles stay in the text, and a newline stays a line break`() throws {
        let paragraph = try #require(block(containing: "some *italic*") ?? block(containing: "some italic"))
        let text = paragraph.text
        let intents = text.runs.compactMap(\.inlinePresentationIntent)
        #expect(intents.contains(.stronglyEmphasized) && intents.contains(.emphasized))
        #expect(intents.contains(.code) && intents.contains(.strikethrough))
        #expect(String(text.characters).contains("text.\nA single newline"), "A newline stays a line break, as on the web")
    }

    @Test func `links open only for http, https and mailto`() throws {
        let text = try #require(block(containing: "Links:")).text
        let links = text.runs.compactMap(\.link).map(\.absoluteString)
        #expect(links.contains("https://repowire.io/docs") && links.contains("https://example.com/a?b=1"))
        #expect(links.contains { $0.hasPrefix("mailto:") })
        #expect(!links.contains { $0.hasPrefix("javascript:") })
        #expect(String(text.characters).contains("a script"), "The text stays, unlinked")
        // A CommonMark autolink shows its whole URL, as the web does.
        #expect(String(text.characters).contains("mailto:team@example.com"))
    }

    @Test(arguments: [
        (
            "The word in [d2cc.txt](file:///private/tmp/a/d2cc.txt) is X.", "The word in /private/tmp/a/d2cc.txt is X.",
            "/private/tmp/a/d2cc.txt"
        ),
        (
            "See [ThreadEnd.swift:42](file:///Users/x/ThreadEnd.swift#L42).", "See /Users/x/ThreadEnd.swift:42.",
            "/Users/x/ThreadEnd.swift:42"
        ),
        ("Lines [a](file:///a/b.go#L3-L9) here", "Lines /a/b.go:3 here", "/a/b.go:3"),
        ("[my notes](file:///tmp/my%20notes.md)", "/tmp/my notes.md", "/tmp/my notes.md"),
        ("[**bold** name](file:///a/b)", "/a/b", "/a/b"),
    ])
    func `a file link reads as its path, as code, never a link`(markdown: String, shown: String, path: String) throws {
        let text = try #require(MarkdownBlocks.parse(markdown).first).text
        #expect(String(text.characters) == shown)
        #expect(text.runs.allSatisfy { $0.link == nil })
        let code = text.runs.filter { $0.inlinePresentationIntent?.contains(.code) == true }.map { String(text[$0.range].characters) }
        #expect(code == [path])
    }

    @Test func `a block holding code says so, so its breaks never add a hyphen`() throws {
        #expect(try #require(MarkdownBlocks.parse("Add a `session_bindings` table.").first).hasCode)
        #expect(try #require(MarkdownBlocks.parse("## The `state` package").first).hasCode)
        #expect(try #require(MarkdownBlocks.parse("<details>raw</details>").first).hasCode)
        #expect(try #require(MarkdownBlocks.parse("Plain prose, **bold** and *soft*.").first).hasCode == false)
    }

    @Test func `an image is a link to it, never loaded`() throws {
        let text = try #require(block(containing: "relay diagram")).text
        #expect(text.runs.allSatisfy { $0.imageURL == nil })
        #expect(text.runs.compactMap(\.link).map(\.absoluteString) == ["https://example.com/relay.png"])
    }

    @Test func `lists carry markers and depth`() throws {
        let merge = try #require(block(containing: "Merge the fix"))
        #expect(merge.marker == "1." && merge.listDepth == 1)
        let notes = try #require(block(containing: "write the notes"))
        #expect(notes.marker == "•" && notes.listDepth == 2)
        #expect(try #require(block(containing: "Switch the daemon")).marker == "3.")
    }

    @Test func `task items show the box alone, in place of the bullet`() throws {
        let todo = try #require(block(containing: "review the docs"))
        #expect(todo.marker == "☐" && String(todo.text.characters) == "review the docs")
        let done = try #require(block(containing: "run the rehearsal"))
        #expect(done.marker == "☑" && String(done.text.characters) == "run the rehearsal")
    }

    @Test func `quotes, rules, code and raw HTML`() throws {
        #expect(try #require(block(containing: "Quoted from")).quoteDepth == 1)
        #expect(blocks.contains { $0.kind == .rule })
        let swift = try #require(block(containing: "let ok"))
        #expect(swift.kind == .code(language: "swift") && String(swift.text.characters) == "let ok = true\nprint(ok)")
        #expect(try #require(block(containing: "indented code block")).kind == .code(language: nil))
        let html = try #require(block(containing: "<div>"))
        #expect(html.kind == .html && String(html.text.characters).contains("<b>html</b>"))
    }

    @Test func `a table keeps its rows and alignment`() throws {
        let table = try #require(
            blocks.first {
                if case .table = $0.kind { true } else { false }
            })
        guard case .table(let rows, let alignments) = table.kind else { return }
        #expect(alignments == [.leading, .center, .trailing])
        #expect(
            rows.map { $0.map { String($0.characters) } } == [
                ["Machine", "Home", "Version"], ["studio", "yes", "0.22.0"], ["build-box", "no", "0.21.3"],
            ])
    }

    @Test func `line breaks are kept, code and tables untouched`() {
        let typed = MarkdownBlocks.parse("Hi,\nthe build is up.\n\nThanks")
        #expect(typed.map { String($0.text.characters) } == ["Hi,\nthe build is up.", "Thanks"])
        #expect(MarkdownBlocks.keepingLineBreaks("```\na\nb\n```") == "```\na\nb\n```")
        #expect(MarkdownBlocks.keepingLineBreaks("    a\n    b") == "    a\n    b")
        #expect(MarkdownBlocks.keepingLineBreaks("| a |\n|---|") == "| a |\n|---|")
    }

    @Test func `a linked image is one link to the outer destination, and empty alt reads as the URL`() {
        func runs(_ markdown: String) -> [(String, String?)] {
            MarkdownBlocks.parse(markdown).flatMap { block in
                block.text.runs.map { (String(block.text[$0.range].characters), $0.link?.absoluteString) }
            }
        }
        #expect(runs("[![build](https://x/badge.svg)](https://ci/build)").map(\.0) == ["build"])
        #expect(runs("[![build](https://x/badge.svg)](https://ci/build)").map(\.1) == ["https://ci/build"])
        #expect(runs("![](https://x/i.png)").map(\.0) == ["https://x/i.png"])
        #expect(runs("[![](https://x/b.svg)](https://ci/b)").map(\.1) == ["https://ci/b"])
        #expect(runs("[![](https://x/b.svg)](https://ci/b)").map(\.0) == ["https://x/b.svg"])
    }

    @Test func `a row shows a body as one plain line, no markers`() {
        #expect(MarkdownBlocks.plainLine("## Status\n\nThe **relay** is `up`.\n- one\n- two") == "Status The relay is up. one two")
        #expect(MarkdownBlocks.plainLine("plain words") == "plain words")
        #expect(MarkdownBlocks.plainLine("") == "")
        // The web's edge cases (#847): code keeps every character, images read
        // as alt else URL, raw HTML stays as its source, cells read as spaces.
        #expect(MarkdownBlocks.plainLine("run `cat log | grep error` now") == "run cat log | grep error now")
        #expect(MarkdownBlocks.plainLine("see ![diagram](https://x/d.png) and ![](https://x/e.png)") == "see diagram and https://x/e.png")
        #expect(MarkdownBlocks.plainLine("a <b>bold</b> tag") == "a <b>bold</b> tag")
        #expect(MarkdownBlocks.plainLine("| a | b |\n|---|---|\n| 1 | 2 |") == "a b 1 2")
        // Reference images (#847): alt text, else the definition's URL.
        #expect(MarkdownBlocks.plainLine("see ![chart][c]\n\n[c]: https://x/c.png") == "see chart")
        #expect(MarkdownBlocks.plainLine("see ![][c]\n\n[c]: https://x/c.png") == "see https://x/c.png")
        // A mailto autolink keeps its scheme, as the body shows it.
        #expect(MarkdownBlocks.plainLine("mail <mailto:team@example.com>") == "mail mailto:team@example.com")
    }

    /// web/app/dashboard/lib/plain.test.ts, case for case.
    @Test func `previews match the web's plainPreview`() {
        #expect(
            MarkdownBlocks.plainLine("Some **bold**, *italic*, __under__, _it_, ~~gone~~ and `code`.")
                == "Some bold, italic, under, it, gone and code.")
        #expect(MarkdownBlocks.plainLine("## Status\n> quoted\n- one\n1. two\n- [x] done\n- [ ] todo") == "Status quoted one two done todo")
        #expect(
            MarkdownBlocks.plainLine("[docs](https://repowire.io/docs) and ![diagram](https://x.y/d.png) and <mailto:a@b.c>")
                == "docs and diagram and mailto:a@b.c")
        #expect(MarkdownBlocks.plainLine("```go\ngo test ./...\n```") == "go test ./...")
        #expect(MarkdownBlocks.plainLine("| a | b |\n|:--|--:|\n| 1 | 2 |") == "a b 1 2")
        #expect(MarkdownBlocks.plainLine("before\n\n---\n\nafter") == "before after")
    }

    @Test func `plain text is one paragraph`() {
        let plain = MarkdownBlocks.parse("just words")
        #expect(plain.count == 1 && plain[0].kind == .paragraph && String(plain[0].text.characters) == "just words")
    }
}
