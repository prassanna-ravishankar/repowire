#if DEBUG
    import SwiftUI
    import UIKit

    /// UI tests only (`-measureAudit`): an element whose value is how many
    /// times a measured room has changed. A room that settles changes a few
    /// times and stops; a room fed by what is laid out in it changes on every
    /// layout and the app never goes idle (#1233). A test reads the count once
    /// the screen has settled and again a while later.
    struct MeasureAudit: UIViewRepresentable {
        static let enabled = ProcessInfo.processInfo.arguments.contains("-measureAudit")
        @MainActor private static var changes = 0

        /// A measured room changed.
        @MainActor static func changed() {
            if enabled { changes += 1 }
        }

        func makeUIView(context: Context) -> Probe { Probe() }
        func updateUIView(_ view: Probe, context: Context) {}

        final class Probe: UIView {
            override init(frame: CGRect) {
                super.init(frame: frame)
                isUserInteractionEnabled = false
                isAccessibilityElement = true
                accessibilityLabel = "Measure audit"
                accessibilityIdentifier = "debug.measureAudit"
            }

            @available(*, unavailable)
            required init?(coder: NSCoder) { nil }

            /// Read on every query, so a test gets the count as it is now.
            override var accessibilityValue: String? {
                get { "\(MeasureAudit.changes)" }
                set {}
            }
        }
    }
#endif
