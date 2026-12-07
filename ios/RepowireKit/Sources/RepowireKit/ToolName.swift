import Foundation

/// What a tool row shows: the tool's name in words and, for an MCP tool, the
/// server it came from. The rules are shared with the web
/// (docs/reference/server-colours.md): the daemon splits an MCP call into
/// `server` and `tool`; from an older daemon that sends only Claude's
/// `mcp__server__tool`, it is split here the same way, at the first `__`
/// after `mcp__`. A built-in tool has no server.
public struct ToolName: Equatable, Sendable {
    /// The tool in words: never the raw `mcp__server__tool`.
    public let title: String
    /// The MCP server, nil for a built-in tool.
    public let server: String?

    public init(name: String, server: String? = nil, tool: String? = nil) {
        var server = server?.nilIfBlank
        var tool = tool?.nilIfBlank
        if server == nil || tool == nil, let split = Self.mcp(name) { (server, tool) = split }
        if let server, let tool {
            self.server = server
            title = Self.humanize(tool)
        } else {
            self.server = nil
            title = Self.humanize(name)
        }
    }

    /// A name with `_` or `-`, or one that starts lowercase, reads as words:
    /// split on `_` and `-`, lowercased, first letter capitalized
    /// (`notify_peer` is "Notify peer", `ack` "Ack"). A name that starts
    /// with a capital stays as written (`Bash`, `WebFetch`).
    public static func humanize(_ name: String) -> String {
        let separators: Set<Character> = ["_", "-"]
        guard name.contains(where: separators.contains) || name.first?.isLowercase == true else { return name }
        let words = name.split(whereSeparator: separators.contains).joined(separator: " ").lowercased()
        guard let first = words.first else { return name }
        return first.uppercased() + words.dropFirst()
    }

    /// `mcp__<server>__<tool>`, split at the first `__` after `mcp__`.
    private static func mcp(_ name: String) -> (server: String, tool: String)? {
        guard name.hasPrefix("mcp__") else { return nil }
        let rest = name.dropFirst(5)
        // The server is at least one character: search past it.
        guard !rest.isEmpty, let split = rest.dropFirst().range(of: "__") else { return nil }
        let server = String(rest[..<split.lowerBound])
        let tool = String(rest[split.upperBound...])
        return tool.isEmpty ? nil : (server, tool)
    }
}

/// An MCP server's colour: the same slot on every screen and on the web
/// (docs/reference/server-colours.md). FNV-1a, 32-bit, over the UTF-8 bytes
/// of the lowercased server name, modulo the palette's seven colours.
public enum ServerColour {
    /// sRGB, light and dark: blue, teal, green, amber, pink, violet, slate.
    /// Each reads at 4.5:1 or better on every surface of its theme; none is
    /// red, so a tinted spanner never reads as a failed call.
    public static let palette: [(light: UInt32, dark: UInt32)] = [
        (0x1D5FBF, 0x6EA8FF),
        (0x0F766E, 0x3CC6B4),
        (0x3F7A1C, 0x86C94F),
        (0x9A5B00, 0xE0A33A),
        (0xB0237A, 0xF17AC4),
        (0x6B3FC4, 0xB294FF),
        (0x4A5868, 0xA3B1C2),
    ]

    public static func hash(_ server: String) -> UInt32 {
        var hash: UInt32 = 0x811C_9DC5
        for byte in server.lowercased().utf8 {
            hash ^= UInt32(byte)
            hash = hash &* 0x0100_0193
        }
        return hash
    }

    /// The palette slot a server always gets.
    public static func slot(for server: String) -> Int { Int(hash(server) % UInt32(palette.count)) }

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

extension String {
    fileprivate var nilIfBlank: String? { trimmingCharacters(in: .whitespaces).isEmpty ? nil : self }
}
