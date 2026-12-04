import SwiftUI

/// Selects a newest-message target before publishing a scroll request. Fitting
/// content has no bottom outside the viewport; a retained bottom-edge intent
/// can otherwise move a short thread off screen as keyboard insets change.
struct EndScrollPosition {
    var position = ScrollPosition()
    var measurement: Measurement?

    nonisolated struct Measurement: Equatable {
        var fits: Bool
        var origin: CGPoint

        init(_ geometry: ScrollGeometry) {
            fits = geometry.contentSize.height <= geometry.containerSize.height
            origin = CGPoint(x: -geometry.contentInsets.leading, y: -geometry.contentInsets.top)
        }
    }

    /// The existing end check and target facts from one geometry observation.
    nonisolated struct Edge: Equatable {
        var measurement: Measurement
        var atEnd: Bool

        init(_ geometry: ScrollGeometry, slot: CGFloat) {
            measurement = Measurement(geometry)
            let visibleBottom = geometry.visibleRect.maxY - (geometry.contentInsets.bottom - slot)
            atEnd = visibleBottom >= geometry.contentSize.height - Theme.Size.tapTarget
        }
    }

    mutating func scrollToLatest() {
        if let measurement, measurement.fits {
            position.scrollTo(point: measurement.origin)
        } else {
            // Unknown layout keeps the existing initial-landing intent.
            position.scrollTo(edge: .bottom)
        }
    }

    /// The explicit jump action, shared with the debug scroll mechanism probe.
    mutating func jumpToLatest(reading: inout Bool, unseen: inout Int) {
        reading = false
        unseen = 0
        withAnimation(Theme.Motion.standard) { scrollToLatest() }
    }
}
