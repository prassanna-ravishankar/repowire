import RepowireKit
import SwiftUI

/// Agents grouped by circle (the project context), busy first, then online,
/// then offline. The orchestrator is pinned above them.
struct PeersView: View {
    @Environment(AppModel.self) private var model
    @Binding var path: NavigationPath
    @State private var query = ""
    /// Collapsed circle names, remembered across launches.
    @AppStorage("peers.collapsedCircles") private var collapsedStorage = ""

    private var collapsed: Set<String> {
        Set(collapsedStorage.split(separator: "\n").map(String.init))
    }

    /// The system's own collapse for a circle, remembered across launches.
    private func expanded(_ circle: String) -> Binding<Bool> {
        Binding(
            get: { !query.isEmpty || !collapsed.contains(circle) },
            set: { open in
                var next = collapsed
                if open { next.remove(circle) } else { next.insert(circle) }
                collapsedStorage = next.sorted().joined(separator: "\n")
            })
    }

    private var circles: [(name: String, peers: [Peer])] {
        let matches = model.listedPeers.filter { !$0.isOrchestrator }.filter { peer in
            query.isEmpty
                || [peer.label, peer.description ?? "", peer.circle ?? ""].contains { $0.localizedCaseInsensitiveContains(query) }
        }
        return Dictionary(grouping: matches) { $0.circle ?? "global" }
            .map { (name: $0.key, peers: $0.value) }
            .sorted { $0.name < $1.name }
    }

    var body: some View {
        NavigationStack(path: $path) {
            List {
                if query.isEmpty, !model.orchestratorCandidates.isEmpty {
                    Section {
                        ForEach(model.orchestratorCandidates) { peer in
                            NavigationLink(value: ConversationLink(peerId: peer.peerId)) { PeerRow(peer: peer) }
                                .listRowBackground(Theme.Palette.surface)
                                .accessibilityIdentifier("peer.\(peer.name)")
                        }
                    } header: {
                        SectionTitle(text: "Orchestrator", count: nil)
                    }
                }
                ForEach(circles, id: \.name) { circle in
                    Section(isExpanded: expanded(circle.name)) {
                        ForEach(circle.peers) { peer in
                            NavigationLink(value: ConversationLink(peerId: peer.peerId)) { PeerRow(peer: peer) }
                                .listRowBackground(Theme.Palette.surface)
                                .accessibilityIdentifier("peer.\(peer.name)")
                        }
                    } header: {
                        CircleHeader(name: circle.name, peers: circle.peers)
                    }
                }
            }
            .listStyle(.sidebar)
            .sensoryFeedback(.selection, trigger: collapsedStorage)
            .pageBackground()
            .overlay {
                if model.lastUpdated != nil && model.listedPeers.isEmpty {
                    ContentUnavailableView {
                        Label("No agents online", systemImage: "point.3.connected.trianglepath.dotted")
                    } description: {
                        Text("Start an agent session on a machine running `repowire up` and it appears here.")
                    }
                } else if circles.isEmpty {
                    ContentUnavailableView.search(text: query)
                }
            }
            .searchable(text: $query, prompt: "Agents, circles, tasks")
            .refreshable { await model.refresh() }
            .navigationTitle("Agents")
            .navigationDestination(for: ConversationLink.self) { ConversationView(peerId: $0.peerId) }
        }
    }
}

/// A circle's name, how many agents it holds, and how many are working.
struct CircleHeader: View {
    let name: String
    let peers: [Peer]

    private var working: Int { peers.filter(\.isWorking).count }

    var body: some View {
        HStack(spacing: Theme.Space.s) {
            Text(name).foregroundStyle(Theme.Palette.muted)
            Spacer()
            if working > 0 { Text("\(working) working").foregroundStyle(Theme.Palette.muted) }
            Text("\(peers.count)").foregroundStyle(Theme.Palette.muted).monospacedDigit()
        }
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("circle.\(name)")
    }
}

struct PeerRow: View {
    let peer: Peer

    var body: some View {
        HStack(alignment: .top, spacing: Theme.Space.m) {
            PeerActivity(peer: peer)
                .padding(.top, Theme.Space.xxs)
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                HeaderRow {
                    Text(peer.label)
                        .font(.body.weight(.semibold))
                        .foregroundStyle(peer.status == .offline ? Theme.Palette.muted : Theme.Palette.foreground)
                } trailing: {
                    if let backend = peer.backend {
                        Badge(text: backend)
                    }
                }
                Text(peer.description ?? peer.activityLabel)
                    .font(.subheadline)
                    .foregroundStyle(Theme.Palette.muted)

                if peer.turnState == "awaiting_input" {
                    Badge(text: "Waiting for input", tint: Theme.Palette.accent)
                }
            }
        }
        .padding(.vertical, Theme.Space.xs)
        .accessibilityElement(children: .combine)
        .accessibilityValue(peer.activityLabel)
    }
}
