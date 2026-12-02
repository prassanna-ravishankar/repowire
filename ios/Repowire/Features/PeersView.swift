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
                || [peer.label, model.name(peer), peer.description ?? "", peer.circle ?? ""].contains {
                    $0.localizedCaseInsensitiveContains(query)
                }
        }
        return Dictionary(grouping: matches) { $0.circle ?? "global" }
            .map { (name: $0.key, peers: $0.value) }
            .sorted { $0.name < $1.name }
    }

    @State private var showSettings = false

    private func rows(_ peers: [Peer]) -> some View {
        ForEach(peers) { peer in
            NavigationLink(value: ConversationLink(peerId: peer.peerId)) { PeerRow(peer: peer) }
                .listRowBackground(Theme.Palette.surface)
                .accessibilityIdentifier("peer.\(peer.name)")
        }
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
                // One circle is the whole mesh: no grouping to name or fold.
                if circles.count == 1, let circle = circles.first {
                    Section {
                        rows(circle.peers)
                    } header: {
                        CircleHeader(name: circle.name, title: "All agents", peers: circle.peers)
                    }
                } else {
                    ForEach(circles, id: \.name) { circle in
                        Section(isExpanded: expanded(circle.name)) {
                            rows(circle.peers)
                        } header: {
                            CircleHeader(name: circle.name, title: CircleHeader.title(circle.name), peers: circle.peers)
                        }
                    }
                }
            }
            .listStyle(.sidebar)
            .sensoryFeedback(.selection, trigger: collapsedStorage)
            .pageBackground()
            .overlay {
                if model.lastUpdated != nil && model.listedPeers.isEmpty {
                    CalmEmpty(
                        title: "No agents yet", line: "Your agents appear here when they start.",
                        detail: "Start a session on a computer running `repowire up`.")
                } else if circles.isEmpty {
                    ContentUnavailableView.search(text: query)
                }
            }
            .searchable(text: $query, prompt: "Agents, circles, tasks")
            .refreshable { await model.refresh() }
            .navigationTitle("Agents")
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) {
                    NavigationLink(value: AgentsDestination.jobs) { Label("Jobs", systemImage: "checklist") }
                        .accessibilityIdentifier("agents.jobs")
                }
                ToolbarItem(placement: .topBarTrailing) {
                    Button("Settings", systemImage: "gearshape") { showSettings = true }
                        .accessibilityIdentifier("agents.settings")
                }
            }
            .sheet(isPresented: $showSettings) { SettingsView() }
            .navigationDestination(for: ConversationLink.self) { ConversationView(peerId: $0.peerId) }
            .navigationDestination(for: AgentsDestination.self) { _ in JobsView() }
        }
    }
}

/// A circle's name, how many agents it holds, and how many are working.
struct CircleHeader: View {
    let name: String
    let title: String
    let peers: [Peer]

    /// A circle named by a bare number is a tmux session ("1"): say so.
    static func title(_ name: String) -> String {
        !name.isEmpty && name.allSatisfy(\.isNumber) ? "Session \(name)" : name
    }

    private var working: Int { peers.filter(\.isWorking).count }

    var body: some View {
        // Stacks at accessibility sizes, so a circle's name never breaks mid-word.
        HeaderRow {
            Text(title).foregroundStyle(Theme.Palette.muted)
        } trailing: {
            HStack(spacing: Theme.Space.s) {
                if working > 0 { Text("\(working) working").foregroundStyle(Theme.Palette.muted) }
                Text("\(peers.count)").foregroundStyle(Theme.Palette.muted).monospacedDigit()
            }
        }
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("circle.\(name)")
    }
}

struct PeerRow: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dynamicTypeSize) private var typeSize
    let peer: Peer

    /// Linear's row: a monogram carrying the agent's state on its corner, one
    /// bold line with the name, one grey line with what it is doing.
    var body: some View {
        HStack(alignment: .center, spacing: Theme.Space.m) {
            // At accessibility sizes the words need the width more than the picture.
            if !typeSize.isAccessibilitySize {
                Monogram(name: model.name(peer), seed: peer.peerId, isOrchestrator: peer.isOrchestrator) {
                    stateBadge
                }
            }
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                HeaderRow {
                    Text(model.name(peer))
                        .font(.body.weight(.semibold))
                        .foregroundStyle(peer.status == .offline ? Theme.Palette.muted : Theme.Palette.foreground)
                } trailing: {
                    if let backend = peer.backend {
                        Badge(text: backend)
                    }
                }
                Text(line)
                    .font(.subheadline)
                    .foregroundStyle(waitsOnYou ? Theme.Palette.accent : Theme.Palette.muted)
                    .lineLimit(2)
            }
        }
        .padding(.vertical, Theme.Space.xxs)
        .accessibilityElement(children: .combine)
        .accessibilityValue(peer.activityLabel)
    }

    /// Its newest open question for you, so a thread with one is findable
    /// from the list (Prass, build 18).
    private var question: AppModel.NeedsYou? { model.needsYou.first { $0.fromPeerId == peer.peerId } }

    private var waitsOnYou: Bool { question != nil || peer.turnState == "awaiting_input" }

    /// What it is doing; its description when it is idle. A question for you first.
    private var line: String {
        if let question { return "Waiting for you: \(question.text)" }
        if peer.isWorking || peer.turnState == "awaiting_input" {
            return [peer.activityLabel, peer.description].compactMap(\.self).joined(separator: " · ")
        }
        if peer.status == .offline, let seen = peer.lastSeenDate {
            return "Last seen \(seen.formatted(.relative(presentation: .named)))"
        }
        return peer.description ?? peer.activityLabel
    }

    @ViewBuilder private var stateBadge: some View {
        if peer.isWorking {
            ThinkingOrb(tint: Theme.Palette.onBubble)
                .frame(width: Theme.Size.avatarBadge, height: Theme.Size.avatarBadge)
                .background(Theme.Palette.accentFill, in: .circle)
                .background { Circle().fill(Theme.Palette.surface).padding(-2) }
        } else if question != nil || peer.turnState == "awaiting_input" {
            AvatarBadge(symbol: question?.isApproval == false ? "questionmark" : "hand.raised.fill", tint: Theme.Palette.accentFill)
        } else if peer.status != .offline {
            Circle()
                .fill(Theme.Palette.success)
                .frame(width: Theme.Size.statusDot + 2, height: Theme.Size.statusDot + 2)
                .background { Circle().fill(Theme.Palette.surface).padding(-2) }
        }
    }
}

/// Where the Agents tab leads besides an agent: the scheduled and tracked jobs.
nonisolated enum AgentsDestination: Hashable { case jobs }
