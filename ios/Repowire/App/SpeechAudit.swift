#if DEBUG
    import SwiftUI
    import UIKit

    /// UI tests only (`-speechAudit`): an element whose value, read, walks
    /// every window's accessibility elements and lists each label VoiceOver
    /// would speak with the "zxx" language (#1180). SwiftUI stamps a Text's
    /// typesetting language onto its label, so `typesettingLanguage(zxx)`, set
    /// to stop hyphens, also makes VoiceOver treat the words as no language.
    /// A test asserts the value is "zxx: 0".
    ///
    /// Its label carries a trace of what a tap set off, for a tap that opens
    /// nothing (#1344): whether the app ran the action, and whether what it
    /// presents appeared. A test prints it when a sheet doesn't come.
    ///
    /// Every UI test's launch (`-traceTouches`) keeps that trace without the
    /// probe: a receipt on the app's window notes each touch, and a read-only
    /// element (`debug.trace`, a point that takes no touch) carries the trace,
    /// so a tap that shows no effect in any test says whether it reached the
    /// app (#1384). Only `-speechAudit` adds the probe, a tap target.
    ///
    /// It is also how a test cues the fixtures: a tap on it calls `onCue`
    /// (#1352). XCUITest on iOS has no accessibility actions, only touches,
    /// and a 1-point view never got the tap: it is a 44-point target at the
    /// leading edge, mid-screen, clear of the bars and of the rows' margin.
    /// It sits in a window of its own above the app's, which passes every
    /// other touch through, so a tap reaches it over a sheet too (the
    /// pairing sheet's cue, #1383).
    struct SpeechAudit: UIViewRepresentable {
        var onCue: () -> Void = {}

        static let enabled = ProcessInfo.processInfo.arguments.contains("-speechAudit")
        /// The touch receipt and the trace, which only watch: every UI test.
        static let traced = enabled || ProcessInfo.processInfo.arguments.contains("-traceTouches")
        /// The last steps noted, each with the seconds since the first: forty,
        /// as each tap notes two touches.
        @MainActor private static var trace: [String] = []
        @MainActor private static var first: TimeInterval?

        /// Notes a step of a tap ("About tapped", "About shown").
        @MainActor static func note(_ step: String) {
            guard traced else { return }
            let now = ProcessInfo.processInfo.systemUptime
            let seconds = now - (first ?? now)
            if first == nil { first = now }
            trace = Array((trace + [String(format: "%@ at %.2f s", step, seconds)]).suffix(40))
        }

        func makeUIView(context: Context) -> Anchor {
            let anchor = Anchor()
            anchor.probe.onCue = onCue
            return anchor
        }
        func updateUIView(_ view: Anchor, context: Context) { view.probe.onCue = onCue }
        static func dismantleUIView(_ view: Anchor, coordinator: ()) { view.overlay?.isHidden = true }

        /// Fills the app's root, and keeps the probe's window over the same
        /// screen as it turns.
        final class Anchor: UIView {
            let probe = Probe()
            private let trace = Trace()
            private(set) var overlay: Overlay?

            override func didMoveToWindow() {
                super.didMoveToWindow()
                guard overlay == nil, let window, let scene = window.windowScene else { return }
                window.addGestureRecognizer(TouchReceipt())
                let overlay = Overlay(windowScene: scene)
                overlay.windowLevel = .normal + 1
                overlay.addSubview(trace)
                if SpeechAudit.enabled { overlay.addSubview(probe) }
                overlay.isHidden = false
                self.overlay = overlay
                setNeedsLayout()
            }

            override func layoutSubviews() {
                super.layoutSubviews()
                guard let window, let overlay else { return }
                overlay.frame = window.frame
                let inset = window.safeAreaInsets
                let middle = inset.top + (window.bounds.height - inset.top - inset.bottom) / 2
                probe.frame = CGRect(x: inset.left, y: middle - 22, width: 44, height: 44)
            }
        }

        /// Notes each touch the app's window gets: where, and the view it hit,
        /// so a tap that shows no effect says whether it reached the app and
        /// what took it (#1384). It only watches: it never recognizes, never
        /// delays or cancels a touch, and runs beside every other gesture.
        final class TouchReceipt: UIGestureRecognizer, UIGestureRecognizerDelegate {
            init() {
                super.init(target: nil, action: nil)
                cancelsTouchesInView = false
                delaysTouchesBegan = false
                delaysTouchesEnded = false
                delegate = self
            }

            override func touchesBegan(_ touches: Set<UITouch>, with event: UIEvent) { note("began", touches) }
            override func touchesEnded(_ touches: Set<UITouch>, with event: UIEvent) {
                note("ended", touches)
                state = .failed
            }
            override func touchesCancelled(_ touches: Set<UITouch>, with event: UIEvent) {
                note("cancelled", touches)
                state = .failed
            }
            override func canPrevent(_ preventedGestureRecognizer: UIGestureRecognizer) -> Bool { false }
            override func canBePrevented(by preventingGestureRecognizer: UIGestureRecognizer) -> Bool { false }
            func gestureRecognizer(
                _ gestureRecognizer: UIGestureRecognizer, shouldRecognizeSimultaneouslyWith other: UIGestureRecognizer
            ) -> Bool { true }

            private func note(_ phase: String, _ touches: Set<UITouch>) {
                for touch in touches {
                    let point = touch.location(in: view)
                    // The view's type to its first "<": SwiftUI's generic
                    // hosting types run to hundreds of characters.
                    let hit = touch.view.map { String("\(type(of: $0))".prefix { $0 != "<" }) } ?? "nothing"
                    SpeechAudit.note(String(format: "Touch %@ at (%.0f, %.0f) on %@", phase, point.x, point.y, hit))
                }
            }
        }

        /// The trace, read by a test: one point in the corner that takes no
        /// touch, so it changes no test's taps.
        final class Trace: UIView {
            override init(frame: CGRect) {
                super.init(frame: CGRect(x: 0, y: 0, width: 1, height: 1))
                isUserInteractionEnabled = false
                isAccessibilityElement = true
                accessibilityIdentifier = "debug.trace"
            }

            @available(*, unavailable)
            required init?(coder: NSCoder) { nil }

            /// The steps and touches noted, oldest first.
            override var accessibilityLabel: String? {
                get { MainActor.assumeIsolated { (["Trace"] + SpeechAudit.trace).joined(separator: "; ") } }
                set {}
            }
        }

        /// The probe's window: only the probe takes a touch.
        final class Overlay: UIWindow {
            override func hitTest(_ point: CGPoint, with event: UIEvent?) -> UIView? {
                let hit = super.hitTest(point, with: event)
                return hit === self ? nil : hit
            }
        }

        final class Probe: UIView {
            var onCue: () -> Void = {}

            override init(frame: CGRect) {
                super.init(frame: frame)
                isAccessibilityElement = true
                accessibilityIdentifier = "debug.speechAudit"
                accessibilityLabel = "Speech audit"
                addGestureRecognizer(UITapGestureRecognizer(target: self, action: #selector(cue)))
            }

            @objc private func cue() { onCue() }

            @available(*, unavailable)
            required init?(coder: NSCoder) { nil }

            /// Computed on every read, so a test gets the screen as it is now.
            override var accessibilityValue: String? {
                get { SpeechAudit.run() }
                set {}
            }

        }

        /// "zxx: 0", or "zxx: N" and the labels, one per line.
        @MainActor static func run() -> String {
            var found: [String] = []
            var seen = Set<ObjectIdentifier>()
            func visit(_ object: NSObject, _ depth: Int) {
                guard depth < 80, seen.insert(ObjectIdentifier(object)).inserted else { return }
                if object.isAccessibilityElement, let label = object.accessibilityAttributedLabel {
                    var zxx = false
                    label.enumerateAttribute(.accessibilitySpeechLanguage, in: NSRange(location: 0, length: label.length)) { value, _, _ in
                        if (value as? String) == "zxx" { zxx = true }
                    }
                    if zxx { found.append(label.string) }
                }
                if let elements = object.accessibilityElements as? [NSObject] {
                    for element in elements { visit(element, depth + 1) }
                }
                if let view = object as? UIView {
                    for subview in view.subviews { visit(subview, depth + 1) }
                }
            }
            for scene in UIApplication.shared.connectedScenes {
                for window in (scene as? UIWindowScene)?.windows ?? [] { visit(window, 0) }
            }
            return (["zxx: \(found.count)"] + found).joined(separator: "\n")
        }
    }
#endif
