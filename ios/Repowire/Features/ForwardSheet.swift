import RepowireKit
import SwiftUI

/// An item to forward: its id on the daemon (inb- or msg-), its text, and who
/// wrote it.
nonisolated struct ForwardTarget: Identifiable, Hashable {
    var itemId: String
    var text: String
    var from: String?
    var id: String { itemId }

    /// What the daemon can forward: an inbox item or a peer message. A turn
    /// has no such id.
    static func make(itemId: String?, text: String, from: String? = nil) -> ForwardTarget? {
        guard let itemId, itemId.hasPrefix("inb-") || itemId.hasPrefix("msg-") else { return nil }
        return ForwardTarget(itemId: itemId, text: text, from: from)
    }
}

/// Forward, as in email (daemon #753, the web's Forward): pick an agent and
/// add a note. An open ask you hold is handed on, and you get a copy of its
/// answer; anything else goes on as a new message that quotes it.
struct ForwardSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    let target: ForwardTarget
    @State private var to: String?
    @State private var note = ""
    @State private var sending = false
    @State private var outcome: String?
    @State private var error: String?
    /// One key per sheet, so a retry after a dropped connection forwards once.
    @State private var key = UUID().uuidString

    private var agents: [Peer] { model.listedPeers }

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    Text(markdown: target.text)
                        .font(.callout)
                        .foregroundStyle(Theme.Palette.muted)
                        .lineLimit(6)
                        .accessibilityIdentifier("forward.original")
                } header: {
                    Text(target.from.map { "From \($0)" } ?? "Message")
                }
                if let outcome {
                    Section {
                        Label(outcome, systemImage: "checkmark.circle")
                            .foregroundStyle(Theme.Palette.foreground)
                            .accessibilityIdentifier("forward.outcome")
                    }
                } else {
                    Section("To") {
                        Picker("Forward to", selection: $to) {
                            ForEach(agents) { peer in
                                // No address: not a target; say why, as the web does.
                                if model.address(peer) == nil {
                                    Text(MeshError.unaddressable(model.handle(peer)).errorDescription ?? model.name(peer))
                                        .tag(Optional(peer.peerId))
                                        .selectionDisabled()
                                } else {
                                    Text(model.name(peer)).tag(Optional(peer.peerId))
                                }
                            }
                        }
                        .accessibilityIdentifier("forward.to")
                    }
                    Section("Note") {
                        TextField("Add a note (optional)", text: $note, axis: .vertical)
                            .lineLimit(1...6)
                            .accessibilityIdentifier("forward.note")
                    }
                    if let error {
                        Section {
                            Text(error).foregroundStyle(Theme.Palette.danger).font(.footnote)
                        }
                    }
                }
            }
            .navigationTitle("Forward")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                if outcome == nil {
                    ToolbarItem(placement: .cancellationAction) { Button("Cancel") { dismiss() } }
                    ToolbarItem(placement: .confirmationAction) {
                        Button(sending ? "Forwarding…" : "Forward") { Task { await forward() } }
                            .disabled(to == nil || sending)
                            .accessibilityIdentifier("forward.send")
                    }
                } else {
                    ToolbarItem(placement: .confirmationAction) { Button("Done") { dismiss() } }
                }
            }
            .sensoryFeedback(.success, trigger: outcome) { _, new in new != nil }
        }
        .onAppear {
            if to == nil { to = model.orchestrator?.peerId ?? agents.first { model.address($0) != nil }?.peerId }
        }
        .accessibilityIdentifier("forward.sheet")
    }

    private func forward() async {
        guard let to else { return }
        sending = true
        defer { sending = false }
        do {
            let sent = try await model.forward(target.itemId, to: to, note: note, key: key)
            let name = model.peer(id: to).map(model.handle) ?? "@\(to)"
            // The web's three, word for word.
            outcome =
                if sent.keptAsk != nil {
                    "Copy sent to \(name); still yours to answer"
                } else if sent.forwarded == "delegated" {
                    "Handed to \(name); you'll get a copy of the answer"
                } else {
                    "Forwarded to \(name)"
                }
            error = nil
        } catch {
            // The daemon's own reason, as given (as the web shows it).
            self.error = (error as? MeshError)?.said ?? (error as? LocalizedError)?.errorDescription ?? error.localizedDescription
        }
    }
}
