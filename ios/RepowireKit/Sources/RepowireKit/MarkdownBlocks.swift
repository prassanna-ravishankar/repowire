import Foundation

/// A message body as blocks, for one renderer on every screen that shows a
/// body (the web's react-markdown with GFM): Foundation's cmark-gfm parser,
/// flattened to the blocks a bubble draws in order. Inline styling (strong,
/// emphasis, code, strikethrough, links) stays in each block's text.
public struct MarkdownBlock: Hashable, Sendable {
    public enum Kind: Hashable, Sendable {
        case paragraph
        /// 1 to 6.
        case heading(Int)
        case code(language: String?)
        case rule
        /// Header row first.
        case table(rows: [[AttributedString]], alignments: [Alignment])
        /// Raw HTML, shown as its source.
        case html
    }

    public enum Alignment: Hashable, Sendable { case leading, center, trailing }

    public var kind: Kind
    public var text: AttributedString
    /// Nesting: lists (0 outside any), and quotes.
    public var listDepth: Int
    public var quoteDepth: Int
    /// The list marker on an item's first block: "•", or "3." in an ordered list.
    public var marker: String?

    /// It holds code in its text (a code span, or raw HTML's source): an
    /// identifier or path that a line break must not hyphenate.
    public var hasCode: Bool {
        if case .html = kind { return true }
        return text.runs.contains { $0.inlinePresentationIntent?.contains(.code) == true }
    }
}

public enum MarkdownBlocks {
    /// Links open only for these schemes; others read as plain text.
    static let linkSchemes: Set<String> = ["http", "https", "mailto"]

    /// A link to a file on the agent's machine reads as its path, as code: it
    /// can't open on the phone, and its text is often only the file's name.
    /// A line fragment (`#L42`) reads as `:42`, as agents write it.
    static func filePath(_ url: URL) -> String {
        let line = url.fragment.flatMap { $0.wholeMatch(of: /L(\d+)(-L?\d+)?/)?.1 }.map { ":\($0)" } ?? ""
        return url.path(percentEncoded: false) + line
    }

    public static func parse(_ markdown: String) -> [MarkdownBlock] {
        let options = AttributedString.MarkdownParsingOptions(
            allowsExtendedAttributes: false, interpretedSyntax: .full, failurePolicy: .returnPartiallyParsedIfPossible)
        guard let parsed = try? AttributedString(markdown: keepingLineBreaks(markdown), options: options) else {
            return [MarkdownBlock(kind: .paragraph, text: AttributedString(markdown), listDepth: 0, quoteDepth: 0)]
        }
        var blocks: [MarkdownBlock] = []
        var leafKey: Int?
        var markedItems = Set<Int>()
        // Each table's block index, and the row its last cell went into.
        var tables: [Int: Int] = [:]
        var tableRows: [Int: Int] = [:]

        for run in parsed.runs {
            var piece = AttributedString(parsed[run.range])
            sanitize(&piece)
            let components = run.presentationIntent?.components ?? []
            // Raw HTML outside any block: its source, as text.
            if components.isEmpty {
                if run.inlinePresentationIntent?.contains(.blockHTML) == true {
                    blocks.append(MarkdownBlock(kind: .html, text: trimmed(piece), listDepth: 0, quoteDepth: 0))
                    leafKey = nil
                } else if let last = blocks.indices.last, leafKey == -1 {
                    blocks[last].text += piece
                } else {
                    blocks.append(MarkdownBlock(kind: .paragraph, text: piece, listDepth: 0, quoteDepth: 0))
                    leafKey = -1
                }
                continue
            }
            let listDepth = components.filter { if case .listItem = $0.kind { true } else { false } }.count
            let quoteDepth = components.filter { $0.kind == .blockQuote }.count

            // A table: cells gathered into rows under one block.
            if let tableIndex = components.firstIndex(where: { if case .table = $0.kind { true } else { false } }),
                case .table(let columns) = components[tableIndex].kind
            {
                let table = components[tableIndex].identity
                let cell = components.first { if case .tableCell = $0.kind { true } else { false } }
                let row = components.first {
                    switch $0.kind {
                    case .tableHeaderRow, .tableRow: true
                    default: false
                    }
                }
                guard case .tableCell(let column) = cell?.kind, let row else { continue }
                if tables[table] == nil {
                    let alignments = columns.map { column -> MarkdownBlock.Alignment in
                        switch column.alignment {
                        case .center: .center
                        case .right: .trailing
                        default: .leading
                        }
                    }
                    blocks.append(
                        MarkdownBlock(
                            kind: .table(rows: [], alignments: alignments), text: "", listDepth: listDepth, quoteDepth: quoteDepth))
                    tables[table] = blocks.count - 1
                }
                guard let index = tables[table], case .table(var rows, let alignments) = blocks[index].kind else { continue }
                if rows.isEmpty || tableRows[table] != row.identity {
                    rows.append(Array(repeating: AttributedString(), count: max(alignments.count, 1)))
                    tableRows[table] = row.identity
                }
                if column < rows[rows.count - 1].count { rows[rows.count - 1][column] += piece }
                blocks[index].kind = .table(rows: rows, alignments: alignments)
                leafKey = nil
                continue
            }

            guard let leaf = components.first(where: isLeaf) else { continue }
            if leafKey == leaf.identity, let last = blocks.indices.last {
                blocks[last].text += piece
                continue
            }
            leafKey = leaf.identity
            var marker: String?
            // Components run innermost first: the item's own list follows it.
            if let at = components.firstIndex(where: { if case .listItem = $0.kind { true } else { false } }),
                case .listItem(let ordinal) = components[at].kind, markedItems.insert(components[at].identity).inserted
            {
                let ordered = components[(at + 1)...].first { $0.kind == .orderedList || $0.kind == .unorderedList }?.kind == .orderedList
                marker = ordered ? "\(ordinal)." : "•"
            }
            let kind: MarkdownBlock.Kind =
                switch leaf.kind {
                case .header(let level): .heading(level)
                case .codeBlock(let language): .code(language: language)
                case .thematicBreak: .rule
                default: .paragraph
                }
            var block = MarkdownBlock(kind: kind, text: piece, listDepth: listDepth, quoteDepth: quoteDepth, marker: marker)
            // A task item's box is its marker, in place of the bullet (GitHub, the web).
            if marker != nil, let box = checkbox(&block.text) { block.marker = box }
            blocks.append(block)
        }
        return blocks.map { block in
            var block = block
            if case .code = block.kind { block.text = trimmed(block.text) }
            return block
        }
    }

