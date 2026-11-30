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

    private func toggle(_ circle: String) {
        var next = collapsed
        if next.remove(circle) == nil { next.insert(circle) }
        withAnimation(Theme.Motion.standard) { collapsedStorage = next.sorted().joined(separator: "\n") }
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
                    // Searching shows every match, so collapse only applies to browsing.
                    let isCollapsed = query.isEmpty && collapsed.contains(circle.name)
                    Section {
                        if !isCollapsed {
                            ForEach(circle.peers) { peer in
                                NavigationLink(value: ConversationLink(peerId: peer.peerId)) { PeerRow(peer: peer) }
                                    .listRowBackground(Theme.Palette.surface)
                                    .accessibilityIdentifier("peer.\(peer.name)")
                            }
                        }
                    } header: {
                        CircleHeader(name: circle.name, peers: circle.peers, collapsed: isCollapsed) { toggle(circle.name) }
                    }
                }
            }
            .listStyle(.insetGrouped)
            .pageBackground()
            .overlay {
                if model.listedPeers.isEmpty {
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

/// Tappable circle header: name, how many peers and how many are working, and a
/// chevron that turns with the collapse.
struct CircleHeader: View {
    let name: String
    let peers: [Peer]
    let collapsed: Bool
    let toggle: () -> Void

    private var working: Int { peers.filter(\.isWorking).count }

    var body: some View {
        Button(action: toggle) {
            HStack(spacing: Theme.Space.s) {
                Text(name)
                    .font(.headline)
                    .foregroundStyle(Theme.Palette.foreground)
                Text("\(peers.count)")
                    .font(.subheadline)
                    .foregroundStyle(Theme.Palette.subtle)
                if collapsed && working > 0 {
                    ThinkingOrb()
                    Text("\(working) working")
                        .font(.subheadline)
                        .foregroundStyle(Theme.Palette.warning)
                }
                Spacer(minLength: 0)
                Image(systemName: "chevron.down")
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(Theme.Palette.subtle)
                    .rotationEffect(.degrees(collapsed ? -90 : 0))
            }
            .frame(minHeight: Theme.Size.tapTarget)
            .contentShape(Rectangle())
            .textCase(nil)
        }
        .buttonStyle(.plain)
        .accessibilityLabel("\(name), \(peers.count) peers")
        .accessibilityValue(collapsed ? "Collapsed" : "Expanded")
        .accessibilityHint(collapsed ? "Shows the circle's peers" : "Hides the circle's peers")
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
                    .lineLimit(2)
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
