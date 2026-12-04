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

    private var circles: [(group: CircleGroup, peers: [Peer])] {
        let matches = model.listedPeers.filter { !$0.isOrchestrator }.filter { peer in
            query.isEmpty
                || [peer.wireName, model.name(peer), peer.description ?? "", peer.circle ?? ""].contains {
                    $0.localizedCaseInsensitiveContains(query)
                }
        }
        // A local-only circle is its machine's own: "1" on two machines is
        // two circles (rfcs/machines.md).
        return Dictionary(grouping: matches) { peer in
            CircleGroup(
                circle: peer.circle ?? "global",
                machine: peer.circleShared == false && model.showsMachines ? model.machineName(peer) : nil)
        }
        .map { (group: $0.key, peers: $0.value) }
        // Shared circles first; each machine's own circles after them.
        .sorted { $0.group < $1.group }
    }

    @State private var showSettings = false
    @State private var spawning = false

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
                        CircleHeader(group: circle.group, title: "All agents", peers: circle.peers)
                    }
                } else {
                    ForEach(circles, id: \.group) { circle in
                        Section(isExpanded: expanded(circle.group.key)) {
                            rows(circle.peers)
                        } header: {
                            CircleHeader(group: circle.group, title: circle.group.title, peers: circle.peers)
                        }
                    }
                }
            }
            .listStyle(.sidebar)
            .sensoryFeedback(.selection, trigger: collapsedStorage)
            .pageBackground()
            .overlay {
                if !model.hasReadPeers && model.listedPeers.isEmpty {
                    // As the web says it until the first answer arrives (#873).
                    ProgressView("Reading agents").accessibilityIdentifier("agents.reading")
                } else if model.listedPeers.isEmpty {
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
                // A machine that can spawn: start an agent there.
                if !model.spawnMachines.isEmpty {
                    ToolbarItem(placement: .topBarTrailing) {
                        Button("New agent", systemImage: "plus") { spawning = true }
                            .accessibilityIdentifier("agents.spawn")
                    }
                }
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
            .sheet(isPresented: $spawning) { SpawnSheet() }
            .navigationDestination(for: ConversationLink.self) { ConversationView(peerId: $0.peerId) }
            .navigationDestination(for: AgentsDestination.self) { _ in JobsView() }
        }
    }
}

/// A circle as Agents groups it: a shared circle by its name; a local-only
/// one per machine, since "1" on two machines is two circles.
nonisolated struct CircleGroup: Hashable, Comparable {
    var circle: String
    /// Set only for a local-only circle shown per machine.
    var machine: String?

    /// Remembers its fold and names it for UI tests (`1@build-box`).
    var key: String { machine.map { "\(circle)@\($0)" } ?? circle }

    /// A circle named by a bare number is a tmux session ("1"): say so. A
    /// local-only circle shown per machine reads "Session 1 on build-box".
    var title: String {
        let named = !circle.isEmpty && circle.allSatisfy(\.isNumber) ? "Session \(circle)" : circle
        return machine.map { "\(named) on \($0)" } ?? named
    }

    /// Shared circles first, then each machine's own.
    static func < (lhs: CircleGroup, rhs: CircleGroup) -> Bool {
        (lhs.machine == nil ? 0 : 1, lhs.machine ?? "", lhs.circle) < (rhs.machine == nil ? 0 : 1, rhs.machine ?? "", rhs.circle)
    }
}

/// A circle's name, how many agents it holds, and how many are working.
struct CircleHeader: View {
    let group: CircleGroup
    let title: String
    let peers: [Peer]

    private var working: Int { peers.filter(\.isWorking).count }
    /// The daemon's word that this circle never leaves its machine.
    private var localOnly: Bool { peers.contains { $0.circleShared == false } }

    var body: some View {
        // Stacks at accessibility sizes, so a circle's name never breaks mid-word.
        HeaderRow {
            HStack(spacing: Theme.Space.s) {
                Text(title).foregroundStyle(Theme.Palette.muted)
                // Plain words in the header's own grey: a badge there failed contrast.
                if localOnly { Text("· local only").foregroundStyle(Theme.Palette.muted).accessibilityIdentifier("circle.localOnly") }
            }
        } trailing: {
            HStack(spacing: Theme.Space.s) {
                if working > 0 { Text("\(working) working").foregroundStyle(Theme.Palette.muted) }
                Text("\(peers.count)").foregroundStyle(Theme.Palette.muted).monospacedDigit()
            }
        }
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("circle.\(group.key)")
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
    private var question: AppModel.NeedsYou? { model.needsYou(from: peer).first }

    private var waitsOnYou: Bool { question != nil || peer.turnState == "awaiting_input" }

    /// What it is doing; its description when it is idle. A question for you first.
    /// Where it runs, once there is more than one machine, then what it does.
    private var line: String {
        guard model.showsMachines, let machine = model.machineName(peer) else { return activity }
        return "\(machine) · \(activity)"
    }

    private var activity: String {
        if let question { return "Needs you: \(MarkdownBlocks.plainLine(question.text))" }
        if peer.isWorking || peer.turnState == "awaiting_input" {
            return [peer.activityLabel, peer.description].compactMap(\.self).joined(separator: " · ")
        }
        if peer.status == .offline, let seen = peer.lastSeenDate {
            return "Last seen \(seen.ago())"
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
