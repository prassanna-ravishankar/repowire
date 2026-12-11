import SwiftUI
import UIKit

/// A text view for a value that must read whole at every text size: it wraps,
/// never adds a hyphen, and its placeholder wraps the same way (#1180).
///
/// No hyphen: what you type may be a name, a host, a path or an id, and at the
/// largest sizes iOS hyphenated `session_bindings` as `bind-` / `ings`. A word
/// wider than the line breaks between characters instead. Paragraph-style
/// hyphenation settings don't reach a text view on iOS 26, so the layout
/// manager refuses hyphenated breaks. No language changes, so VoiceOver reads
/// the text as before.
class WrappingTextView: UITextView {
    /// Shown while the text is empty: "Message Orchestrator", not "Mess…".
    let placeholderView = UITextView()

    var placeholder: String {
        get { placeholderView.text }
        set { if placeholderView.text != newValue { placeholderView.text = newValue } }
    }

    // swift-format-ignore: NeverUseImplicitlyUnwrappedOptionals
    // UITextView declares it so; the override must match.
    override var text: String! {
        didSet { showPlaceholder() }
    }

    override var font: UIFont? {
        didSet { placeholderView.font = font }
    }

    override var textContainerInset: UIEdgeInsets {
        didSet { placeholderView.textContainerInset = textContainerInset }
    }

    override init(frame: CGRect, textContainer: NSTextContainer?) {
        super.init(frame: frame, textContainer: textContainer)
        backgroundColor = .clear
        self.textContainer.lineFragmentPadding = 0
        refusesHyphens(self)

        placeholderView.adjustsFontForContentSizeCategory = true
        placeholderView.textColor = .placeholderText
        placeholderView.backgroundColor = .clear
        placeholderView.textContainer.lineFragmentPadding = 0
        placeholderView.isScrollEnabled = false
        placeholderView.isEditable = false
        placeholderView.isSelectable = false
        placeholderView.isUserInteractionEnabled = false
        placeholderView.isAccessibilityElement = false
        refusesHyphens(placeholderView)
        placeholderView.translatesAutoresizingMaskIntoConstraints = false
        addSubview(placeholderView)
        NSLayoutConstraint.activate([
            placeholderView.leadingAnchor.constraint(equalTo: frameLayoutGuide.leadingAnchor),
            placeholderView.trailingAnchor.constraint(equalTo: frameLayoutGuide.trailingAnchor),
            placeholderView.topAnchor.constraint(equalTo: frameLayoutGuide.topAnchor),
        ])
        NotificationCenter.default.addObserver(
            self, selector: #selector(showPlaceholder), name: UITextView.textDidChangeNotification, object: self)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) { nil }

    @objc private func showPlaceholder() {
        placeholderView.isHidden = !text.isEmpty
    }

    /// The height for this width: the text's, or the wrapped placeholder's
    /// while empty; at most `maxLines` lines, past which it scrolls.
    func fittingHeight(width: CGFloat, maxLines: CGFloat = .infinity) -> CGFloat {
        let unbounded = CGSize(width: width, height: .greatestFiniteMagnitude)
        var height = sizeThatFits(unbounded).height
        if text.isEmpty { height = max(height, placeholderView.sizeThatFits(unbounded).height) }
        let lineHeight = font?.lineHeight ?? UIFont.preferredFont(forTextStyle: .body).lineHeight
        return min(height, lineHeight * maxLines + textContainerInset.top + textContainerInset.bottom)
    }
}

/// One value (a URL, a host) in a field that wraps rather than scrolling
/// sideways, so it can be checked whole at every size (#1180). Return ends
/// it: the value never holds a newline.
struct WrappingField: UIViewRepresentable {
    @Binding var text: String
    let placeholder: String
    /// The keyboard and text traits for this value.
    var traits: (UITextView) -> Void = { _ in }
    let onReturn: () -> Void

    func makeUIView(context: Context) -> WrappingTextView {
        let view = WrappingTextView()
        // Monospaced body, as Theme.Typeface.mono(.body), following Dynamic Type.
        view.font = UIFontMetrics(forTextStyle: .body).scaledFont(for: .monospacedSystemFont(ofSize: 17, weight: .regular))
        view.adjustsFontForContentSizeCategory = true
        view.textColor = UIColor(Theme.Palette.foreground)
        view.textContainerInset = .zero
        view.isScrollEnabled = false
        view.returnKeyType = .next
        view.placeholder = placeholder
        view.delegate = context.coordinator
        view.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
        traits(view)
        return view
    }

    func updateUIView(_ view: WrappingTextView, context: Context) {
        context.coordinator.parent = self
        if view.text != text { view.text = text }
        view.placeholder = placeholder
    }

    func sizeThatFits(_ proposal: ProposedViewSize, uiView view: WrappingTextView, context: Context) -> CGSize? {
        let width = proposal.width ?? view.bounds.width
        guard width > 0 else { return nil }
        return CGSize(width: width, height: view.fittingHeight(width: width))
    }

    func makeCoordinator() -> Coordinator { Coordinator(self) }

    final class Coordinator: NSObject, UITextViewDelegate {
        var parent: WrappingField
        init(_ parent: WrappingField) { self.parent = parent }

        func textView(_ textView: UITextView, shouldChangeTextIn range: NSRange, replacementText text: String) -> Bool {
            guard text.contains(where: \.isNewline) else { return true }
            if text == "\n" {
                parent.onReturn()
                return false
            }
            // A pasted value keeps its text, not its line breaks.
            textView.replace(textView.textRange(from: range) ?? UITextRange(), withText: text.filter { !$0.isNewline })
            return false
        }

        func textViewDidChange(_ textView: UITextView) {
            parent.text = textView.text
        }
    }
}

extension UITextView {
    fileprivate func textRange(from range: NSRange) -> UITextRange? {
        guard let start = position(from: beginningOfDocument, offset: range.location),
            let end = position(from: start, offset: range.length)
        else { return nil }
        return textRange(from: start, to: end)
    }
}

/// Refuses hyphenated line breaks at the view's layout manager.
private func refusesHyphens(_ view: UITextView) {
    guard let layout = view.textLayoutManager else { return }
    let refusal = RefusesHyphens(layout.delegate)
    layout.delegate = refusal
    // The layout manager holds its delegate weakly.
    objc_setAssociatedObject(view, &RefusesHyphens.key, refusal, .OBJC_ASSOCIATION_RETAIN_NONATOMIC)
}

/// Sits in front of UIKit's own layout delegate: answers the line-break
/// question and passes everything else through.
nonisolated private final class RefusesHyphens: NSObject, NSTextLayoutManagerDelegate {
    nonisolated(unsafe) static var key: UInt8 = 0
    private nonisolated(unsafe) weak var original: (any NSTextLayoutManagerDelegate)?

    init(_ original: (any NSTextLayoutManagerDelegate)?) { self.original = original }

    func textLayoutManager(
        _ textLayoutManager: NSTextLayoutManager, shouldBreakLineBefore location: any NSTextLocation, hyphenating: Bool
    ) -> Bool {
        if hyphenating { return false }
        return original?.textLayoutManager?(textLayoutManager, shouldBreakLineBefore: location, hyphenating: false) ?? true
    }

    override func responds(to selector: Selector!) -> Bool {
        super.responds(to: selector) || (original?.responds(to: selector) ?? false)
    }

    override func forwardingTarget(for selector: Selector!) -> Any? { original }
}
