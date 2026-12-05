import SwiftUI
import UIKit
import UniformTypeIdentifiers

/// The composer's text input. A SwiftUI TextField cannot take a pasted image on
/// iOS: its Paste menu only offers text. This wraps UITextView, which Messages
/// builds on, so long-press Paste with a photo on the clipboard attaches it, and
/// dropping an image or a file onto the field does the same.
struct MessageField: UIViewRepresentable {
    @Binding var text: String
    @Binding var focused: Bool
    let placeholder: String
    /// Only the bounded Reply composer supplies a cap. Other callers retain
    /// natural growth up to the existing six-line limit.
    var maximumHeight: CGFloat? = nil
    /// A pasted or dropped image or file, as the composer's attachment.
    let attach: (Data, String, UTType) -> Void

    /// Grows to this many lines, then scrolls.
    private static let maxLines: CGFloat = 6
    private static var textInsets: UIEdgeInsets { UIEdgeInsets(top: Theme.Space.s, left: 0, bottom: Theme.Space.s, right: 0) }
    static var minimumHeight: CGFloat {
        UIFont.preferredFont(forTextStyle: .body).lineHeight + textInsets.top + textInsets.bottom
    }

    func makeUIView(context: Context) -> PastingTextView {
        let view = PastingTextView()
        view.delegate = context.coordinator
        view.font = .preferredFont(forTextStyle: .body)
        view.adjustsFontForContentSizeCategory = true
        view.backgroundColor = .clear
        view.textContainerInset = Self.textInsets
        view.textContainer.lineFragmentPadding = 0
        // Always scrollable: it grows to its cap while the text fits, then
        // scrolls inside. Switching scrolling on only past the cap lagged a
        // frame and never followed the caret, so the line being typed sat
        // below the field at the keyboard's edge, out of reach (Prass, build 17).
        view.isScrollEnabled = true
        view.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
        view.accessibilityIdentifier = "composer.text"
        view.attach = attach
        view.placeholderLabel.text = placeholder
        return view
    }

    func updateUIView(_ view: PastingTextView, context: Context) {
        // The delegate writes focus back through the current binding, not the
        // one the field was made with.
        context.coordinator.parent = self
        if view.text != text { view.text = text }
        view.placeholderLabel.text = placeholder
        view.placeholderLabel.isHidden = !text.isEmpty
        view.accessibilityLabel = placeholder
        view.attach = attach
        if !focused, view.isFirstResponder { view.resignFirstResponder() }
        // Asked to write (the reply sheet, Reply on an ask): bring the keyboard
        // up, now or once the field is on screen. The request is dropped when
        // editing ends meanwhile, so a tap that put the keyboard away is not
        // undone by a redraw that still saw the old focus (#755).
        view.wantsFocus = focused && !view.isFirstResponder
        if view.wantsFocus, view.window != nil { view.focusSoon(while: { context.coordinator.parent.focused }) }
    }

    func sizeThatFits(_ proposal: ProposedViewSize, uiView view: PastingTextView, context: Context) -> CGSize? {
        let width = proposal.width ?? view.bounds.width
        guard width > 0 else { return nil }
        let fitting = view.sizeThatFits(CGSize(width: width, height: .greatestFiniteMagnitude)).height
        let lineHeight = view.font?.lineHeight ?? UIFont.preferredFont(forTextStyle: .body).lineHeight
        let cap = lineHeight * Self.maxLines + view.textContainerInset.top + view.textContainerInset.bottom
        let natural = min(fitting, cap)
        guard let maximumHeight, maximumHeight.isFinite, maximumHeight > 0 else {
            return CGSize(width: width, height: natural)
        }
        let minimum = lineHeight + view.textContainerInset.top + view.textContainerInset.bottom
        // A usable line is never crushed. An exceptionally small canvas uses
        // the composer's whole-content scrolling fallback instead.
        return CGSize(width: width, height: min(natural, max(minimum, maximumHeight)))
    }

    func makeCoordinator() -> Coordinator { Coordinator(self) }

    final class Coordinator: NSObject, UITextViewDelegate {
        var parent: MessageField
        init(_ parent: MessageField) { self.parent = parent }

        func textViewDidChange(_ textView: UITextView) {
            parent.text = textView.text
            (textView as? PastingTextView)?.placeholderLabel.isHidden = !textView.text.isEmpty
            // Once SwiftUI has sized the field for the new text, keep the
            // caret's line in view.
            DispatchQueue.main.async { textView.scrollRangeToVisible(textView.selectedRange) }
        }

