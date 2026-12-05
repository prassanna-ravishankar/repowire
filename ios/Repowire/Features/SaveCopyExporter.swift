import RepowireKit
import SwiftUI
import UIKit

/// Export delegate acceptance and actual UIKit teardown are separate events.
/// Destination URLs belong to the OS and are deliberately neither retained nor read.
struct SaveCopyExporter: UIViewControllerRepresentable {
    enum Event {
        case rejectedBeforeHandoff
        case outcome(SaveCopyLifecycle.Outcome)
        case dismissed
    }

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
        private var dismissalRequested = false
        private var outcomeReported = false
        private var dismissalReported = false

        init(fileURL: URL, willHandoff: @escaping () -> Bool, event: @escaping (Event) -> Void) {
            self.fileURL = fileURL
            self.willHandoff = willHandoff
            self.event = event
            super.init(nibName: nil, bundle: nil)
        }

        @available(*, unavailable)
        required init?(coder: NSCoder) { fatalError("init(coder:) is unavailable") }

        override func viewDidAppear(_ animated: Bool) {
            super.viewDidAppear(animated)
            guard !started, !dismissalRequested else { return }
            started = true
            // Recheck current source/account immediately before the URL reaches UIKit.
            guard willHandoff() else {
                event(.rejectedBeforeHandoff)
                return
            }
            let picker = Picker(forExporting: [fileURL], asCopy: true)
            self.picker = picker
            picker.delegate = self
            picker.disappeared = { [weak self] in self?.reportActualDismissalIfGone() }
            present(picker, animated: true) { [weak self, weak picker] in
                picker?.presentationController?.delegate = self
                if self?.dismissalRequested == true { self?.dismissPicker() }
            }
            picker.presentationController?.delegate = self
        }

        override func viewDidDisappear(_ animated: Bool) {
            super.viewDidDisappear(animated)
            if isBeingDismissed || navigationController?.isBeingDismissed == true { withdraw() }
        }

        func withdraw() {
            guard !dismissalReported else { return }
            dismissalRequested = true
            guard picker != nil else {
                // No URL was handed to an exporter. The consumer can release
                // after its preparation task has joined without a dismissal event.
                if !started {
                    started = true
                    event(.rejectedBeforeHandoff)
                }
                return
            }
            reportOutcome(.cancelled)
            dismissPicker()
        }

        func documentPicker(_ controller: UIDocumentPickerViewController, didPickDocumentsAt _: [URL]) {
            guard controller === picker else { return }
            // Accepted by the OS exporter, not proof of cloud synchronization.
            reportOutcome(.saved)
            dismissalRequested = true
            dismissPicker()
        }

        func documentPickerWasCancelled(_ controller: UIDocumentPickerViewController) {
            guard controller === picker else { return }
            reportOutcome(.cancelled)
            dismissalRequested = true
            dismissPicker()
        }

        func presentationControllerDidDismiss(_ presentationController: UIPresentationController) {
            guard presentationController.presentedViewController === picker else { return }
            dismissalRequested = true
            reportOutcome(.cancelled)
            reportActualDismissalIfGone()
        }

        private func reportOutcome(_ outcome: SaveCopyLifecycle.Outcome) {
            guard !outcomeReported else { return }
            outcomeReported = true
            event(.outcome(outcome))
        }

        private func dismissPicker() {
            guard let picker else { return }
            // Retain this host through the actual dismissal completion even if
            // SwiftUI dismantles its representable while the OS is closing.
            picker.dismiss(animated: true) { self.reportActualDismissalIfGone() }
            reportActualDismissalIfGone()
        }

        private func reportActualDismissalIfGone() {
            guard dismissalRequested, !dismissalReported, let picker,
                picker.presentingViewController == nil, picker.viewIfLoaded?.window == nil
            else { return }
            dismissalReported = true
            picker.disappeared = nil
            self.picker = nil
            event(.dismissed)
        }
    }

    @MainActor
    private final class Picker: UIDocumentPickerViewController {
        var disappeared: (() -> Void)?
        override func viewDidDisappear(_ animated: Bool) {
            super.viewDidDisappear(animated)
            disappeared?()
        }
    }
}
