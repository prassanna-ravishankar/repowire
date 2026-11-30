import RepowireKit
import SwiftUI

extension Peer.Status {
    var color: Color {
        switch self {
        case .online: Theme.Palette.success
        case .busy: Theme.Palette.warning
        case .offline: Theme.Palette.subtle
        }
    }

    var label: String {
        switch self {
        case .online: "Online"
        case .busy: "Busy"
        case .offline: "Offline"
        }
    }
}

/// Status is never color alone: the dot is decorative and every row that
/// shows one also shows or announces the status in words.
struct StatusDot: View {
    let status: Peer.Status

    var body: some View {
        Circle()
            .fill(status.color)
            .frame(width: Theme.Size.statusDot, height: Theme.Size.statusDot)
            .accessibilityHidden(true)
    }
}

/// Uppercase mono label for section eyebrows and badges.
struct Eyebrow: View {
    let text: String
    var color: Color = Theme.Palette.muted

    var body: some View {
        Text(text.uppercased())
            .font(Theme.Typeface.eyebrow)
            .tracking(0.8)
            .foregroundStyle(color)
    }
}

struct Badge: View {
    let text: String
    var tint: Color = Theme.Palette.muted

    /// A neutral badge reads in the text colour; a coloured one keeps its hue.
    /// Either way the fill is strong enough that small text passes contrast.
    var body: some View {
        Text(text)
            .font(Theme.Typeface.mono(.caption2, weight: .medium))
            .foregroundStyle(tint == Theme.Palette.muted ? Theme.Palette.foreground : tint)
            .padding(.horizontal, Theme.Space.s)
            .padding(.vertical, Theme.Space.xxs)
            .background(Capsule().fill(tint.opacity(0.16)))
            .lineLimit(1)
            .fixedSize()
    }
}

/// A row header that sits on one line at regular sizes and stacks at
/// accessibility text sizes, so names and badges never hyphenate or squeeze.
struct HeaderRow<Leading: View, Trailing: View>: View {
    @Environment(\.dynamicTypeSize) private var size
    @ViewBuilder var leading: Leading
    @ViewBuilder var trailing: Trailing

    var body: some View {
        if size.isAccessibilitySize {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                leading
                trailing
            }
        } else {
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                leading
                Spacer(minLength: 0)
                trailing
            }
        }
    }
}

/// White card on warm paper with a hairline border, the system's base container.
struct Card<Content: View>: View {
    @ViewBuilder var content: Content

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) { content }
            .padding(Theme.Space.l)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous).fill(Theme.Palette.surface))
            .overlay(
                RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous).strokeBorder(
                    Theme.Palette.border, lineWidth: Theme.Stroke.hairline))
    }
}

/// Primary is solid cobalt; secondary is a quiet bordered control. Capsules,
/// as iOS 26 draws its own buttons. Feedback lands on press, not release, and a
/// disabled button looks disabled rather than faded.
struct RWButtonStyle: ButtonStyle {
    enum Kind { case primary, secondary, destructive }
    var kind: Kind = .primary

    func makeBody(configuration: Configuration) -> some View {
        Styled(kind: kind, configuration: configuration)
    }

    private struct Styled: View {
        let kind: Kind
        let configuration: Configuration
        @Environment(\.isEnabled) private var enabled

        var body: some View {
            configuration.label
                .font(.body.weight(.semibold))
                .frame(maxWidth: .infinity, minHeight: Theme.Size.tapTarget)
                .padding(.horizontal, Theme.Space.l)
                .foregroundStyle(foreground)
                .background(background, in: .capsule)
                .overlay(Capsule().strokeBorder(border, lineWidth: Theme.Stroke.hairline))
                .opacity(configuration.isPressed ? 0.75 : 1)
                .scaleEffect(configuration.isPressed ? 0.97 : 1)
                .animation(Theme.Motion.quick, value: configuration.isPressed)
                .contentShape(.capsule)
        }

        private var foreground: AnyShapeStyle {
            guard enabled else { return AnyShapeStyle(.tertiary) }
            switch kind {
            case .primary: return AnyShapeStyle(Theme.Palette.onAccent)
            case .secondary: return AnyShapeStyle(Theme.Palette.foreground)
            case .destructive: return AnyShapeStyle(Theme.Palette.danger)
            }
        }

        private var background: AnyShapeStyle {
            guard enabled else { return AnyShapeStyle(.quaternary) }
            return kind == .primary ? AnyShapeStyle(Theme.Palette.accentFill) : AnyShapeStyle(Theme.Palette.surface)
        }

        private var border: Color {
            kind == .primary || !enabled ? .clear : Theme.Palette.border
        }
    }
}

extension ButtonStyle where Self == RWButtonStyle {
    static var rwPrimary: RWButtonStyle { RWButtonStyle(kind: .primary) }
    static var rwSecondary: RWButtonStyle { RWButtonStyle(kind: .secondary) }
    static var rwDestructive: RWButtonStyle { RWButtonStyle(kind: .destructive) }
}

/// "2 min ago" in grey, as Mail dates a row; refreshed by the system.
struct Timestamp: View {
    let date: Date?

    var body: some View {
        if let date {
            Text(date, format: .relative(presentation: .numeric, unitsStyle: .abbreviated))
                .font(.footnote)
                .foregroundStyle(Theme.Palette.muted)
                .monospacedDigit()
        }
    }
}

extension View {
    /// Warm-paper page background behind lists and scroll views.
    /// The page colour behind a list, with the list's secondary text (system
    /// section headers and footers) in `muted`, which passes contrast on it;
    /// the system grey only nearly does on warm paper.
    func pageBackground() -> some View {
        scrollContentBackground(.hidden)
            .background(Theme.Palette.page)
            .foregroundStyle(Theme.Palette.foreground, Theme.Palette.muted)
    }
}
