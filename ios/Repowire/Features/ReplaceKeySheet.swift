import RepowireKit
import SwiftUI

/// A new relay key for the same relay, after a rotation (`repowire relay
/// rotate-key`) or a leak. It is checked with the relay first, then replaces
/// the old key in the Keychain; the relay, the conversations and push stay.
struct ReplaceKeySheet: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var key = ""
    @State private var replacing = false
    @State private var error: String?
    @FocusState private var focused: Bool

    private var canReplace: Bool { Credentials.isPlausibleKey(key) && !replacing }

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    HStack(spacing: Theme.Space.s) {
                        SecureField("rw_…", text: $key)
                            .textContentType(.password)
                            .textInputAutocapitalization(.never)
                            .autocorrectionDisabled()
                            .focused($focused)
                            .submitLabel(.done)
                            .onSubmit(replace)
                            .accessibilityIdentifier("replaceKey.key")
                        PasteButton(payloadType: String.self) { strings in
                            if let first = strings.first { key = first.trimmingCharacters(in: .whitespacesAndNewlines) }
                        }
                        .labelStyle(.iconOnly)
                        .buttonBorderShape(.roundedRectangle(radius: Theme.Radius.control))
                        .tint(Theme.Palette.accent)
                    }
                } header: {
                    Text("New relay key")
                } footer: {
                    Text(
                        "Copy relay.api_key from ~/.repowire/config.yaml on your computer. "
                            + "This keeps the relay, your conversations and notifications.")
                }
                if let error {
                    Label(error, systemImage: "exclamationmark.circle")
                        .foregroundStyle(Theme.Palette.danger)
                        .accessibilityIdentifier("replaceKey.error")
                }
            }
            .pageBackground()
            .navigationTitle("Replace key")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button(role: .cancel) { dismiss() } }
                ToolbarItem(placement: .confirmationAction) {
                    if replacing {
                        ProgressView()
                    } else {
                        Button("Replace", action: replace)
                            .disabled(!canReplace)
                            .accessibilityIdentifier("replaceKey.replace")
                    }
                }
            }
            .onAppear { focused = true }
        }
    }

    private func replace() {
        guard canReplace else { return }
        replacing = true
        error = nil
        Task {
            defer { replacing = false }
            do {
                try await model.replaceKey(key)
                dismiss()
            } catch MeshError.unauthorized {
                // The general sentence points at Settings, where this is.
                self.error = "The relay didn't accept this key either. Copy it again from your computer."
            } catch {
                self.error = error.localizedDescription
            }
        }
    }
}
