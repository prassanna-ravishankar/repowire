import RepowireKit
import SwiftUI

/// Home is the orchestrator's conversation: what needs you floats above it, and
/// how many agents are working sits under its name. Found by role.
struct HomeView: View {
    @Environment(AppModel.self) private var model
    @Binding var tab: MainView.Tab
    @State private var showSettings = HomeView.startWithSettings
    @State private var path = NavigationPath()
    @State private var focus: String?

    var body: some View {
        NavigationStack(path: $path) {
            Group {
                if let orchestrator = model.orchestrator {
                    ConversationView(peerId: orchestrator.peerId, isHome: true, focus: $focus) {
                        NeedsYouPill(tab: $tab, focus: $focus)
                    }
                } else {
                    NoOrchestrator(tab: $tab)
                }
            }
            .toolbar {
                ToolbarItem(placement: .topBarLeading) {
                    Button("Settings", systemImage: "gearshape") { showSettings = true }
                        .fontWeight(.light)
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

    fileprivate static var startWithSettings: Bool {
        #if DEBUG
            DesignTour.screen == .settings
        #else
            false
        #endif
    }
}

/// What you open the app for, floating over the top of the conversation.
private struct NeedsYouPill: View {
    @Environment(AppModel.self) private var model
    @Binding var tab: MainView.Tab
    @Binding var focus: String?

    var body: some View {
        let needs = model.needsYou
        VStack(spacing: Theme.Space.s) {
            if model.orchestratorNeedsChoice {
                Label("More than one orchestrator is running. Pick yours at the top left.", systemImage: "person.2")
                    .font(.footnote)
                    .foregroundStyle(Theme.Palette.warning)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
            if let first = needs.first {
                Button {
                    // The orchestrator's own question is in this thread: bring
                    // it into view. Anyone else's waits in the inbox.
                    if needs.count == 1, first.fromPeerId == model.orchestrator?.peerId {
                        focus = first.correlationId
                    } else {
                        tab = .inbox
                    }
                } label: {
                    HStack(spacing: Theme.Space.m) {
                        Image(systemName: first.isApproval ? "hand.raised.fill" : "questionmark.bubble.fill")
                            .font(.body)
                            .foregroundStyle(Theme.Palette.accent)
                            .accessibilityHidden(true)
                        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                            Text(needs.count == 1 ? "1 needs you" : "\(needs.count) need you")
                                .font(.subheadline.weight(.semibold))
                            Text("\(model.name(id: first.fromPeerId, fallback: first.from)): \(MarkdownBlocks.plainLine(first.text))")
                                .font(.footnote)
                                .foregroundStyle(Theme.Palette.muted)
                                .lineLimit(1)
                        }
                        Spacer(minLength: 0)
                        Image(systemName: "chevron.right")
                            .font(.footnote.weight(.semibold))
                            .foregroundStyle(.tertiary)
                            .accessibilityHidden(true)
                    }
                    .padding(.horizontal, Theme.Space.l)
                    .padding(.vertical, Theme.Space.m)
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .glassEffect(.regular.interactive(), in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
                .accessibilityHint(
                    needs.count == 1 && first.fromPeerId == model.orchestrator?.peerId ? "Shows the question" : "Opens the inbox"
                )
                .accessibilityIdentifier("home.needsYou")
            }
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.bottom, Theme.Space.xs)
        .animation(Theme.Motion.standard, value: needs.count)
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
                    Text("\(model.name(peer)), \(peer.activityLabel.lowercased())").tag(Optional(peer.peerId))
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
        VStack(spacing: Theme.Space.l) {
            CalmEmpty(
                title: CalmEmpty.greeting(at: .now), line: "No orchestrator is running.",
                detail: "Start one on your computer with `repowire orchestrator start`, or message any agent from Agents."
            )
            .fixedSize(horizontal: false, vertical: true)
            Button("Open agents") { tab = .agents }
                .buttonStyle(.bordered)
                .buttonBorderShape(.capsule)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .background(Theme.Palette.page)
        .navigationTitle("Home")
    }
}
