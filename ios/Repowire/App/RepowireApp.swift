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
            if arguments.contains("-recipientSamples") {
                for peer in ["p-infra", "p-gpu", "remote:build-box:p-gpu", "p-review"] {
                    UserDefaults.standard.removeObject(forKey: "draft.\(peer)")
                }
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
                #if DEBUG
                    if ReplyComponentFixture.enabled {
                        ReplyComponentFixture()
                    } else {
                        MainView().transition(.opacity)
                    }
                #else
                    MainView().transition(.opacity)
                #endif
            }
        }
        .animation(Theme.Motion.standard, value: model.phase)
        .background(KeyboardDismissal())
    }
}

#if DEBUG
    /// A component test entrance, independent of the Agents/menu journey.
    private struct ReplyComponentFixture: View {
        @Environment(AppModel.self) private var model
        @State private var attempted = false
        @State private var selection: Selection?
        @State private var failure: String?
        @State private var viewportProbe = ReplyViewportProbe()

        static var enabled: Bool {
            let arguments = ProcessInfo.processInfo.arguments
            return ["-fixtures", "-recipientSamples", "-replyComponentFixture"].allSatisfy(arguments.contains)
        }

        nonisolated private struct Selection: Identifiable {
            let peer: Peer
            let target: ReplyTarget
            var id: String { target.id }
        }

        var body: some View {
            Group {
                if let failure {
                    Text(failure).accessibilityIdentifier("reply.fixture.error")
                } else {
                    Text(attempted ? "Reply component dismissed" : "Loading reply fixture")
                }
            }
            .onChange(of: model.lastUpdated, initial: true) { _, date in
                guard date != nil, !attempted else { return }
                attempted = true
                let notes = model.inboxItems.filter { $0.id == "inb-recipient-remote" }
                guard notes.count == 1, let note = notes.first,
                    note.kind == "notify", !note.needsReply,
                    note.fromPeerId == "remote:build-box:p-gpu",
                    let remote = note.fromRemote, remote.machine == "build-box", remote.peerId == "p-gpu",
                    let peer = model.peer(for: note), peer.peerId == remote.peerId, peer.machineId == remote.machine,
                    model.peers.filter({ $0.peerId == remote.peerId && $0.machineId == remote.machine }).count == 1
                else {
                    failure = "Reply fixture note or canonical remote peer is missing or ambiguous"
                    return
                }
                viewportProbe.snapshot = nil
                viewportProbe.guideFrames = nil
                selection = Selection(peer: peer, target: ReplyTarget(text: note.text, messageId: note.id, date: note.date))
            }
            .onChange(of: model.lastError, initial: true) { _, error in
                if !attempted, let error {
                    attempted = true
                    failure = "Reply fixture load failed: " + error
                }
            }
            .sheet(item: $selection) { item in
                ReplySheet(peer: item.peer, target: item.target).environment(viewportProbe)
            }
        }
    }
#endif

struct MainView: View {
    @Environment(AppModel.self) private var model
    @State private var tab: Tab = MainView.initialTab
    @State private var agentsPath = NavigationPath()
    @State private var inboxFilter: InboxView.Filter = .all

    /// The human inbox, conversations, durable work, and its runtime executors.
    nonisolated enum Tab: Hashable { case inbox, conversation, jobs, agents }

    var body: some View {
        TabView(selection: $tab) {
            SwiftUI.Tab("Inbox", systemImage: "tray", value: .inbox) {
                InboxView(filter: $inboxFilter)
            }
            // What needs you, across every conversation.
            .badge(model.needsYou.count)

            SwiftUI.Tab("Conversation", systemImage: "bubble.left.and.bubble.right", value: .conversation) {
                ConversationTab(tab: $tab, inboxFilter: $inboxFilter)
            }

            SwiftUI.Tab("Jobs", systemImage: "checklist", value: .jobs) {
                NavigationStack {
                    JobsView()
                        .navigationDestination(for: ConversationLink.self) { ConversationView(peerId: $0.peerId) }
                }
            }

            SwiftUI.Tab("Agents", systemImage: "point.3.connected.trianglepath.dotted", value: .agents) {
                PeersView(path: $agentsPath)
            }
        }
        .minimizingTabBarOnScroll()
        .safeAreaInset(edge: .top, spacing: 0) { ConnectionBanner() }
        .onChange(of: tab, initial: true) { _, value in model.jobsVisible = value == .jobs }
        .onChange(of: model.route) { _, route in follow(route) }
        .onAppear { follow(model.route) }
        // An item shown in its conversation (an Inbox tap) brings that tab up.
        .onChange(of: model.focusRequest) { _, request in if request != nil { tab = .conversation } }
        #if DEBUG
            .task {
                guard DesignTour.screen == .peer || DesignTour.screen == .terminal else { return }
                try? await Task.sleep(for: .milliseconds(600))
                if let peer = model.peers.first(where: { $0.name == DesignTour.peerName }) {
                    tab = .agents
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
            inboxFilter = .needsYou
            tab = .inbox
        case .conversation(let peerId):
            model.focusRequest = .init(peer: peerId, itemId: nil)
            tab = .conversation
        }
        model.route = nil
    }

    private static var initialTab: Tab {
        #if DEBUG
            switch DesignTour.screen {
            case .inbox: return .inbox
            case .jobs: return .jobs
            case .peers, .peer, .terminal: return .agents
            default: return .conversation
            }
        #else
            // The app opens on the conversation with every agent (Prass, v2).
            return .conversation
        #endif
    }
}

extension View {
    /// iOS 26 shrinks the tab bar while a conversation scrolls, giving the
    /// composer room without hiding the way to the inbox.
    fileprivate func minimizingTabBarOnScroll() -> some View {
        tabBarMinimizeBehavior(.onScrollDown)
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
