import RepowireKit
import SwiftUI
import Vision
import VisionKit

/// Pairs this phone with a one-time code from the computer (#1143): scan its
/// QR or type its code, approve on the computer, and the key minted for this
/// phone goes through the same check and Keychain as a pasted one. The claim
/// secret lives only in this sheet's memory.
struct PairingSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    /// The relay a typed code goes to; a scanned code names its own.
    let relay: URL?

    nonisolated enum Step: Equatable {
        case entering
        case claiming
        case waiting(code: String)
        case connecting
    }

    @State private var step = Step.entering
    @State private var typed = ""
    @State private var error: String?
    @State private var task: Task<Void, Never>?
    @FocusState private var focused: Bool

    private var scanner: Bool { DataScannerViewController.isSupported && DataScannerViewController.isAvailable }

    var body: some View {
        NavigationStack {
            Form {
                switch step {
                case .entering: entering
                case .claiming, .connecting:
                    HStack(spacing: Theme.Space.s) {
                        ProgressView()
                        Text(step == .claiming ? "Checking the code" : "Connecting")
                    }
                case .waiting(let code): waiting(code)
                }
                if let error {
                    Label(error, systemImage: "exclamationmark.circle")
                        .foregroundStyle(Theme.Palette.danger)
                        .accessibilityElement(children: .combine)
                        .accessibilityIdentifier("pair.error")
                }
            }
            .pageBackground()
            .navigationTitle("Pair with your computer")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button(role: .cancel) {
                        task?.cancel()
                        dismiss()
                    }
                    .accessibilityIdentifier("pair.cancel")
                }
            }
            .animation(Theme.Motion.standard, value: step)
        }
        .onDisappear { task?.cancel() }
    }

    @ViewBuilder private var entering: some View {
        if scanner {
            Section {
                CodeScanner { pair($0) }
                    .frame(height: Theme.Size.scanner)
                    .clipShape(.rect(cornerRadius: Theme.Radius.control))
                    .listRowInsets(EdgeInsets())
                    .accessibilityLabel("Camera, pointed at the pairing code")
            } footer: {
                Text("Point the camera at the code on your computer.")
            }
        }
        Section {
            HStack(spacing: Theme.Space.s) {
                TextField("XXXXX-XXXXX", text: $typed)
                    .font(Theme.Typeface.mono(.body))
                    .textInputAutocapitalization(.characters)
                    .autocorrectionDisabled()
                    .focused($focused)
                    .submitLabel(.go)
                    .onSubmit { pair(typed) }
                    .accessibilityIdentifier("pair.code")
                Button("Pair") { pair(typed) }
                    .disabled(PairingCode(typed) == nil)
                    .accessibilityIdentifier("pair.submit")
            }
        } header: {
            Text(scanner ? "Or type the code" : "Code")
        } footer: {
            Text(
                "Run `repowire advanced relay pair` on the computer running your agents. It shows a code, then asks you to approve this phone."
            )
            .textSelection(.enabled)
        }
    }

    private func waiting(_ code: String) -> some View {
        Section {
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                HStack(spacing: Theme.Space.s) {
                    ProgressView()
                    Text("Approve on your computer").font(.headline)
                }
                Text("It asks about \(DeviceName.current), with code \(code).")
                    .font(.subheadline)
                    .foregroundStyle(Theme.Palette.muted)
            }
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("pair.waiting")
        }
    }

    /// Claims the code, waits for approval, then connects with the key.
    private func pair(_ raw: String) {
        guard step == .entering else { return }
        guard let code = PairingCode(raw) else {
            error = "That isn't a Repowire pairing code."
            return
        }
        guard let relay = code.relay ?? relay else {
            error = "Check the relay address, then type the code again."
            return
        }
        error = nil
        focused = false
        step = .claiming
        let pairing = model.pairing
        task = Task {
            do {
                let claim = try await pairing.claim(code, relay: relay, deviceName: DeviceName.current)
                step = .waiting(code: code.display)
                while true {
                    if case .collected(let key, let keyId) = try await pairing.collect(claim) {
                        step = .connecting
                        try await model.connect(relay: relay, key: key, keyId: keyId)
                        dismiss()
                        return
                    }
                    try Task.checkCancellation()
                }
            } catch is CancellationError {
            } catch {
                self.error = error.localizedDescription
                step = .entering
            }
        }
    }
}

/// The camera, reading one QR code (VisionKit's data scanner).
private struct CodeScanner: UIViewControllerRepresentable {
    let found: (String) -> Void

    func makeUIViewController(context: Context) -> DataScannerViewController {
        let scanner = DataScannerViewController(
            recognizedDataTypes: [.barcode(symbologies: [.qr])], qualityLevel: .balanced, recognizesMultipleItems: false,
            isHighFrameRateTrackingEnabled: false, isHighlightingEnabled: true)
        scanner.delegate = context.coordinator
        return scanner
    }

    func updateUIViewController(_ scanner: DataScannerViewController, context: Context) {
        context.coordinator.found = found
        if !scanner.isScanning { try? scanner.startScanning() }
    }

    static func dismantleUIViewController(_ scanner: DataScannerViewController, coordinator: Coordinator) {
        scanner.stopScanning()
    }

    func makeCoordinator() -> Coordinator { Coordinator(found: found) }

    final class Coordinator: NSObject, DataScannerViewControllerDelegate {
        var found: (String) -> Void

        init(found: @escaping (String) -> Void) {
            self.found = found
        }

        func dataScanner(_ dataScanner: DataScannerViewController, didAdd addedItems: [RecognizedItem], allItems: [RecognizedItem]) {
            for item in addedItems {
                if case .barcode(let barcode) = item, let text = barcode.payloadStringValue {
                    found(text)
                    return
                }
            }
        }
    }
}
