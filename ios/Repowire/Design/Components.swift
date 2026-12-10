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
            // A neutral badge needs the stronger fill to read as one; a coloured
            // one keeps its fill light so its coloured text passes contrast.
            .background(tint.opacity(tint == Theme.Palette.muted ? 0.16 : 0.1), in: .capsule)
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
                // The name side keeps its width; a timestamp or badge yields first.
                leading.layoutPriority(1)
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
            .background(Theme.Palette.surface, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
            .overlay {
                RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous).strokeBorder(
                    Theme.Palette.border, lineWidth: Theme.Stroke.hairline)
            }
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
                .overlay { Capsule().strokeBorder(border, lineWidth: Theme.Stroke.hairline) }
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

extension Date {
    /// "5 min. ago": the one way the app says how long ago something was,
    /// Timestamp's style, for text that also says what happened then.
    func ago(relativeTo now: Date = .now) -> String {
        let formatter = RelativeDateTimeFormatter()
        formatter.dateTimeStyle = .numeric
        formatter.unitsStyle = .abbreviated
        return formatter.localizedString(for: min(self, now), relativeTo: now)
    }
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

/// An agent's monogram: its initials on a colour of its own, the same on every
/// screen, with an optional badge on the corner (what an item is, or the
/// agent's status). Decorative: the row beside it says the name and state.
struct Monogram<Badge: View>: View {
    let name: String
    let seed: String
    var isOrchestrator = false
    var size: CGFloat = Theme.Size.avatar
    @ViewBuilder var badge: Badge

    var body: some View {
        // The circle is the view and the initials sit on it at their own size:
        // a text frame as wide as the circle would take in the page at its
        // corners, and a thin letter ("I") then reads as fill on page colour.
        Circle()
            .fill(fill)
            .frame(width: size, height: size)
            .overlay {
                Text(PeerName.initials(name))
                    .font(.system(size: size * 0.4, weight: .semibold, design: .rounded))
                    .foregroundStyle(Theme.Palette.onBubble)
                    .minimumScaleFactor(0.5)
                    .lineLimit(1)
                    .padding(size * 0.15)
            }
            .overlay(alignment: .bottomTrailing) {
                badge.offset(x: size * 0.08, y: size * 0.08)
            }
            .accessibilityHidden(true)
    }

    private var fill: Color {
        if isOrchestrator { return Theme.Palette.bubble }
        let palette = Theme.Palette.monograms
        // A stable hash: String.hashValue changes between launches.
        let sum = seed.unicodeScalars.reduce(0) { ($0 &* 31 &+ Int($1.value)) & 0x7fff_ffff }
        return palette[sum % palette.count]
    }
}

extension Monogram where Badge == EmptyView {
    init(name: String, seed: String, isOrchestrator: Bool = false, size: CGFloat = Theme.Size.avatar) {
        self.init(name: name, seed: seed, isOrchestrator: isOrchestrator, size: size) { EmptyView() }
    }
}

/// A small symbol in a ring of the page colour, for a monogram's corner.
struct AvatarBadge: View {
    let symbol: String
    let tint: Color

    var body: some View {
        Image(systemName: symbol)
            .font(.system(size: Theme.Size.avatarBadge * 0.55, weight: .bold))
            .foregroundStyle(Theme.Palette.onBubble)
            .frame(width: Theme.Size.avatarBadge, height: Theme.Size.avatarBadge)
            .background(tint, in: .circle)
            .background { Circle().fill(Theme.Palette.surface).padding(-2) }
    }
}

/// A calm empty state, as ChatGPT greets an empty screen: two lines, centred,
/// no illustration. The first says what is true, the second what comes next;
/// an optional third gives a concrete step. Errors keep ContentUnavailableView.
/// Text that is a name, host, path, id or code, shown exactly as written.
///
/// It never gains a hyphen: at the largest sizes the system hyphenated
/// `Orchestrator` as `Orchestrat-` / `or`, which changes what a name says
/// while VoiceOver and Copy keep the real string (#1180). A word wider than
/// the line breaks between characters instead. Hyphenation is per language
/// and "zxx" (no linguistic content) has none, but SwiftUI also hands the
/// typesetting language to VoiceOver, which would then read the words as no
/// language; so VoiceOver gets the same text from a representation in the
/// user's language. Prose (what an agent or a person wrote) stays a plain
/// `Text` and hyphenates as its language does. The design lint asks for this
/// wherever a Text shows a name, host, path or id.
struct ExactText: View {
    private let text: Text

    init(_ string: String) { text = Text(verbatim: string) }

    /// A composed run, such as a name and its coloured state.
    init(_ text: Text) { self.text = text }

    var body: some View {
        text
            .typesettingLanguage(Locale.Language(identifier: "zxx"))
            .accessibilityRepresentation { text.typesettingLanguage(.automatic) }
    }
}

struct CalmEmpty: View {
    let title: String
    let line: String
    var detail: String?

    var body: some View {
        VStack(spacing: Theme.Space.xxs) {
            ExactText(title).foregroundStyle(Theme.Palette.foreground)
            Text(line).foregroundStyle(Theme.Palette.muted)
            if let detail {
                Text(markdown: detail)
                    .font(.footnote)
                    .foregroundStyle(Theme.Palette.muted)
                    .padding(.top, Theme.Space.m)
            }
        }
        .font(.title3)
        .multilineTextAlignment(.center)
        .padding(.horizontal, Theme.Space.xl)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .accessibilityElement(children: .combine)
    }

    /// "Morning", "Afternoon" or "Evening", for screens that greet you.
    static func greeting(at date: Date) -> String {
        switch Calendar.current.component(.hour, from: date) {
        case 5..<12: "Morning"
        case 12..<17: "Afternoon"
        default: "Evening"
        }
    }
}

/// Lays its views out in rows, left to right, starting a row when the next
/// view would pass the width: an ask's chips, side by side while they fit.
struct WrappingRow: Layout {
    var spacing: CGFloat = Theme.Space.s

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        var size = CGSize.zero
        for (index, row) in rows(for: subviews, width: proposal.width ?? .infinity).enumerated() {
            var width: CGFloat = 0
            var height: CGFloat = 0
            for item in row {
                width += item.width
                height = max(height, item.height)
            }
            width += spacing * CGFloat(max(0, row.count - 1))
            size.width = max(size.width, width)
            size.height += height + (index > 0 ? spacing : 0)
        }
        return size
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        var index = 0
        var y = bounds.minY
        for row in rows(for: subviews, width: bounds.width) {
            var x = bounds.minX
            for size in row {
                subviews[index].place(at: CGPoint(x: x, y: y), proposal: ProposedViewSize(size))
                x += size.width + spacing
                index += 1
            }
            var height: CGFloat = 0
            for size in row { height = max(height, size.height) }
            y += height + spacing
        }
    }

    /// Each view at its own size, a view wider than the row given the row.
    private func rows(for subviews: Subviews, width: CGFloat) -> [[CGSize]] {
        var rows: [[CGSize]] = [[]]
        var used: CGFloat = 0
        for subview in subviews {
            var size = subview.sizeThatFits(.unspecified)
            size.width = min(size.width, width)
            if !rows[rows.count - 1].isEmpty, used + spacing + size.width > width {
                rows.append([])
                used = 0
            }
            used += (rows[rows.count - 1].isEmpty ? 0 : spacing) + size.width
            rows[rows.count - 1].append(size)
        }
        return rows
    }
}
