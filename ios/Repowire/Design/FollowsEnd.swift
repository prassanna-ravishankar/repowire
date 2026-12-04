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

    nonisolated struct Edge: Equatable {
        var height: CGFloat
        var atEnd: Bool
    }

    func body(content: Content) -> some View {
        content
            .defaultScrollAnchor(reading ? nil : .bottom, for: .sizeChanges)
            .onScrollGeometryChange(for: Edge.self) { [slot] geometry in
                let visibleBottom = geometry.visibleRect.maxY - (geometry.contentInsets.bottom - slot)
                return Edge(
                    height: geometry.contentSize.height.rounded(),
                    atEnd: visibleBottom >= geometry.contentSize.height - Theme.Size.tapTarget)
            } action: { old, new in
                atEnd = new.atEnd
                if new.atEnd { reading = false }
                // Growth that pushed the end out of view while you were at it.
                guard active, !reading, old.atEnd, !new.atEnd, new.height > old.height else { return }
                if phase == .idle { position.scrollTo(edge: .bottom) } else { pending = true }
            }
            .onScrollPhaseChange { _, new in
                phase = new
                if new == .interacting {
                    reading = true
                    pending = false
                } else if new == .idle {
                    if atEnd { reading = false }
                    if pending, active, !reading, !atEnd { position.scrollTo(edge: .bottom) }
                    pending = false
                }
            }
    }
}

extension View {
    func followsEnd(
        _ position: Binding<ScrollPosition>, atEnd: Binding<Bool>, reading: Binding<Bool>, slot: CGFloat = 0, active: Bool = true
    ) -> some View {
        modifier(FollowsEnd(position: position, atEnd: atEnd, reading: reading, slot: slot, active: active))
    }
}
