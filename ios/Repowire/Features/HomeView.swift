import RepowireKit
import SwiftUI

/// Home is the orchestrator's conversation: what needs you sits above it, and
/// the agents at work are one tap away. The orchestrator is found by role.
struct HomeView: View {
    @Environment(AppModel.self) private var model
    @Binding var tab: MainView.Tab
    @State private var showSettings = HomeView.startWithSettings
    @State private var path = NavigationPath()

    var body: some View {
        NavigationStack(path: $path) {
            Group {
                if let orchestrator = model.orchestrator {
                    ConversationView(peerId: orchestrator.peerId)
                        .safeAreaInset(edge: .top, spacing: 0) { HomeStrip(tab: $tab) }
                } else {
                    NoOrchestrator(tab: $tab)
                }
            }
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) {
                    Button("Settings", systemImage: "gearshape") { showSettings = true }
                        .accessibilityIdentifier("home.settings")
                }
                if model.orchestratorCandidates.count > 1 {
                    ToolbarItem(placement: .topBarLeading) { OrchestratorPicker() }
                }
            }
            .navigationDestination(for: ConversationLink.self) { ConversationView(peerId: $0.peerId) }
        }
        .sheet(isPresented: $showSettings) { SettingsView() }
    }
}

extension HomeView {
    fileprivate static var startWithSettings: Bool {
        #if DEBUG
            DesignTour.screen == .settings
        #else
            false
        #endif
    }
}

/// Above the conversation: open asks first (what you open the app for), then
/// who is working. Both lead elsewhere; neither crowds the thread.
private struct HomeStrip: View {
    @Environment(AppModel.self) private var model
    @Binding var tab: MainView.Tab

    var body: some View {
        let needs = model.needsYou
        let working = model.workingPeers
        if !needs.isEmpty || !working.isEmpty || model.orchestratorNeedsChoice {
            VStack(spacing: Theme.Space.s) {
                if model.orchestratorNeedsChoice {
                    Label("More than one orchestrator is running. Pick yours with the button at the top left.", systemImage: "person.2")
                        .font(.footnote)
                        .foregroundStyle(Theme.Palette.warning)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }
                if let first = needs.first {
                    Button {
                        tab = .inbox
                    } label: {
                        HStack(spacing: Theme.Space.m) {
                            Image(systemName: first.isApproval ? "hand.raised.fill" : "questionmark.bubble.fill")
                                .font(.title3)
                                .foregroundStyle(Theme.Palette.onAccent)
                                .frame(width: Theme.Size.avatar, height: Theme.Size.avatar)
                                .background(Circle().fill(Theme.Palette.accentFill))
                                .accessibilityHidden(true)
                            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                Text(needs.count == 1 ? "1 needs you" : "\(needs.count) need you")
                                    .font(.subheadline.weight(.semibold))
                                    .foregroundStyle(Theme.Palette.foreground)
                                Text(markdown: "\(first.from): \(first.text)")
                                    .font(.footnote)
                                    .foregroundStyle(Theme.Palette.muted)
                                    .lineLimit(1)
                            }
                            Spacer(minLength: 0)
                            Image(systemName: "chevron.right")
                                .font(.footnote.weight(.semibold))
                                .foregroundStyle(Theme.Palette.subtle)
                                .accessibilityHidden(true)
                        }
                        .padding(Theme.Space.m)
                        .background(RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous).fill(Theme.Palette.accentSoft))
                        .contentShape(Rectangle())
                    }
                    .buttonStyle(.plain)
                    .accessibilityHint("Opens the inbox")
                    .accessibilityIdentifier("home.needsYou")
                }
                if !working.isEmpty {
                    Button {
                        tab = .agents
                    } label: {
                        HStack(spacing: Theme.Space.s) {
                            ThinkingOrb()
                            Text(workingText(working))
                                .font(.footnote)
                                .foregroundStyle(Theme.Palette.muted)
                                .lineLimit(1)
                            Spacer(minLength: 0)
                        }
                        .contentShape(Rectangle())
                    }
                    .buttonStyle(.plain)
                    .accessibilityHint("Opens agents")
                    .accessibilityIdentifier("home.working")
                }
            }
            .padding(.horizontal, Theme.Space.l)
            .padding(.vertical, Theme.Space.s)
            .background(.bar)
        }
    }

    private func workingText(_ peers: [Peer]) -> String {
        let names = peers.prefix(3).map(\.label).joined(separator: ", ")
        return peers.count > 3 ? "\(names) and \(peers.count - 3) more working" : "\(names) working"
    }
}

/// Switch between orchestrators when the mesh runs more than one.
private struct OrchestratorPicker: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        Menu {
            Picker(
                "Orchestrator",
                selection: Binding(get: { model.orchestrator?.peerId }, set: { model.chosenOrchestratorId = $0 })
            ) {
                ForEach(model.orchestratorCandidates) { peer in
                    Text("\(peer.label), \(peer.activityLabel.lowercased())").tag(Optional(peer.peerId))
                }
            }
        } label: {
            Label("Choose orchestrator", systemImage: "person.2")
        }
        .accessibilityIdentifier("home.orchestrators")
    }
}

/// No agent has the orchestrator role: say how to start one, and offer the agents.
private struct NoOrchestrator: View {
    @Binding var tab: MainView.Tab

    var body: some View {
        ContentUnavailableView {
            Label("No orchestrator running", systemImage: "person.crop.circle.badge.questionmark")
        } description: {
            Text(
                "Home shows your orchestrator's conversation. Start one on your computer with `repowire orchestrator start`, or message any agent from Agents."
            )
        } actions: {
            Button("Open agents") { tab = .agents }
                .buttonStyle(.rwSecondary)
                .fixedSize()
        }
        .background(Theme.Palette.page)
        .navigationTitle("Home")
    }
}
