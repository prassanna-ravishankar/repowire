import RepowireKit
import SwiftUI

/// Where a scrolling thread ends, read from its geometry: Chat's messages
/// and an agent's work keep to it the same way (`restsAtEnd`). A reference
/// outside the view's state, so a scroll never redraws the screen.
final class ThreadEnd {
    /// The offset (`scrollTo(y:)`, from the content's top) that puts the end
    /// of the thread at the bottom of the room between the bars; zero for a
    /// thread that fits. Scrolls to the newest go here: by the last row's id
    /// they landed elsewhere when that row was taller than the room (the
    /// largest text), and depended on the lazy stack's estimates.
    fileprivate(set) var y: CGFloat = 0
    /// How far past its end the thread sits, negative short of it. A thread
    /// that fits ends at its top.
    fileprivate(set) var past: CGFloat = 0
    /// A scroll of ours is animating (the jump button's).
    fileprivate(set) var animating = false

    fileprivate func measure(_ geometry: ScrollGeometry) {
        let room = geometry.containerSize.height
        let content = geometry.contentSize.height
        y = max(0, content - room)
        past = geometry.contentOffset.y + geometry.contentInsets.top + room - max(content, room)
    }
}

extension View {
    /// At rest the thread sits at its end: never past it, held or not, and
    /// until the reader takes hold, never short of it, as the thread or the
    /// room for it changes (the keyboard, a growing draft, new work).
    /// Re-pinned in each layout, never by a scroll after it (that moves text
    /// mid-read). Not a size-change anchor: it moved the offset past the end
    /// on each change to a composer, and the screen went blank (TestFlight
    /// 37). SwiftUI also moves a resting offset by itself after a layout, a
    /// top inset past the end or part of a row short of it (#1002, #1007).
    /// Watches the whole geometry, offset included: a change reported alone
    /// was missed when it came with a scroll. Never while the reader's scroll
    /// moves (a flick's bounce) or one of ours animates, nor while `paused`
    /// (a page arriving above the reader's row, nothing to show).
    func restsAtEnd(
        _ end: ThreadEnd, follow: Binding<ThreadFollow>, position: Binding<ScrollPosition>, paused: @escaping () -> Bool
    ) -> some View {
        modifier(RestsAtEnd(end: end, follow: follow, position: position, paused: paused))
    }
}

private struct RestsAtEnd: ViewModifier {
    let end: ThreadEnd
    @Binding var follow: ThreadFollow
    @Binding var position: ScrollPosition
    let paused: () -> Bool

    func body(content: Content) -> some View {
        content
            .onScrollGeometryChange(for: ScrollGeometry.self, of: { $0 }) { _, geometry in
                end.measure(geometry)
                settle()
            }
            .onScrollGeometryChange(for: Edge.self, of: Edge.init) { _, edge in
                follow.measured(atBottom: edge.atBottom, fits: edge.fits)
            }
            .onScrollPhaseChange { _, phase in
                end.animating = phase == .animating
                follow.reader(moving: phase == .tracking || phase == .interacting || phase == .decelerating)
                // A change while it moved was let be: once still, it rests at its end
                // (the room grew under an animating scroll, and the thread stayed
                // past its end, the band blank).
                if phase == .idle { settle() }
            }
    }

    private func settle() {
        guard !follow.moving, !end.animating, !paused() else { return }
        guard end.past > 1 || (!follow.holding && end.past < -1) else { return }
        position.scrollTo(y: end.y)
    }

    /// The scroll view's facts the follow rules read.
    nonisolated struct Edge: Equatable {
        var atBottom: Bool
        var fits: Bool

        init(_ geometry: ScrollGeometry) {
            // containerSize already leaves out the insets; the visible rect
            // reaches under the bottom bar, so its inset comes off the bottom.
            let visibleBottom = geometry.visibleRect.maxY - geometry.contentInsets.bottom
            atBottom = visibleBottom >= geometry.contentSize.height - Theme.Size.tapTarget
            fits = geometry.contentSize.height <= geometry.containerSize.height
        }
    }
}
