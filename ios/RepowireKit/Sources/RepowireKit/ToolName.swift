import Foundation

/// A tool call's name as a person reads it: the tool in words, and the MCP
/// server it came from, if any. Claude names an MCP tool `mcp__server__tool`;
/// the Codex bridge names one `server__tool`, from the item's server and tool
/// (#959). A built-in tool has no server. The web mirrors these rules.
public struct ToolName: Equatable, Sendable {
    /// The MCP server, nil for a built-in tool.
    public let server: String?
    /// The tool's own name, as it came.
    public let tool: String

    public init(_ raw: String) {
        let rest = raw.hasPrefix("mcp__") ? String(raw.dropFirst(5)) : raw
        if let split = rest.range(of: "__"), split.lowerBound != rest.startIndex, split.upperBound != rest.endIndex {
            server = String(rest[..<split.lowerBound])
            tool = String(rest[split.upperBound...])
        } else {
            server = nil
            tool = rest.isEmpty ? raw : rest
        }
    }

    /// The tool in lower-case words: `notify_peer` and `notifyPeer` read
    /// "notify peer", `WebFetch` reads "web fetch".
    public var title: String {
        let words = Self.words(tool)
        return words.isEmpty ? tool : words.joined(separator: " ")
    }

    /// Splits on `_`, `-`, `.`, `/`, spaces and case changes, keeping an
    /// acronym whole (`HTMLParser` is "html parser").
    static func words(_ name: String) -> [String] {
        var words: [String] = []
        var word = ""
        let characters = Array(name)
        for (index, character) in characters.enumerated() {
            if "_-./ ".contains(character) {
                if !word.isEmpty { words.append(word) }
                word = ""
                continue
            }
            if character.isUppercase, !word.isEmpty, let last = word.last {
                let next = index + 1 < characters.count ? characters[index + 1] : nil
                // fooBar | HTMLParser: a new word starts at the capital.
                if last.isLowercase || last.isNumber || (last.isUppercase && next?.isLowercase == true) {
                    words.append(word)
                    word = ""
                }
            }
            word.append(character)
        }
        if !word.isEmpty { words.append(word) }
        return words.map { $0.lowercased() }
    }
}

/// A stable colour for each MCP server, from a small fixed palette: the
/// server's name, lower-cased, hashed with 32-bit FNV-1a over its UTF-8
/// bytes, modulo the palette. Every entry reads at 4.5:1 or better on the
/// page and surface colours in both themes (the tests check it), so it serves
/// for an icon or a label. None is the accent or a status hue.
public enum ToolTint {
    /// sRGB, light and dark: teal, sky, violet, fuchsia, pink, orange.
    public static let palette: [(light: UInt32, dark: UInt32)] = [
        (0x0F766E, 0x2DD4BF),
        (0x0369A1, 0x7DD3FC),
        (0x6D28D9, 0xA78BFA),
        (0xA21CAF, 0xE879F9),
        (0xBE185D, 0xF472B6),
        (0xC2410C, 0xFB923C),
    ]

    public static func index(for server: String) -> Int {
        var hash: UInt32 = 0x811C_9DC5
        for byte in server.lowercased().utf8 {
            hash ^= UInt32(byte)
            hash = hash &* 0x0100_0193
        }
        return Int(hash % UInt32(palette.count))
    }

    /// WCAG contrast ratio between two sRGB colours.
    public static func contrast(_ first: UInt32, _ second: UInt32) -> Double {
        let (a, b) = (luminance(first), luminance(second))
        return (max(a, b) + 0.05) / (min(a, b) + 0.05)
    }

    private static func luminance(_ rgb: UInt32) -> Double {
        func channel(_ shift: UInt32) -> Double {
            let value = Double((rgb >> shift) & 0xFF) / 255
            return value <= 0.039_28 ? value / 12.92 : pow((value + 0.055) / 1.055, 2.4)
        }
        return 0.2126 * channel(16) + 0.7152 * channel(8) + 0.0722 * channel(0)
    }
}
