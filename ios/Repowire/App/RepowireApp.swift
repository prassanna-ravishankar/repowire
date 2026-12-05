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
                    if let entry = CompactRecipientEntry.requested {
                        CompactRecipientFixture(entry: entry)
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
    enum CompactRecipientEntry: String {
        case conversation, quote, invalid
        static var requested: Self? {
            let arguments = ProcessInfo.processInfo.arguments
            guard arguments.contains("-fixtures"), let index = arguments.firstIndex(of: "-compactRecipientEntry") else { return nil }
            guard arguments.indices.contains(index + 1) else { return .invalid }
            return Self(rawValue: arguments[index + 1]) ?? .invalid
        }
    }

    private struct CompactRecipientFixture: View {
        @Environment(AppModel.self) private var model
        let entry: CompactRecipientEntry
        @State private var attempted = false
        @State private var peerKey: String?
        @State private var target: ReplyTarget?
        @State private var failure: String?

        var body: some View {
            Group {
                if let failure {
                    Text(failure).accessibilityIdentifier("compact.fixture.error")
                } else if entry == .quote {
                    MainView()
                } else if let peerKey {
                    NavigationStack { ConversationView(peerId: peerKey) }
                } else {
                    Text("Loading compact recipient fixture")
                }
            }
            .onChange(of: model.lastUpdated, initial: true) { _, date in
                guard date != nil, !attempted else { return }
                attempted = true
                let id = entry == .conversation ? "inb-compact-question" : "inb-compact-quote"
                let items = model.inboxItems.filter { $0.id == id }
                guard entry != .invalid, items.count == 1, let item = items.first,
                    let remote = item.fromRemote, remote.machine == "build-box", remote.peerId == "p-gpu",
                    item.fromPeerId == "remote:build-box:p-gpu", let peer = model.peer(for: item),
                    peer.peerId == remote.peerId, peer.machineId == remote.machine,
                    model.peers.filter({ $0.peerId == remote.peerId && $0.machineId == remote.machine }).count == 1
                else {
                    failure = "Missing or ambiguous canonical compact recipient fixture"
                    return
                }
                if entry == .conversation {
                    guard item.needsReply, model.needsYou(from: peer).contains(where: { $0.correlationId == item.correlationId }) else {
                        failure = "Remote fixture question is not an actual open question"
                        return
                    }
                    peerKey = item.fromPeerId
                } else {
                    guard item.kind == "notify", !item.needsReply else {
                        failure = "Quote fixture is not an ordinary message"
                        return
                    }
                    target = ReplyTarget(text: item.text, messageId: item.id, date: item.date)
                }
            }
            .onChange(of: model.lastError, initial: true) { _, error in
                if !attempted, let error {
                    attempted = true
                    failure = error
                }
            }
            .sheet(item: $target) { target in
                if let peer = model.peer(id: "remote:build-box:p-gpu") { ReplySheet(peer: peer, target: target) }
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
