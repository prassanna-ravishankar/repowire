import Foundation

/// A reply as the app sends it today: the original quoted in `> ` lines at the
/// top. Shown as the reply hint, not as text.
public enum QuotedReply {
    public static func split(_ text: String) -> (quote: String?, body: String) {
        let lines = text.split(separator: "\n", omittingEmptySubsequences: false)
        let quoted = lines.prefix { $0.hasPrefix(">") }
        guard !quoted.isEmpty, quoted.count < lines.count else { return (nil, text) }
        let quote = quoted.map { $0.dropFirst().trimmingCharacters(in: .whitespaces) }.joined(separator: " ")
        let body = lines.dropFirst(quoted.count).joined(separator: "\n").trimmingCharacters(in: .whitespacesAndNewlines)
        guard !body.isEmpty else { return (nil, text) }
        return (quote, body)
    }

    /// Whether `text` is the message a quote was taken from: the quote's
    /// opening words (it may have been cut to 280 characters) start it.
    public static func matches(_ text: String, quote: String) -> Bool {
        let squash = { (value: String) in value.split(whereSeparator: \.isWhitespace).joined(separator: " ") }
        let opening = String(squash(quote).trimmingCharacters(in: CharacterSet(charactersIn: "…")).prefix(60))
        return !opening.isEmpty && squash(text).hasPrefix(opening)
    }
}
