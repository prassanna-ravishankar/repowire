import RepowireKit
import SwiftUI

/// View-owned, ephemeral recall. Nothing here changes the live thread, drafts,
/// read marks or session execution. Search happens only on explicit submission.
struct PeerRecallView: View {
    @Environment(AppModel.self) private var model
    let peer: Peer
    let machine: RecallMachine
    let machineLabel: String
    @State private var scopeChanged = false
    @State private var started = false
    @State private var query = ""
    @State private var submitted: String?
    @State private var recent: PeerRecallPage?
    @State private var page: PeerRecallPage?
    @State private var binding: RecallBinding?
    @State private var loading = false
    @State private var failure: String?
    @State private var selected: RecallItem?
    @State private var request = UUID()
    @State private var work: Task<Void, Never>?

    var body: some View {
        List {
            Section {
                Text(model.name(peer)).font(.headline)
                Text(machineLabel).foregroundStyle(Theme.Palette.muted)
                if let binding {
                    Text("Session: \(binding.runtime)").font(.caption).textSelection(.enabled)
                    Text("Search covers this active binding snapshot, not every saved session.").font(.footnote)
                } else {
                    if let status = page?.bindingStatus { Text("Binding snapshot: \(status)").font(.caption) }
                    Text("Current session is unconfirmed; items retain their own session references.").font(.footnote)
                }
                Text("Search this agent's available history. Up to 20 matches.")
                    .font(.footnote).foregroundStyle(Theme.Palette.muted)
            }
            if loading { ProgressView("Loading history…").accessibilityIdentifier("recall.loading") }
            if let failure {
                Section {
                    Text(failure).accessibilityIdentifier("recall.error")
                    Button("Retry") { begin(query: submitted) }.disabled(loading || scopeChanged)
                }
            }
            if let page {
                if let note = page.availabilityNote {
                    Section("Availability") { Text(note).accessibilityIdentifier("recall.availability") }
                }
                if let submitted {
                    Section("Matches for “\(submitted)”") {
                        if page.results?.isEmpty != false {
                            Text(
                                page.availabilityNote == nil
                                    ? "No matches in this agent's available history." : "No matches in the available data."
                            )
                            .accessibilityIdentifier("recall.empty")
                        }
                        ForEach(page.results ?? []) { result in resultRow(result) }
                    }
                } else {
                    Section("Recent history · up to 100 items") {
                        if page.items?.isEmpty != false { Text("No recent items in the available data.") }
                        ForEach(page.items ?? []) { item in
                            Button {
                                selected = item
                            } label: {
                                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                                    reference(item)
                                    Text(item.text).lineLimit(3).foregroundStyle(Theme.Palette.foreground)
                                }
                            }
                            .accessibilityIdentifier("recall.item.\(item.id)")
                        }
                    }
                }
            }
        }
        .navigationTitle("Search history")
        .navigationBarTitleDisplayMode(.inline)
        .searchable(text: $query, prompt: "Search this agent")
        .onSubmit(of: .search) {
            let text = query.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !text.isEmpty, !loading, !scopeChanged else { return }
            begin(query: text)
        }
        .navigationDestination(item: $selected) { item in
            RecallItemView(item: item, peerName: model.name(peer), machineLabel: machineLabel, context: recent?.capturedContext(for: item))
        }
        .task {
            guard !started else { return }
            started = true
            begin(query: nil)
        }
        .onChange(of: model.connectionGeneration) { invalidateScope() }
        .onChange(of: peer.peerId) { invalidateScope() }
        .onChange(of: machine) { invalidateScope() }
        .onDisappear {
            // A pushed result retains this view's value state; cancel only any
            // outstanding read and invalidate its publication token.
            work?.cancel()
            request = UUID()
            loading = false
        }
    }

    private func resultRow(_ result: RecallMatch) -> some View {
        Button {
            selected = result.item
        } label: {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                reference(result.item)
                Text(result.match.snippet).foregroundStyle(Theme.Palette.foreground)
            }
        }
        .accessibilityIdentifier("recall.result." + result.id)
    }

    private func reference(_ item: RecallItem) -> some View {
        HStack {
            Text(item.role ?? "Unknown role").font(.caption)
            if let date = item.date {
                Text(date, style: .date).font(.caption)
            }
        }
        .foregroundStyle(Theme.Palette.muted)
    }

    private func invalidateScope() {
        scopeChanged = true
        work?.cancel()
        request = UUID()
        page = nil
        recent = nil
        binding = nil
        selected = nil
        query = ""
        submitted = nil
        loading = false
        failure = RecallFailure.scopeChanged.errorDescription
    }

    private func begin(query text: String?) {
        work?.cancel()
        let token = UUID()
        request = token
        submitted = text
        page = nil
        failure = nil
        loading = true
        let expected = binding
        work = Task {
            do {
                let response = try await model.recall(for: peer, machine: machine, query: text, binding: expected)
                guard !Task.isCancelled, request == token else { return }
                if text == nil {
                    recent = response
                    binding = response.confirmedBinding
                }
                page = response
            } catch {
                guard !Task.isCancelled, request == token else { return }
                // No raw query, result, source path or remote response is logged.
                if let recallError = error as? RecallFailure {
                    failure = recallError.errorDescription
                } else if let meshError = error as? MeshError {
                    switch meshError {
                    case .server(let status, _):
                        failure =
                            status == 404
                            ? "This peer or history route is unavailable. Removed peers cannot be recalled here."
                            : "History could not be read (HTTP \(status)). Try again."
                    default: failure = meshError.errorDescription
                    }
                } else {
                    failure = "History could not be read. Try again."
                }
            }
            if request == token { loading = false }
        }
    }
}

private struct RecallItemView: View {
    let item: RecallItem
    let peerName: String
    let machineLabel: String
    let context: [RecallItem]?

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Theme.Space.m) {
                Text(peerName).font(.headline)
                Text(machineLabel).foregroundStyle(Theme.Palette.muted)
                Text(item.text).textSelection(.enabled).accessibilityIdentifier("recall.fullText")
                if let tools = item.toolCalls, !tools.isEmpty {
                    DisclosureGroup("Recorded tools") {
                        ForEach(Array(tools.enumerated()), id: \.offset) { _, tool in
                            Text(tool.name).font(.headline)
                            Text(tool.input).textSelection(.enabled)
                        }
                    }
                }
                DisclosureGroup("References") {
                    Text("Source: \(item.source) · \(item.kind)")
                    Text("Session: \(item.sessionId ?? "Unknown")")
                    Text("Turn: \(item.turnId ?? "Unknown")")
                    Text("Item: \(item.id)")
                }
                .font(.footnote).textSelection(.enabled)
                if let context {
                    DisclosureGroup("Captured recent context") {
                        ForEach(context) { neighbor in
                            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                                Text(neighbor.id == item.id ? "Selected item" : neighbor.role ?? "Unknown role").font(.caption)
                                Text(neighbor.text).textSelection(.enabled)
                            }
                        }
                    }
                } else {
                    Text("This match is outside the recent context shown here, or its captured content changed.")
                        .font(.footnote).foregroundStyle(Theme.Palette.muted)
                        .accessibilityIdentifier("recall.contextUnavailable")
                }
            }
            .padding()
            .frame(maxWidth: .infinity, alignment: .leading)
        }
        .navigationTitle("History item")
        .navigationBarTitleDisplayMode(.inline)
    }
}
