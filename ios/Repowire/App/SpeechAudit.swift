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
        /// The last steps noted, each with the seconds since the first.
        @MainActor private static var trace: [String] = []
        @MainActor private static var first: TimeInterval?

        /// Notes a step of a tap ("About tapped", "About shown").
        @MainActor static func note(_ step: String) {
            guard enabled else { return }
            let now = ProcessInfo.processInfo.systemUptime
            let seconds = now - (first ?? now)
            if first == nil { first = now }
            trace = Array((trace + [String(format: "%@ at %.2f s", step, seconds)]).suffix(20))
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
            private(set) var overlay: Overlay?

            override func didMoveToWindow() {
                super.didMoveToWindow()
                guard overlay == nil, let scene = window?.windowScene else { return }
                let overlay = Overlay(windowScene: scene)
                overlay.windowLevel = .normal + 1
                overlay.addSubview(probe)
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

            /// The trace of taps, oldest first.
            override var accessibilityLabel: String? {
                get { MainActor.assumeIsolated { (["Speech audit"] + SpeechAudit.trace).joined(separator: "; ") } }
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
