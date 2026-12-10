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
            words(block).fixedSize(horizontal: false, vertical: true)
        case .heading(let level):
            words(block)
                .font(Theme.Typeface.heading(level))
                .fixedSize(horizontal: false, vertical: true)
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
            ExactText(Text(block.text)).font(Theme.Typeface.mono(.callout)).fixedSize(horizontal: false, vertical: true)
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

    /// A block holding code (an identifier, a path) never gains a hyphen and
    /// still reads in the user's language (#1176, #1180); prose breaks lines
    /// as its language does, Thai's word breaks included.
    @ViewBuilder private func words(_ block: MarkdownBlock) -> some View {
        if block.hasCode { ExactText(Text(block.text)) } else { Text(block.text) }
    }

    private func alignment(_ alignments: [MarkdownBlock.Alignment], _ column: Int) -> HorizontalAlignment {
        switch column < alignments.count ? alignments[column] : .leading {
        case .leading: .leading
        case .center: .center
        case .trailing: .trailing
        }
    }
}
