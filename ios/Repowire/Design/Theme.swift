import RepowireKit
import SwiftUI
import UIKit

/// The Repowire Design System on iOS: warm-paper neutrals, one cobalt accent,
/// system type for prose and monospaced type for technical chrome. Views take
/// every color, space, radius, and font from here; `scripts/design-lint.py`
/// fails the build on raw values.
nonisolated enum Theme {
    enum Palette {
        // Light values mirror the semantic tokens in web/app/globals.css (#602).
        // Dark is the phone's own: true black with system greys, Prass's
        // reference (ChatGPT on iOS), rather than the web's warm near-black.
        // docs/contributing/design-system.md lists them with their contrast floor.
        static let page = dynamic(light: 0xFCFBFA, dark: 0x000000)
        static let surface = dynamic(light: 0xFFFFFF, dark: 0x1C1C1E)
        static let sunken = dynamic(light: 0xF7F6F3, dark: 0x1C1C1E)
        static let foreground = dynamic(light: 0x141413, dark: 0xF3F1EC)
        static let muted = dynamic(light: 0x4E4B46, dark: 0xB5B1A8)
        /// Tertiary text and placeholders (`--fg-subtle`), the lightest neutral that is still text.
        static let subtle = dynamic(light: 0x67635C, dark: 0x9A968E)
        /// Accent for text, icons, and tint.
        static let accent = dynamic(light: 0x2C54DD, dark: 0x7590EC)
        /// Solid accent behind `onAccent` text (primary buttons, your bubbles).
        /// Dark mode keeps the bright accent and puts dark text on it.
        static let accentFill = dynamic(light: 0x2C54DD, dark: 0x7590EC)
        static let accentSoft = dynamic(light: 0xEEF2FF, dark: 0x202636)
        /// Your side of a conversation: saturated cobalt with white text in both
        /// themes, as Messages keeps its blue, instead of dark mode's bright accent.
        static let bubble = dynamic(light: 0x2C54DD, dark: 0x2F6BF5)
        static let onBubble = dynamic(light: 0xFFFFFF, dark: 0xFFFFFF)
        static let border = dynamic(light: 0xE8E5DF, dark: 0x2C2C2E)
        /// Monogram fills, one per agent by its id: muted hues dark enough that
        /// white initials pass contrast (7:1 or better) in both themes. The orchestrator takes the bubble blue.
        static let monograms: [Color] = [
            dynamic(light: 0x46546A, dark: 0x46546A), dynamic(light: 0x62467A, dark: 0x62467A),
            dynamic(light: 0x2C5F52, dark: 0x2C5F52), dynamic(light: 0x6E4F27, dark: 0x6E4F27),
            dynamic(light: 0x723A46, dark: 0x723A46), dynamic(light: 0x34507A, dark: 0x34507A),
        ]
        static let success = dynamic(light: 0x1A7349, dark: 0x4EB37E)
        static let warning = dynamic(light: 0x925810, dark: 0xE0B14A)
        static let danger = dynamic(light: 0xB83528, dark: 0xE57368)
        /// A diff's added and removed lines: a faint wash of success and
        /// danger under foreground text, which keeps its contrast.
        static let added = dynamic(light: 0xE5F3EA, dark: 0x12301F)
        static let removed = dynamic(light: 0xFAE8E5, dark: 0x3A1916)
        /// Text and icons on a solid accent fill (`--on-accent`).
        static let onAccent = dynamic(light: 0xFFFFFF, dark: 0x0E0E0D)
        /// An MCP server's tool icon: its slot of the palette shared with the
        /// web (`ServerColour`, docs/reference/server-colours.md).
        static func server(_ server: String) -> Color {
            let colour = ServerColour.palette[ServerColour.slot(for: server)]
            return dynamic(light: colour.light, dark: colour.dark)
        }

        fileprivate static func dynamic(light: UInt32, dark: UInt32) -> Color {
            Color(uiColor: UIColor { $0.userInterfaceStyle == .dark ? UIColor(hex: dark) : UIColor(hex: light) })
        }
    }

    /// 4pt grid.
    enum Space {
        static let xxs: CGFloat = 2
        static let xs: CGFloat = 4
        static let s: CGFloat = 8
        static let m: CGFloat = 12
        static let l: CGFloat = 16
        static let xl: CGFloat = 24
        static let xxl: CGFloat = 32
    }

    enum Radius {
        static let control: CGFloat = 14
        static let card: CGFloat = 20
        /// Conversation bubbles: rounder than cards, so messages read as speech.
        static let bubble: CGFloat = 20
        /// The composer pill: round at one line, a soft rectangle as it grows.
        static let pill: CGFloat = 24
    }

    enum Stroke {
        static let hairline: CGFloat = 1
        /// A drop target's outline.
        static let focus: CGFloat = 2
    }

    enum Size {
        static let statusDot: CGFloat = 8
        /// The most the pinned earlier questions take above the composer.
        static let pinnedAsks: CGFloat = 260
        /// The pinned strip at the largest text sizes: room for one card, the thread still in view.
        static let pinnedAsksMax: CGFloat = 420
        static let avatar: CGFloat = 36
        /// A monogram beside a card's header.
        static let avatarSmall: CGFloat = 24
        /// The badge on an avatar's corner (kind or status).
        static let avatarBadge: CGFloat = 16
        /// The composer's round buttons (attach, send) and the jump-to-latest chip.
        static let roundButton: CGFloat = 36
        /// Attachment thumbnails in the composer.
        static let thumbnail: CGFloat = 56
        static let tapTarget: CGFloat = 44
        /// The working dot sits in a box this size so rows line up with status dots.
        static let orbCompact: CGFloat = 16
        /// The breathing dot itself: small beside a name, ChatGPT-sized in a thread.
        static let dotCompact: CGFloat = 8
        static let orbLarge: CGFloat = 14
        /// The landing mark's width; matches the relay landing page.
        static let relayMark: CGFloat = 220
    }

    /// Critically damped by default; nothing here bounces without a gesture behind it.
    enum Motion {
        /// UI tests launch with `-stillMotion`: nothing moves, so a query or a
        /// long-press never races an animation or a settling layout (#794).
        static let still = ProcessInfo.processInfo.arguments.contains("-stillMotion")
        static let standard: Animation? = still ? nil : .spring(response: 0.35, dampingFraction: 1)
        static let quick: Animation? = still ? nil : .spring(response: 0.25, dampingFraction: 1)
    }

    /// A pane's colours (#665). The 16 a terminal names follow the theme, in
    /// light and dark; the 256-colour cube, its greys and truecolour are the
    /// program's own values.
    enum Terminal {
        static let background = Palette.sunken
        static let foreground = Palette.foreground
        /// Black, red, green, yellow, blue, magenta, cyan, white, then their
        /// bright forms. Black and white stay readable on either page.
        private static let named: [Color] = [
            Palette.dynamic(light: 0x141413, dark: 0x48484A), Palette.dynamic(light: 0xB83528, dark: 0xE57368),
            Palette.dynamic(light: 0x1A7349, dark: 0x4EB37E), Palette.dynamic(light: 0x925810, dark: 0xE0B14A),
            Palette.dynamic(light: 0x2C54DD, dark: 0x7590EC), Palette.dynamic(light: 0x8E3A8C, dark: 0xD483D2),
            Palette.dynamic(light: 0x16707A, dark: 0x5BBCC6), Palette.dynamic(light: 0x8A867E, dark: 0xD8D4CC),
            Palette.dynamic(light: 0x67635C, dark: 0x8E8E93), Palette.dynamic(light: 0xD2402F, dark: 0xF08C82),
            Palette.dynamic(light: 0x23905C, dark: 0x6FD39C), Palette.dynamic(light: 0xA9690F, dark: 0xF0CB6E),
            Palette.dynamic(light: 0x4A6CF0, dark: 0x97ADF5), Palette.dynamic(light: 0xA449A2, dark: 0xE6A2E4),
            Palette.dynamic(light: 0x1C8794, dark: 0x7FD4DC), Palette.dynamic(light: 0x4E4B46, dark: 0xF3F1EC),
        ]

        static func color(_ color: TerminalColor) -> Color {
            if case .indexed(let index) = color, index < 16 { return named[Int(index)] }
            guard let (red, green, blue) = color.components else { return foreground }
            return Color(red: Double(red) / 255, green: Double(green) / 255, blue: Double(blue) / 255)
        }

    }

    enum Typeface {
        /// A pane's grid at a point size (pinch zoom sets it, not Dynamic
        /// Type: a reflowed grid would misrepresent the screen).
        static func terminal(size: CGFloat, bold: Bool = false, italic: Bool = false) -> Font {
            let font = Font.system(size: size, weight: bold ? .bold : .regular, design: .monospaced)
            return italic ? font.italic() : font
        }

        /// How wide a pane's cell is at a point size, and how wide a character
        /// draws in it (a fallback font draws CJK, emoji and symbols at their
        /// own widths, which the grid then pads to whole cells).
        static func terminalWidth(of text: String, size: CGFloat) -> CGFloat {
            (text as NSString).size(withAttributes: [.font: UIFont.monospacedSystemFont(ofSize: size, weight: .regular)]).width
        }

        /// Technical chrome: peer names, ids, paths, timestamps.
        static func mono(_ style: Font.TextStyle, weight: Font.Weight = .regular) -> Font {
            .system(style, design: .monospaced, weight: weight)
        }

        /// A markdown heading in a body, as the web sizes it: h1 1.25x the body
        /// size, h2 1.15x, h3 1.05x, h4 to h6 the body size; all semibold.
        /// Follows Dynamic Type through the body size.
        static func heading(_ level: Int) -> Font {
            let scale: CGFloat = [1: 1.25, 2: 1.15, 3: 1.05][level] ?? 1
            return .system(size: UIFont.preferredFont(forTextStyle: .body).pointSize * scale, weight: .semibold)
        }
    }
}

nonisolated extension UIColor {
    convenience init(hex: UInt32) {
        self.init(
            red: CGFloat((hex >> 16) & 0xFF) / 255,
            green: CGFloat((hex >> 8) & 0xFF) / 255,
            blue: CGFloat(hex & 0xFF) / 255,
            alpha: 1
        )
    }
}