    /// A body as one plain line, for rows and previews: the text the blocks
    /// show, markers gone (no ** or #), whitespace collapsed. A daemon
    /// excerpt cut mid-markup keeps whatever is left unmatched.
    public static func plainLine(_ markdown: String) -> String {
        let pieces = parse(markdown).flatMap { block -> [String] in
            switch block.kind {
            case .table(let rows, _): return rows.flatMap { $0.map { String($0.characters) } }
            // Foundation gives a rule a "⸻" of its own: a preview has none.
            case .rule: return []
            default: return [String(block.text.characters)]
            }
        }
        return pieces.joined(separator: " ").split(whereSeparator: \.isWhitespace).joined(separator: " ")
    }

    /// A newline inside a paragraph stays a line break, as typed (the web's
    /// remark-breaks): each such line ends in a hard break. Code, fenced or
    /// indented, keeps its lines untouched.
    static func keepingLineBreaks(_ markdown: String) -> String {
        let lines = markdown.components(separatedBy: "\n")
        var out: [String] = []
        var fence: String?
        for (index, line) in lines.enumerated() {
            let trimmed = line.trimmingCharacters(in: .whitespaces)
            if let open = fence {
                if trimmed.hasPrefix(open) { fence = nil }
                out.append(line)
                continue
            }
            if trimmed.hasPrefix("```") || trimmed.hasPrefix("~~~") {
                fence = String(trimmed.prefix(3))
                out.append(line)
                continue
            }
            let next = index + 1 < lines.count ? lines[index + 1] : ""
            let code = line.hasPrefix("    ") || line.hasPrefix("\t")
            // An image with no alt text reads as its URL, as on the web
            // (Foundation would show a placeholder, or drop a linked one).
            let line = code ? line : line.replacing(/!\[\]\(([^)\s]+)\)/) { "![\($0.1)](\($0.1))" }
            let breaks = !trimmed.isEmpty && !next.trimmingCharacters(in: .whitespaces).isEmpty && !code && !trimmed.hasPrefix("|")
            out.append(breaks && !line.hasSuffix("  ") ? line + "  " : line)
        }
        return out.joined(separator: "\n")
    }

    private static func isLeaf(_ component: PresentationIntent.IntentType) -> Bool {
        switch component.kind {
        case .paragraph, .header, .codeBlock, .thematicBreak: true
        default: false
        }
    }

    /// Images become links to them (never loaded); links keep only the
    /// allowed schemes; raw inline HTML stays as its source text.
    private static func sanitize(_ text: inout AttributedString) {
        // An image with no alt (a reference one too) is Foundation's
        // placeholder character: it reads as the image's URL instead.
        let placeholders = text.runs.compactMap { run -> (Range<AttributedString.Index>, URL)? in
            guard let image = run.imageURL, String(text[run.range].characters) == "\u{FFFC}" else { return nil }
            return (run.range, image)
        }
        for (range, image) in placeholders.reversed() {
            var url = AttributedString(image.absoluteString)
            url.link = text[range].link ?? image
            text.replaceSubrange(range, with: url)
        }
        for run in text.runs {
            // A linked image (a badge) keeps its outer link: one link.
            if let image = run.imageURL {
                text[run.range].imageURL = nil
                if text[run.range].link == nil { text[run.range].link = image }
            }
        }
        // One link's runs together (its text may be styled), so its path shows once.
        let files = text.runs[\.link].compactMap { link, range in link.flatMap { $0.isFileURL ? (range, $0) : nil } }
        for (range, url) in files.reversed() {
            var path = AttributedString(filePath(url))
            path.inlinePresentationIntent = .code
            text.replaceSubrange(range, with: path)
        }
        for run in text.runs {
            guard let link = text[run.range].link else { continue }
            if !linkSchemes.contains(link.scheme?.lowercased() ?? "") { text[run.range].link = nil }
        }
    }

    /// A task list item's leading "[ ]" or "[x]": removed from its text and
    /// returned as its box, as GitHub shows it.
    private static func checkbox(_ text: inout AttributedString) -> String? {
        let plain = String(text.characters)
        for (source, box) in [("[ ] ", "☐"), ("[x] ", "☑"), ("[X] ", "☑")] where plain.hasPrefix(source) {
            text.removeSubrange(text.startIndex..<text.index(text.startIndex, offsetByCharacters: source.count))
            return box
        }
        return nil
    }

    private static func trimmed(_ text: AttributedString) -> AttributedString {
        var text = text
        while let last = text.characters.last, last.isNewline {
            text.removeSubrange(text.index(beforeCharacter: text.endIndex)..<text.endIndex)
        }
        return text
    }
}
