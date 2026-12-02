import SwiftUI
import UIKit

/// A tap outside the field you are typing in puts the keyboard away, on every
/// screen: the Inbox's reply field, a conversation's composer, the Reply sheet
/// (Prass, build 20). Taps in the field's own row (its Send and + buttons) and
/// on other text inputs are left alone, so sending keeps the keyboard up; the
/// tap still reaches whatever was tapped. Lists also let a drag pull it down
/// (`scrollDismissesKeyboard(.interactively)` on each).
struct KeyboardDismissal: UIViewRepresentable {
    func makeUIView(context: Context) -> Installer { Installer() }
    func updateUIView(_ view: Installer, context: Context) {}

    final class Installer: UIView, UIGestureRecognizerDelegate {
        private weak var installedOn: UIWindow?

        override func didMoveToWindow() {
            super.didMoveToWindow()
            guard let window, installedOn !== window else { return }
            let tap = UITapGestureRecognizer(target: self, action: #selector(tapped(_:)))
            tap.cancelsTouchesInView = false
            tap.delaysTouchesEnded = false
            tap.delegate = self
            window.addGestureRecognizer(tap)
            installedOn = window
        }

        @objc private func tapped(_ tap: UITapGestureRecognizer) {
            tap.view?.endEditing(true)
        }

        func gestureRecognizer(_ recognizer: UIGestureRecognizer, shouldReceive touch: UITouch) -> Bool {
            guard let window, let field = UIResponder.currentInput, field.window === window else { return false }
            if let view = touch.view, view is UITextView || view is UITextField || view.isDescendant(of: field) { return false }
            // The field's own row, the full width: its Send and attach buttons.
            let row = field.convert(field.bounds, to: window).insetBy(dx: -window.bounds.width, dy: -12)
            return !row.contains(touch.location(in: window))
        }

        func gestureRecognizer(_: UIGestureRecognizer, shouldRecognizeSimultaneouslyWith _: UIGestureRecognizer) -> Bool {
            true
        }
    }
}

extension UIResponder {
    private static weak var found: UIResponder?

    /// The text input that has the keyboard, if any.
    static var currentInput: UIView? {
        found = nil
        UIApplication.shared.sendAction(#selector(captureFirstResponder), to: nil, from: nil, for: nil)
        guard let view = found as? UIView, view is UITextView || view is UITextField else { return nil }
        return view
    }

    @objc private func captureFirstResponder() {
        UIResponder.found = self
    }
}
