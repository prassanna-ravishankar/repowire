#if DEBUG
    import SwiftUI
    import UIKit

    /// UI tests only (`-speechAudit`): an element whose value, read, walks
    /// every window's accessibility elements and lists each label VoiceOver
    /// would speak with the "zxx" language (#1180). SwiftUI stamps a Text's
    /// typesetting language onto its label, so `typesettingLanguage(zxx)`, set
    /// to stop hyphens, also makes VoiceOver treat the words as no language.
    /// A test asserts the value is "zxx: 0".
    struct SpeechAudit: UIViewRepresentable {
        static let enabled = ProcessInfo.processInfo.arguments.contains("-speechAudit")

        func makeUIView(context: Context) -> Probe { Probe() }
        func updateUIView(_ view: Probe, context: Context) {}

        final class Probe: UIView {
            override init(frame: CGRect) {
                super.init(frame: frame)
                isUserInteractionEnabled = false
                isAccessibilityElement = true
                accessibilityLabel = "Speech audit"
                accessibilityIdentifier = "debug.speechAudit"
            }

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
