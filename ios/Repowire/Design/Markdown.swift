import SwiftUI

extension Text {
    /// Inline markdown (code spans, emphasis, links) as agents write it,
    /// keeping their line breaks.
    init(markdown: String) {
        let options = AttributedString.MarkdownParsingOptions(interpretedSyntax: .inlineOnlyPreservingWhitespace)
        var text = (try? AttributedString(markdown: markdown, options: options)) ?? AttributedString(markdown)
        // Code spans as subtle chips: mono on a faint fill (ChatGPT, Gemini).
        for run in text.runs where run.inlinePresentationIntent?.contains(.code) == true {
            text[run.range].font = Theme.Typeface.mono(.callout)
            text[run.range].backgroundColor = Theme.Palette.agentBubble
        }
        self.init(text)
    }
}