        func textViewDidBeginEditing(_ textView: UITextView) {
            (textView as? PastingTextView)?.wantsFocus = false
            if !parent.focused { parent.focused = true }
        }

        func textViewDidEndEditing(_ textView: UITextView) {
            (textView as? PastingTextView)?.wantsFocus = false
            if parent.focused { parent.focused = false }
        }
    }
}

/// UITextView that pastes and accepts drops of images and files as attachments.
final class PastingTextView: UITextView, UITextDropDelegate {
    var attach: ((Data, String, UTType) -> Void)?
    let placeholderLabel = UILabel()
    var wantsFocus = false

    override func didMoveToWindow() {
        super.didMoveToWindow()
        if wantsFocus, window != nil { focusSoon(while: { true }) }
    }

    /// Takes the keyboard on the next turn of the run loop, if the request
    /// still stands then: nothing ended editing and the composer still asks.
    func focusSoon(while stillWanted: @escaping () -> Bool) {
        DispatchQueue.main.async { [weak self] in
            guard let self, self.wantsFocus, self.window != nil, !self.isFirstResponder, stillWanted() else { return }
            self.becomeFirstResponder()
        }
    }

    override init(frame: CGRect, textContainer: NSTextContainer?) {
        super.init(frame: frame, textContainer: textContainer)
        placeholderLabel.font = .preferredFont(forTextStyle: .body)
        placeholderLabel.adjustsFontForContentSizeCategory = true
        placeholderLabel.textColor = .placeholderText
        placeholderLabel.isAccessibilityElement = false
        placeholderLabel.translatesAutoresizingMaskIntoConstraints = false
        addSubview(placeholderLabel)
        NSLayoutConstraint.activate([
            placeholderLabel.leadingAnchor.constraint(equalTo: leadingAnchor),
            placeholderLabel.topAnchor.constraint(equalTo: topAnchor, constant: Theme.Space.s),
            placeholderLabel.widthAnchor.constraint(lessThanOrEqualTo: widthAnchor),
        ])
        textDropDelegate = self
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) { nil }

    override func canPerformAction(_ action: Selector, withSender sender: Any?) -> Bool {
        if action == #selector(paste(_:)), UIPasteboard.general.hasImages { return true }
        return super.canPerformAction(action, withSender: sender)
    }

    override func paste(_ sender: Any?) {
        let board = UIPasteboard.general
        // Text wins when the clipboard holds both, as Messages does with a copied link and preview.
        guard !board.hasStrings, let images = board.images, !images.isEmpty else {
            super.paste(sender)
            return
        }
        // Every image on the clipboard, as when several are copied in Photos.
        for (index, image) in images.enumerated() {
            if let jpeg = image.jpegData(compressionQuality: 0.9) { attach?(jpeg, "pasted-\(index + 1).jpg", .jpeg) }
        }
    }

    // MARK: Drops

    func textDroppableView(_ view: UIView & UITextDroppable, proposalForDrop drop: UITextDropRequest) -> UITextDropProposal {
        let proposal = UITextDropProposal(operation: .copy)
        // Files and images become an attachment, performed here; text drops as text.
        if drop.dropSession.items.map(\.itemProvider).contains(where: Self.isAttachment) { proposal.dropPerformer = .delegate }
        return proposal
    }

    func textDroppableView(_ view: UIView & UITextDroppable, willPerformDrop drop: UITextDropRequest) {
        for provider in drop.dropSession.items.map(\.itemProvider) where Self.isAttachment(provider) {
            load(provider)
        }
    }

    private static func isAttachment(_ provider: NSItemProvider) -> Bool {
        !provider.hasItemConformingToTypeIdentifier(UTType.plainText.identifier)
            && (provider.hasItemConformingToTypeIdentifier(UTType.image.identifier)
                || provider.hasItemConformingToTypeIdentifier(UTType.data.identifier))
    }

    private func load(_ provider: NSItemProvider) {
        let type = provider.registeredContentTypes.first { $0.conforms(to: .image) } ?? provider.registeredContentTypes.first ?? .data
        let name = provider.suggestedName.map { $0 + (type.preferredFilenameExtension.map { ".\($0)" } ?? "") } ?? "dropped"
        _ = provider.loadDataRepresentation(for: type) { [weak self] data, _ in
            guard let data else { return }
            DispatchQueue.main.async { self?.attach?(data, name, type) }
        }
    }
}
