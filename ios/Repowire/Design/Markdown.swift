import RepowireKit
import SwiftUI

extension Text {
    /// Inline markdown (code spans, emphasis, links) as agents write it,
    /// keeping their line breaks.
    init(markdown: String) {
        let options = AttributedString.MarkdownParsingOptions(interpretedSyntax: .inlineOnlyPreservingWhitespace)
        self.init((try? AttributedString(markdown: markdown, options: options)) ?? AttributedString(markdown))
    }
}

/// A message or turn body as GFM, the same everywhere a body shows (the
/// web's react-markdown): blocks from `MarkdownBlocks`, drawn in the
/// caller's font and color. Images are links, never loaded; raw HTML reads
/// as its source. List rows keep `Text(markdown:)`, one plain line.
struct MarkdownBody: View {
    let blocks: [MarkdownBlock]

    init(_ markdown: String) { blocks = MarkdownBlocks.parse(markdown) }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            ForEach(Array(blocks.enumerated()), id: \.offset) { _, block in
                row(block)
            }
        }
    }

    @ViewBuilder private func row(_ block: MarkdownBlock) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.xs) {
            if let marker = block.marker {
                Text(marker).monospacedDigit()
            }
            content(block)
        }
        .padding(.leading, CGFloat(max(block.listDepth - (block.marker == nil ? 0 : 1), 0)) * Theme.Space.l)
        .padding(.leading, CGFloat(block.quoteDepth) * Theme.Space.m)
        .overlay(alignment: .leading) {
            if block.quoteDepth > 0 {
                Rectangle().fill(.tertiary).frame(width: Theme.Stroke.focus)
            }
        }
    }

    @ViewBuilder private func content(_ block: MarkdownBlock) -> some View {
        switch block.kind {
        case .paragraph:
            Text(block.text).fixedSize(horizontal: false, vertical: true)
                .unhyphenated(block.hasCode)
        case .heading(let level):
            Text(block.text)
                .font(Theme.Typeface.heading(level))
                .fixedSize(horizontal: false, vertical: true)
                .unhyphenated(block.hasCode)
        case .code:
            // Lines as written, scrolling sideways, as tables and the web do.
            ScrollView(.horizontal) {
                Text(block.text)
                    .font(Theme.Typeface.mono(.callout))
                    .fixedSize(horizontal: true, vertical: true)
                    .padding(Theme.Space.s)
            }
            .scrollIndicators(.hidden)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(.quaternary, in: .rect(cornerRadius: Theme.Radius.control / 2, style: .continuous))
        case .html:
            Text(block.text).font(Theme.Typeface.mono(.callout)).fixedSize(horizontal: false, vertical: true)
                .unhyphenated(true)
        case .rule:
            Rectangle().fill(.tertiary).frame(height: Theme.Stroke.hairline).frame(maxWidth: .infinity)
        case .table(let rows, let alignments):
            ScrollView(.horizontal) {
                Grid(alignment: .leading, horizontalSpacing: Theme.Space.m, verticalSpacing: Theme.Space.xs) {
                    ForEach(Array(rows.enumerated()), id: \.offset) { index, cells in
                        GridRow {
                            ForEach(Array(cells.enumerated()), id: \.offset) { column, cell in
                                Text(cell)
                                    .fontWeight(index == 0 ? .semibold : nil)
                                    .gridColumnAlignment(alignment(alignments, column))
                            }
                        }
                        if index == 0 { Divider() }
                    }
                }
            }
            .scrollIndicators(.hidden)
        }
    }

    private func alignment(_ alignments: [MarkdownBlock.Alignment], _ column: Int) -> HorizontalAlignment {
        switch column < alignments.count ? alignments[column] : .leading {
        case .leading: .leading
        case .center: .center
        case .trailing: .trailing
        }
    }
}

extension View {
    /// A word wider than the line breaks between characters, never with a
    /// hyphen the text doesn't have: in an identifier or a path, an inserted
    /// hyphen changes what it says (the largest text sizes broke
    /// `session_bindings` as `session_-` / `bindings`). Hyphenation is per
    /// language, and "zxx" (no linguistic content) has none. Only for text
    /// that holds code, so prose keeps its language's line breaking (Thai's
    /// word breaks, for one).
    func unhyphenated(_ enabled: Bool) -> some View {
        typesettingLanguage(Locale.Language(identifier: "zxx"), isEnabled: enabled)
    }
}
