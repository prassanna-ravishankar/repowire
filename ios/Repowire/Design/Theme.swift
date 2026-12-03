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
        /// The agent's side of a conversation: a warm grey, as Messages uses grey.
        static let agentBubble = dynamic(light: 0xEFEDE8, dark: 0x2C2C2E)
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
        /// Text and icons on a solid accent fill (`--on-accent`).
        static let onAccent = dynamic(light: 0xFFFFFF, dark: 0x0E0E0D)
        static let onAccentMuted = onAccent.opacity(0.9)

        private static func dynamic(light: UInt32, dark: UInt32) -> Color {
            Color(uiColor: UIColor { $0.userInterfaceStyle == .dark ? UIColor(hex: dark) : UIColor(hex: light) })
        }
    }

    /// A terminal is dark in both themes, as one is on the computer: ANSI
    /// colours are chosen against a dark background.
    enum Terminal {
        static let background = Color(uiColor: UIColor(hex: 0x0E0F12))
        static let foreground = Color(uiColor: UIColor(hex: 0xD7DAE0))
        /// The 16 named colours (normal, then bright).
        static let named: [Color] = [
            0x1C1E24, 0xE06C6C, 0x7FBF7F, 0xE0B14A, 0x6E9BF5, 0xC28AE0, 0x5FBFBF, 0xC8CCD4,
            0x5A606B, 0xF08A8A, 0x9FDF9F, 0xF0CB6A, 0x93B5FF, 0xD7A6F0, 0x7FDADA, 0xF3F4F6,
        ].map { Color(uiColor: UIColor(hex: $0)) }
        static let fontSize: CGFloat = 11
        static let fontRange: ClosedRange<CGFloat> = 6...22

        /// 0 to 15 from the palette; 16 to 231 the 6×6×6 cube; 232 to 255 greys.
        static func colour(_ colour: TerminalRun.Colour) -> Color {
            switch colour {
            case .rgb(let r, let g, let b):
                return Color(red: Double(r) / 255, green: Double(g) / 255, blue: Double(b) / 255)
            case .indexed(let index) where index < 16:
                return Theme.Terminal.named[index]
            case .indexed(let index) where index < 232:
                let cube = index - 16
                let level = { (step: Int) in step == 0 ? 0.0 : (Double(step) * 40 + 55) / 255 }
                return Color(red: level(cube / 36), green: level(cube / 6 % 6), blue: level(cube % 6))
            case .indexed(let index):
                let grey = (Double(index - 232) * 10 + 8) / 255
                return Color(red: grey, green: grey, blue: grey)
            }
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
        static let avatar: CGFloat = 36
        /// A monogram beside a card's header.
        static let avatarSmall: CGFloat = 24
        /// The badge on an avatar's corner (kind or status).
        static let avatarBadge: CGFloat = 16
        /// The composer's round buttons (attach, send) and the jump-to-latest chip.
        static let roundButton: CGFloat = 36
        /// Attachment thumbnails in the composer.
        static let thumbnail: CGFloat = 56
        /// Leading status symbol column in list rows.
        static let statusIcon: CGFloat = 24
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

    enum Typeface {
        /// Technical chrome: peer names, ids, paths, timestamps, eyebrows.
        static func mono(_ style: Font.TextStyle, weight: Font.Weight = .regular) -> Font {
            .system(style, design: .monospaced, weight: weight)
        }

        static let eyebrow = Font.system(.caption2, design: .monospaced, weight: .semibold)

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
