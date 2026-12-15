import RepowireKit
import SwiftUI

/// Agents grouped by circle (the project context), busy first, then online.
/// The orchestrator is pinned above them. A tap opens the agent's work.
struct AgentsView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dynamicTypeSize) private var typeSize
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
        let matches = model.listedPeers.filter { !$0.isOrchestrator && $0.status != .offline }.filter { peer in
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

    private var liveOrchestrators: [Peer] {
        model.orchestratorCandidates.filter { peer in
            peer.status != .offline
                && (query.isEmpty
                    || [peer.wireName, model.name(peer), peer.description ?? "", peer.circle ?? ""].contains {
                        $0.localizedCaseInsensitiveContains(query)
                    })
        }
    }

    /// Offline agents, last seen first: a message to one waits until it is back.
    private var offline: [Peer] {
        model.listedPeers.filter { $0.status == .offline }.filter { peer in
            query.isEmpty
                || [peer.wireName, model.name(peer), peer.description ?? "", peer.circle ?? ""].contains {
                    $0.localizedCaseInsensitiveContains(query)
                }
        }
    }

    @State private var showSettings = false
    @State private var spawning = false

    private func rows(_ peers: [Peer]) -> some View {
        ForEach(peers) { peer in
            NavigationLink(value: AgentLink(peerId: peer.peerId)) { PeerRow(peer: peer, changes: model.changes[peer.peerId]) }
                .listRowBackground(Theme.Palette.surface)
                .accessibilityIdentifier("peer.\(peer.name)")
        }
    }

    var body: some View {
        NavigationStack(path: $path) {
            List {
                if !liveOrchestrators.isEmpty {
                    Section {
                        ForEach(liveOrchestrators) { peer in
                            NavigationLink(value: AgentLink(peerId: peer.peerId)) {
                                PeerRow(peer: peer, changes: model.changes[peer.peerId])
                            }
                            .listRowBackground(Theme.Palette.surface)
                            .accessibilityIdentifier("peer.\(peer.name)")
                        }
                    } header: {
                        Text("Orchestrator")
                    }
                }
                // One circle is the whole mesh: no grouping to name or fold.
                if circles.count == 1, let circle = circles.first {
                    Section {
                        rows(circle.peers)
                    } header: {
                        CircleHeader(group: circle.group, title: "Agents", peers: circle.peers)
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
                if !offline.isEmpty {
                    Section(isExpanded: expanded("offline")) {
                        rows(offline)
                    } header: {
                        Text("Offline")
                    }
                }
                if let error = model.peersError {
                    Section {
                        Label("Couldn’t refresh live agents", systemImage: "exclamationmark.triangle")
                        Text(error).font(.subheadline).foregroundStyle(Theme.Palette.muted)
                    }
                } else if !model.hasReadPeers {
                    Section { ProgressView("Reading agents").accessibilityIdentifier("agents.reading") }
                } else if circles.isEmpty, liveOrchestrators.isEmpty {
                    Section { Text(query.isEmpty ? "No live agents." : "No matching live agents.").foregroundStyle(Theme.Palette.muted) }
                }
                if let unread = model.unreadMachinesText {
                    Section { Text(unread).font(.footnote).foregroundStyle(Theme.Palette.muted) }
                }
            }
            .listStyle(.sidebar)
            .accessibilityIdentifier("list.agents")
            .sensoryFeedback(.selection, trigger: collapsedStorage)
            .pageBackground()
            .searchable(text: $query, prompt: "Agents and circles")
            .refreshable { await model.refresh() }
            .navigationTitle("Agents")
            // A large title at accessibility sizes crowds the first section.
            .navigationBarTitleDisplayMode(typeSize.isAccessibilitySize ? .inline : .automatic)
            .toolbar {
                // A machine that can spawn: start an agent there.
                if !model.spawnMachines.isEmpty {
                    ToolbarItem(placement: .topBarTrailing) {
                        Button("New agent", systemImage: "plus") { spawning = true }
                            .accessibilityIdentifier("agents.spawn")
                    }
                }
                ToolbarItem(placement: .topBarTrailing) {
                    Button("Settings", systemImage: "gearshape") { showSettings = true }
                        .accessibilityIdentifier("agents.settings")
                }
            }
            .sheet(isPresented: $showSettings) { SettingsView() }
            .sheet(isPresented: $spawning) { SpawnSheet() }
            .navigationDestination(for: AgentLink.self) { AgentView(peerId: $0.peerId, turn: $0.turn) }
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
                ExactText(title).foregroundStyle(Theme.Palette.muted)
                // Plain words in the header's own grey: a badge there failed contrast.
                if localOnly { Text("· local only").foregroundStyle(Theme.Palette.muted).accessibilityIdentifier("circle.localOnly") }
            }
        } trailing: {
            // One quiet line: "1 working · 3", never a bare number after the words.
            Text(working > 0 ? "\(working) working · \(peers.count)" : "\(peers.count)")
                .font(.footnote)
                .foregroundStyle(Theme.Palette.muted)
                .monospacedDigit()
        }
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("circle.\(group.key)")
    }
}

struct PeerRow: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dynamicTypeSize) private var typeSize
    let peer: Peer
    /// Its +N −M this session, passed in: read here from the model, one
    /// agent's edit redrew every row (#713). A value, so an unchanged row
    /// is skipped.
    let changes: SessionChanges?

    /// Identity, the actual question or task, then state and machine context.
    /// Technical badges belong in Agent info rather than narrowing the name.
    var body: some View {
        HStack(alignment: .top, spacing: Theme.Space.m) {
            // At accessibility sizes the words need the width more than the picture.
            if !typeSize.isAccessibilitySize {
                Monogram(name: model.name(peer), seed: peer.peerId, isOrchestrator: peer.isOrchestrator) {
                    stateBadge
                }
            }
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                ExactText(model.name(peer))
                    .font(.body.weight(.semibold))
                    .foregroundStyle(peer.status == .offline ? Theme.Palette.muted : Theme.Palette.foreground)
                if let preview, !preview.isEmpty {
                    Text(preview)
                        .font(.subheadline)
                        .foregroundStyle(Theme.Palette.muted)
                        .lineLimit(typeSize.isAccessibilitySize ? nil : 2)
                }
                // Only the state carries the colour; where and on what stay muted.
                ExactText(
                    Text(
                        "\(Text(state).foregroundStyle(waitsOnYou ? Theme.Palette.accent : Theme.Palette.muted))\(Text(place).foregroundStyle(Theme.Palette.muted))\(lines)"
                    )
                )
                .font(.caption)
            }
        }
        .padding(.vertical, Theme.Space.xxs)
        .accessibilityElement(children: .combine)
        .accessibilityValue(spoken)
    }

    /// Its activity, then what it changed, in words: "Working, 120 lines added, 34 removed".
    private var spoken: String {
        guard let changes, !changes.isEmpty else { return peer.activityLabel }
        return "\(peer.activityLabel), \(changes.added) lines added, \(changes.removed) removed"
    }

    /// Its open questions for you, from the daemon's conversation row.
    private var asks: Int { model.conversation(model.conversationKey(peer))?.openAsksCount ?? 0 }

    private var waitsOnYou: Bool { asks > 0 || peer.turnState == "awaiting_input" }

    private var preview: String? {
        if peer.status == .offline, peer.lastSeenDate != nil, !peer.isWorking { return nil }
        return peer.description
    }

    private var state: String {
        if asks > 0 { return asks == 1 ? "Needs you" : "\(asks) need you" }
        if peer.status == .offline, !peer.isWorking, peer.turnState != "awaiting_input", let seen = peer.lastSeenDate {
            return "Last seen \(seen.ago())"
        }
        return peer.activityLabel
    }

    /// What it changed this session, last: " · +120 −34", only the numbers
    /// tinted. Nothing before its first edit.
    private var lines: Text {
        guard let changes, !changes.isEmpty else { return Text("") }
        let added = Text("+\(changes.added)").foregroundStyle(Theme.Palette.success)
        let removed = Text("\u{2212}\(changes.removed)").foregroundStyle(Theme.Palette.danger)
        // A no-break space: the pair wraps as one, never "+120" on one line and "−34" on the next.
        return Text("\(Text(" · ").foregroundStyle(Theme.Palette.muted))\(added)\u{00A0}\(removed)").monospacedDigit()
    }

    /// Where it runs and on what, after the state: " · studio · Claude Code".
    private var place: String {
        let machine = model.showsMachines ? model.machineName(peer) : nil
        return [machine, peer.runtimeName].compactMap(\.self).map { " · \($0)" }.joined()
    }

    @ViewBuilder private var stateBadge: some View {
        if peer.isWorking {
            ThinkingOrb(tint: Theme.Palette.onBubble)
                .frame(width: Theme.Size.avatarBadge, height: Theme.Size.avatarBadge)
                .background(Theme.Palette.accentFill, in: .circle)
                .background { Circle().fill(Theme.Palette.surface).padding(-2) }
        } else if asks > 0 || peer.turnState == "awaiting_input" {
            AvatarBadge(symbol: asks > 0 ? "questionmark" : "hand.raised.fill", tint: Theme.Palette.accentFill)
        } else if peer.status != .offline {
            Circle()
                .fill(Theme.Palette.success)
                .frame(width: Theme.Size.statusDot + 2, height: Theme.Size.statusDot + 2)
                .background { Circle().fill(Theme.Palette.surface).padding(-2) }
        }
    }
}
