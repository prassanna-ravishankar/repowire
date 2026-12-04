import SwiftUI

/// Keeps a scroll view of messages on its newest one while the reader is
/// there, and leaves it alone once they scroll up (#845, as the web's #843
/// does in Conversation and the agent view).
///
/// - At the end: the bottom of what shows above the bar reaches the end of
///   the content. A marker's visibility proved unreliable on a phone under
///   the glass. `containerSize` already leaves out the insets, so this is the
///   visible rect less the bottom inset: subtracting the inset from
///   `containerSize` again read false at the newest message (CI probe:
///   offset -59, container 509, insets 179/184, content 630).
/// - Reading: only your own scroll leaves the end, not content settling. A
///   touch that ends at the end rejoins it (before, a streaming reply grew
///   past the edge and the jump chip came up while you sat at the bottom).
/// - Following: rows that grow while you are at the end (a long reply
///   arriving, Show all, a bubble settling taller than the lazy stack
///   estimated) can leave the bottom anchor short, so the view follows them.
///   Away from the end, nothing moves under your eyes. A scroll already in
///   motion (the jump button's, a send's) is never moved: growth then waits
///   for the view to come to rest and follows once. Following mid-animation
///   fought those scrolls while lazy rows settled (#894's first CI runs: the
///   jump button never cleared, and sends timed out on a busy main thread).
///   Content that fits on screen has no end out of view, only insets that
///   move (the keyboard, the reply bar, the chip row): it is never followed.
///   Following it put a short thread's only question under the keyboard,
///   which raised the waiting chip, which moved the insets again (#894's
///   third CI run: a blank thread, and a run loop that never went idle).
struct FollowsEnd: ViewModifier {
    @Binding var position: ScrollPosition
    @Binding var atEnd: Bool
    @Binding var reading: Bool
    /// Room under the content a view keeps for its own chrome (chips over
    /// the composer), counted as visible.
    var slot: CGFloat = 0
    /// False where the end is not the newest message, or before a view has
    /// landed: an older page, or the first load.
    var active = true
    @State private var phase = ScrollPhase.idle
    @State private var pending = false
    @State private var fits = true
    @State private var origin = CGPoint.zero
    /// UI tests read how often the view followed (`follows.count`).
    @State private var follows = 0
    /// Opt-in, bounded geometry history for fixture failures; never runs in normal use.
    private let diagnoses = ProcessInfo.processInfo.arguments.contains("-scrollDiagnostics")
    @State private var snapshots: [String] = []
    @State private var publications = 0
    @State private var lastPublished = "none"

    nonisolated struct Edge: Equatable {
        var height: CGFloat
        var atEnd: Bool
        /// All of the content shows: nothing to follow.
        var fits: Bool
        /// The content origin, including the scroll view's own margins.
        var origin: CGPoint
    }

    func body(content: Content) -> some View {
        content
            .defaultScrollAnchor(reading ? nil : .bottom, for: .sizeChanges)
            .onScrollGeometryChange(for: Edge.self) { [slot] geometry in
                let visibleBottom = geometry.visibleRect.maxY - (geometry.contentInsets.bottom - slot)
                return Edge(
                    height: geometry.contentSize.height.rounded(),
                    atEnd: visibleBottom >= geometry.contentSize.height - Theme.Size.tapTarget,
                    fits: geometry.contentSize.height <= geometry.containerSize.height,
                    origin: CGPoint(x: -geometry.contentInsets.leading, y: -geometry.contentInsets.top))
            } action: { old, new in
                if diagnoses {
                    publications += 1
                    lastPublished = "height=\(new.height) atEnd=\(new.atEnd) fits=\(new.fits) origin=\(new.origin)"
                }
                atEnd = new.atEnd
                fits = new.fits
                origin = new.origin
                normalizeBottomRequest()
                if new.atEnd { reading = false }
                // Growth that pushed the end out of view while you were at it.
                guard active, !reading, !new.fits, old.atEnd, !new.atEnd, new.height > old.height else { return }
                if phase == .idle { follow() } else { pending = true }
            }
            .onChange(of: position.edge) { normalizeBottomRequest() }
            .onScrollGeometryChange(for: String.self) { [diagnoses, slot] geometry in
                guard diagnoses else { return "" }
                return
                    "offset=\(geometry.contentOffset) content=\(geometry.contentSize) container=\(geometry.containerSize) insets=\(geometry.contentInsets) visible=\(geometry.visibleRect) slot=\(slot) computedAtEnd=\(geometry.visibleRect.maxY - (geometry.contentInsets.bottom - slot) >= geometry.contentSize.height - Theme.Size.tapTarget)"
            } action: { _, snapshot in
                guard diagnoses else { return }
                snapshots.append(
                    "\(snapshot) fits=\(fits) reading=\(reading) atEnd=\(atEnd) phase=\(phase) follows=\(follows) sizeAnchor=\(reading ? "nil" : "bottom") edge=\(String(describing: position.edge)) point=\(String(describing: position.point)) user=\(position.isPositionedByUser)"
                )
                snapshots = Array(snapshots.suffix(16))
            }
            .onScrollPhaseChange { _, new in
                phase = new
                if new == .interacting {
                    reading = true
                    pending = false
                } else if new == .idle {
                    if atEnd { reading = false }
                    if pending, active, !reading, !atEnd, !fits { follow() }
                    pending = false
                }
            }
            .overlay(alignment: .topLeading) {
                if diagnoses {
                    Color.clear.frame(width: Theme.Stroke.hairline, height: Theme.Stroke.hairline)
                        .accessibilityElement()
                        .accessibilityIdentifier("scroll.geometry")
                        .accessibilityValue(
                            snapshots.joined(separator: "\n")
                                + "\nCURRENT fits=\(fits) reading=\(reading) atEnd=\(atEnd) phase=\(phase) edge=\(String(describing: position.edge)) point=\(String(describing: position.point)) publications=\(publications) lastPublishedEdge=[\(lastPublished)]"
                        )
                }
            }
            .overlay(alignment: .topTrailing) {
                if Theme.Motion.still {
                    Color.clear.frame(width: Theme.Stroke.hairline, height: Theme.Stroke.hairline)
                        .accessibilityElement()
                        .accessibilityIdentifier("follows.count")
                        .accessibilityValue("\(follows)")
                }
            }
    }

    /// A short thread has no bottom outside the viewport. An edge request
    /// retained across keyboard/chrome changes can instead put its entire
    /// content above the screen. Resolve that request once to its visible
    /// origin; overflowing content and explicit question-ID jumps keep their
    /// original targets. This is request normalization, not a geometry timer.
    private func normalizeBottomRequest() {
        #if DEBUG
            // A controlled fixture baseline, with the same geometry probes.
            if ProcessInfo.processInfo.arguments.contains("-fixtures")
                && ProcessInfo.processInfo.arguments.contains("-baselineBottomRequests")
            {
                return
            }
        #endif
        guard fits, position.edge == .bottom else { return }
        position.scrollTo(point: origin)
    }

    private func follow() {
        follows += 1
        position.scrollTo(edge: .bottom)
    }
}

extension View {
    func followsEnd(
        _ position: Binding<ScrollPosition>, atEnd: Binding<Bool>, reading: Binding<Bool>, slot: CGFloat = 0, active: Bool = true
    ) -> some View {
        modifier(FollowsEnd(position: position, atEnd: atEnd, reading: reading, slot: slot, active: active))
    }
}
