import RepowireKit
import SwiftUI
import UIKit

/// Export delegate acceptance and actual UIKit teardown are separate events.
/// Destination URLs belong to the OS and are deliberately neither retained nor read.
struct SaveCopyExporter: UIViewControllerRepresentable {
    typealias Event = SaveCopyExportEvent

    let fileURL: URL
    let withdrawing: Bool
    let willHandoff: () -> Bool
    let event: (Event) -> Void

    func makeUIViewController(context: Context) -> Host {
        Host(fileURL: fileURL, willHandoff: willHandoff, event: event)
    }

    func updateUIViewController(_ host: Host, context: Context) {
        host.willHandoff = willHandoff
        host.event = event
        if withdrawing { host.withdraw() }
    }

    static func dismantleUIViewController(_ host: Host, coordinator: Void) {
        // A request to tear down is not evidence that the picker is gone.
        host.withdraw()
    }

    @MainActor
    final class Host: UIViewController, UIDocumentPickerDelegate, UIAdaptivePresentationControllerDelegate {
        private let fileURL: URL
        var willHandoff: () -> Bool
        var event: (Event) -> Void
        private var picker: Picker?
        private var started = false
        private var presentation = SaveCopyPresentation()
        private var outcomeReported = false
        private let statusLabel = UILabel()

        init(fileURL: URL, willHandoff: @escaping () -> Bool, event: @escaping (Event) -> Void) {
            self.fileURL = fileURL
            self.willHandoff = willHandoff
            self.event = event
            super.init(nibName: nil, bundle: nil)
        }

        @available(*, unavailable)
        required init?(coder: NSCoder) { fatalError("init(coder:) is unavailable") }

        override func loadView() {
            let root = UIView()
            root.backgroundColor = .systemBackground
            statusLabel.text = "Opening system export…"
            statusLabel.font = .preferredFont(forTextStyle: .body)
            statusLabel.adjustsFontForContentSizeCategory = true
            statusLabel.numberOfLines = 0
            let cancel = UIButton(type: .system)
            cancel.setTitle("Cancel save", for: .normal)
            cancel.titleLabel?.font = .preferredFont(forTextStyle: .body)
            cancel.titleLabel?.adjustsFontForContentSizeCategory = true
            cancel.addAction(UIAction { [weak self] _ in self?.withdraw() }, for: .touchUpInside)
            let stack = UIStackView(arrangedSubviews: [statusLabel, cancel])
            stack.axis = .vertical
            stack.spacing = 16
            stack.translatesAutoresizingMaskIntoConstraints = false
            root.addSubview(stack)
            NSLayoutConstraint.activate([
                stack.leadingAnchor.constraint(equalTo: root.safeAreaLayoutGuide.leadingAnchor, constant: 24),
                stack.trailingAnchor.constraint(equalTo: root.safeAreaLayoutGuide.trailingAnchor, constant: -24),
                stack.centerYAnchor.constraint(equalTo: root.safeAreaLayoutGuide.centerYAnchor),
            ])
            view = root
        }

        override func viewDidAppear(_ animated: Bool) {
            super.viewDidAppear(animated)
            guard !started, !presentation.dismissalRequested else { return }
            started = true
            // Recheck current source/account immediately before the URL reaches UIKit.
            guard willHandoff() else {
                emit(.rejectedBeforeHandoff)
                return
            }
            let picker = Picker(forExporting: [fileURL], asCopy: true)
            self.picker = picker
            picker.delegate = self
            picker.attachmentChanged = { [weak self, weak picker] in
                guard let self, let picker else { return }
                if picker.viewIfLoaded?.window != nil { self.presentation.observeAttachment() }
                self.dismissPicker()
                self.reportActualDismissalIfGone()
            }
            present(picker, animated: true) { [weak self, weak picker] in
                picker?.presentationController?.delegate = self
                if picker?.viewIfLoaded?.window != nil { self?.presentation.observeAttachment() }
                self?.dismissPicker()
                self?.reportActualDismissalIfGone()
            }
            picker.presentationController?.delegate = self
        }

        override func viewDidDisappear(_ animated: Bool) {
            super.viewDidDisappear(animated)
            if isBeingDismissed || navigationController?.isBeingDismissed == true { withdraw() }
        }

        func withdraw() {
            guard presentation.requestDismissal() else { return }
            statusLabel.text = "Waiting for the system exporter to close. The temporary copy remains protected."
            guard picker != nil else {
                // No URL was handed to an exporter. The consumer can release
                // after its preparation task has joined without a dismissal event.
                if !started {
                    started = true
                    emit(.rejectedBeforeHandoff)
                }
                return
            }
            reportOutcome(.cancelled)
            dismissPicker()
        }

        func documentPicker(_ controller: UIDocumentPickerViewController, didPickDocumentsAt _: [URL]) {
            guard controller === picker else { return }
            // Accepted by the OS exporter, not proof of cloud synchronization.
            presentation.observeAttachment()
            reportOutcome(.saved)
            presentation.requestDismissal()
            dismissPicker()
        }

        func documentPickerWasCancelled(_ controller: UIDocumentPickerViewController) {
            guard controller === picker else { return }
            presentation.observeAttachment()
            reportOutcome(.cancelled)
            presentation.requestDismissal()
            dismissPicker()
        }

        func presentationControllerDidDismiss(_ presentationController: UIPresentationController) {
            guard presentationController.presentedViewController === picker else { return }
            // UIKit's actual dismissal delegate is historical presentation evidence.
            presentation.observeAttachment()
            presentation.requestDismissal()
            reportOutcome(.cancelled)
            reportActualDismissalIfGone()
        }

        private func emit(_ value: Event) {
            let callback = event
            // Never publish observable consumer state from representable update/
            // teardown. The callback must fence its captured immutable request.
            Task { @MainActor in
                await Task.yield()
                callback(value)
            }
        }

        private func reportOutcome(_ outcome: SaveCopyLifecycle.Outcome) {
            guard !outcomeReported else { return }
            outcomeReported = true
            emit(.outcome(outcome))
        }

        private func dismissPicker() {
            guard let picker, presentation.beginDismissal() else { return }
            // Retain this host through the actual dismissal completion even if
            // SwiftUI dismantles its representable while the OS is closing.
            picker.dismiss(animated: true) { self.reportActualDismissalIfGone() }
            reportActualDismissalIfGone()
        }

        private func reportActualDismissalIfGone() {
            guard let picker,
                presentation.reportIfGone(
                    hasPresenter: picker.presentingViewController != nil, hasWindow: picker.viewIfLoaded?.window != nil)
            else { return }
            picker.attachmentChanged = nil
            self.picker = nil
            emit(.dismissed)
        }
    }

    @MainActor
    private final class Picker: UIDocumentPickerViewController {
        var attachmentChanged: (() -> Void)?
        override func viewDidAppear(_ animated: Bool) {
            super.viewDidAppear(animated)
            attachmentChanged?()
        }
        override func viewWillDisappear(_ animated: Bool) {
            super.viewWillDisappear(animated)
            attachmentChanged?()
        }
        override func viewDidDisappear(_ animated: Bool) {
            super.viewDidDisappear(animated)
            attachmentChanged?()
        }
    }
}
