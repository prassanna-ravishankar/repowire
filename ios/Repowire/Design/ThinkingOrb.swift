import RepowireKit
import SwiftUI

/// Indeterminate "agent is working" indicator, after ChatGPT's: one solid dot
/// that breathes where the reply will appear. Shown only while a peer reports
/// `working` or a reply is awaited; it is never progress. Under Reduce Motion
/// it holds still.
struct ThinkingOrb: View {
    enum Preset {
        /// Beside a name, in a header or a list row.
        case compact
        /// At the foot of a conversation, where the reply will land.
        case large

        var side: CGFloat { self == .compact ? Theme.Size.dotCompact : Theme.Size.orbLarge }
    }

    var preset: Preset = .compact
    var tint: Color = Theme.Palette.foreground
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    /// UI tests launch with `-stillMotion`: a breath that never ends keeps the
    /// app from going idle, and XCUITest's queries time out waiting (#794).
    private static let still = ProcessInfo.processInfo.arguments.contains("-stillMotion")

    var body: some View {
        Circle()
            .fill(tint)
            .phaseAnimator(reduceMotion || Self.still ? [true] : [true, false]) { dot, full in
                // ChatGPT's rhythm: a slow inhale and exhale, about 1.8 s a breath.
                dot.scaleEffect(full ? 1 : 0.72).opacity(full ? 1 : 0.55)
            } animation: { _ in
                .easeInOut(duration: 0.9)
            }
            .frame(width: preset.side, height: preset.side)
            .frame(width: Theme.Size.orbCompact, height: Theme.Size.orbCompact)
            .accessibilityHidden(true)
    }
}

extension Peer {
    /// The daemon reports `turn_state`; only `working` animates.
    var isWorking: Bool { turnState == "working" }
}

/// Status glyph for a peer: the orb while it works, the dot otherwise.
struct PeerActivity: View {
    let peer: Peer
    var preset: ThinkingOrb.Preset = .compact

    var body: some View {
        if peer.isWorking {
            ThinkingOrb(preset: preset)
        } else {
            StatusDot(status: peer.status)
                .frame(width: Theme.Size.orbCompact, height: Theme.Size.orbCompact)
        }
    }
}

#Preview {
    HStack(spacing: Theme.Space.xl) {
        ThinkingOrb()
        ThinkingOrb(preset: .large)
    }
    .padding(Theme.Space.xl)
}
