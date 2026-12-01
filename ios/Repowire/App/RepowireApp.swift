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
        }
        _model = State(initialValue: AppModel(fixtures: arguments.contains("-fixtures"), onboarding: arguments.contains("-onboarding")))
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
                MainView()
                    .transition(.opacity)
            }
        }
        .animation(Theme.Motion.standard, value: model.phase)
    }
}

struct MainView: View {
    @Environment(AppModel.self) private var model
    @State private var tab: Tab = MainView.initialTab
    @State private var agentsPath = NavigationPath()

    enum Tab: Hashable { case home, inbox, agents, jobs }

    var body: some View {
        TabView(selection: $tab) {
            SwiftUI.Tab(value: .home) {
                HomeView(tab: $tab)
            } label: {
                // Icons only, as ChatGPT's tab bar: the selection pill says where you are.
                Label("Home", systemImage: "house").labelStyle(.iconOnly)
            }

            SwiftUI.Tab(value: .inbox) {
                InboxView()
            } label: {
                // Icons only, as ChatGPT's tab bar: the selection pill says where you are.
                Label("Inbox", systemImage: "tray").labelStyle(.iconOnly)
            }
            // Only what needs the human; unread replies show in the list.
            .badge(model.needsYou.count)

            SwiftUI.Tab(value: .agents) {
                PeersView(path: $agentsPath)
            } label: {
                // Icons only, as ChatGPT's tab bar: the selection pill says where you are.
                Label("Agents", systemImage: "point.3.connected.trianglepath.dotted").labelStyle(.iconOnly)
            }

            SwiftUI.Tab(value: .jobs) {
                JobsView()
            } label: {
                // Icons only, as ChatGPT's tab bar: the selection pill says where you are.
                Label("Jobs", systemImage: "checklist").labelStyle(.iconOnly)
            }
        }
        .minimizingTabBarOnScroll()
        .safeAreaInset(edge: .top, spacing: 0) { ConnectionBanner() }
        .onChange(of: model.route) { _, route in follow(route) }
        .onAppear { follow(model.route) }
        #if DEBUG
            .task {
                guard DesignTour.screen == .peer || DesignTour.screen == .terminal else { return }
                try? await Task.sleep(for: .milliseconds(600))
                if let peer = model.peers.first(where: { $0.name == DesignTour.peerName }) {
                    agentsPath.append(ConversationLink(peerId: peer.peerId))
                }
            }
        #endif
    }

    /// Notification taps and in-app links land here.
    private func follow(_ route: AppModel.Route?) {
        guard let route else { return }
        switch route {
        case .inbox:
            tab = .inbox
        case .conversation(let peerId) where peerId == model.orchestrator?.peerId:
            tab = .home
        case .conversation(let peerId):
            tab = .agents
            agentsPath = NavigationPath([ConversationLink(peerId: peerId)])
        }
        model.route = nil
    }

    private static var initialTab: Tab {
        #if DEBUG
            switch DesignTour.screen {
            case .inbox: return .inbox
            case .peers, .peer, .terminal: return .agents
            case .jobs: return .jobs
            default: return .home
            }
        #else
            return .home
        #endif
    }
}

extension View {
    /// iOS 26 shrinks the tab bar while a conversation scrolls, giving the
    /// composer room without hiding the way to the inbox.
    @ViewBuilder
    fileprivate func minimizingTabBarOnScroll() -> some View {
        if #available(iOS 26.0, *) {
            tabBarMinimizeBehavior(.onScrollDown)
        } else {
            self
        }
    }
}
