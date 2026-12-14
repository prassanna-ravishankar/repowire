import RepowireKit
import SwiftUI

@main
struct RepowireApp: App {
    @UIApplicationDelegateAdaptor private var delegate: AppDelegate
    @State private var model: AppModel
    /// `-appearance light|dark` pins the scheme for screenshot runs.
    private let scheme: ColorScheme?

    init() {
        let arguments = ProcessInfo.processInfo.arguments
        if arguments.contains("-fixtures") {
            // Fixture runs start from a clean slate so UI tests stay independent.
            UserDefaults.standard.removeObject(forKey: "peers.collapsedCircles")
            // Each test starts with empty drafts, unless it checks they last.
            for key in UserDefaults.standard.dictionaryRepresentation().keys
            where key.hasPrefix("draft.") && !arguments.contains("-keepDrafts") {
                UserDefaults.standard.removeObject(forKey: key)
            }
            if arguments.contains("-draftOwnershipSeed") {
                UserDefaults.standard.set("Orchestrator saved draft", forKey: "draft.p-orch")
                UserDefaults.standard.set("Docs saved draft", forKey: "draft.p-docs")
            }
        }
        _model = State(initialValue: AppModel(fixtures: arguments.contains("-fixtures"), onboarding: arguments.contains("-onboarding")))
        // UI tests: no UIKit animation either (pushes, sheets, menus).
        if Theme.Motion.still { UIView.setAnimationsEnabled(false) }
        let appearance = UserDefaults.standard.string(forKey: "appearance")
        scheme = appearance == "dark" ? .dark : appearance == "light" ? .light : nil
    }

    @Environment(\.scenePhase) private var scenePhase
    @State private var leftAt: Date?

    var body: some Scene {
        WindowGroup {
            RootView()
                .environment(model)
                // Chrome is monochrome, as current iOS 26 chat apps draw it:
                // toolbar glyphs and the selected tab take the text colour.
                // The accent is kept for the primary action and for state.
                .tint(Theme.Palette.foreground)
                .preferredColorScheme(scheme)
                // UI tests: every SwiftUI change lands at once (#794). Only
                // there: SwiftUI runs a transaction closure off the main thread,
                // and one inferred @MainActor from this body trapped on every
                // keystroke in build 26 (TestFlight crash, 12-03).
                .modifier(StillMotion())
                .onAppear {
                    delegate.model = model
                    #if DEBUG
                        DesignTour.captureWhenSettled()
                    #endif
                }
        }
        // Back from the background: reconnect and resync if the app was away long.
        .onChange(of: scenePhase) { _, phase in
            switch phase {
            case .background: leftAt = .now
            case .active:
                if let leftAt { model.resume(after: Date.now.timeIntervalSince(leftAt)) }
                leftAt = nil
            default: break
            }
        }
    }
}

struct RootView: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        Group {
            switch model.phase {
            case .onboarding:
                OnboardingView()
                    .transition(.opacity)
            case .connected:
                MainView().transition(.opacity)
            }
        }
        .animation(Theme.Motion.standard, value: model.phase)
        .background(KeyboardDismissal())
        #if DEBUG
            .overlay(alignment: .topLeading) {
                if MeasureAudit.enabled { MeasureAudit().frame(width: 1, height: 1) }
            }
            .overlay(alignment: .leading) {
                if SpeechAudit.enabled { SpeechAudit(onCue: model.cueFixtures).frame(width: 44, height: 44) }
            }
        #endif
    }
}

/// Two screens: Chat, where you talk to one agent at a time, and Agents,
/// where you see what each one is doing.
struct MainView: View {
    @Environment(AppModel.self) private var model
    @State private var tab: Tab = MainView.initialTab
    @State private var agentsPath = NavigationPath()

    nonisolated enum Tab: Hashable { case chat, agents }

    var body: some View {
        TabView(selection: $tab) {
            SwiftUI.Tab("Chat", systemImage: "bubble.left.and.bubble.right", value: .chat) {
                ChatView()
                    .measuresRoom()
            }
            // What needs you, across every conversation.
            .badge(model.needsYouCount)

            SwiftUI.Tab("Agents", systemImage: "point.3.connected.trianglepath.dotted", value: .agents) {
                AgentsView(path: $agentsPath)
                    .measuresRoom()
            }
        }
        .tabBarStaysWhole()
        .safeAreaInset(edge: .top, spacing: 0) { ConnectionBanner() }
        // A notification tap, or Simplified on an agent, brings the Chat up.
        .onChange(of: model.showChatRequest) { tab = .chat }
        // Expanded in Chat opens the agent's work on the Agents tab.
        .onChange(of: model.showAgentRequest) { _, request in
            guard let request else { return }
            var path = NavigationPath()
            path.append(AgentLink(peerId: request.peerId, turn: request.turn))
            agentsPath = path
            tab = .agents
        }
        #if DEBUG
            .task {
                guard DesignTour.screen == .agent else { return }
                try? await Task.sleep(for: .milliseconds(600))
                if let peer = model.peers.first(where: { $0.name == DesignTour.peerName }) {
                    agentsPath.append(AgentLink(peerId: peer.peerId))
                }
            }
        #endif
    }

    private static var initialTab: Tab {
        #if DEBUG
            switch DesignTour.screen {
            case .agents, .agent: return .agents
            default: return .chat
            }
        #else
            return .chat
        #endif
    }
}

extension View {
    /// Both tabs stay on screen and in VoiceOver's reach at every text size.
    /// iOS 26's minimize-on-scroll collapsed the bar to the current tab alone,
    /// so Agents left the screen and the accessibility tree, and at the
    /// largest sizes almost any swipe collapsed it (#1180).
    fileprivate func tabBarStaysWhole() -> some View {
        tabBarMinimizeBehavior(.never)
    }
}

/// Under `-stillMotion` (UI tests) no SwiftUI change animates. Nonisolated,
/// and installs nothing otherwise: SwiftUI calls a transaction closure off
/// the main thread, so it must not be main-actor isolated.
nonisolated struct StillMotion: ViewModifier {
    func body(content: Content) -> some View {
        if Theme.Motion.still {
            content.transaction { transaction in
                transaction.disablesAnimations = true
                transaction.animation = nil
            }
        } else {
            content
        }
    }
}
