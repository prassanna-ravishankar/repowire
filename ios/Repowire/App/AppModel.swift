import Foundation
import OSLog
import Observation
import RepowireKit

/// App state. Owns the mesh service, mirrors the daemon's event log and the
/// human's inbox, and derives what the screens show the way the web dashboard does.
@Observable
final class AppModel {
    nonisolated enum Phase: Equatable {
        case onboarding
        case connected(host: String)
    }

    nonisolated enum Connection: Equatable {
        case connecting
        case live
        case reconnecting
        case failed(String)
    }

    /// Where the app should go next, set by notification taps and in-app links.
    nonisolated enum Route: Equatable {
        case inbox
        case conversation(peerId: String)
    }

    /// Something the human is answering: an inbox ask and, when the daemon or the
    /// event log carries it, the structured question behind it.
    nonisolated struct NeedsYou: Identifiable, Hashable {
        var correlationId: String
        var itemId: String?
        var from: String
        var fromPeerId: String?
        var text: String
        var question: AskQuestion?
        var askedAt: Date?

        var id: String { correlationId }
        var isApproval: Bool { question?.isApproval == true }
        var options: [QuestionOption] { question?.options ?? [] }
    }

    /// An ask sent from this phone, kept until its reply arrives so the thread
    /// can say it is waiting. Persisted, so a relaunch does not forget.
    /// A message this phone sent, ask or notify. Kept so the thread shows it at
    /// once and keeps showing it: a message that reaches a busy agent mid-turn
    /// never becomes a turn in its transcript. `closed` marks an ask the daemon
    /// has closed; only open asks show "Waiting for a reply".
    nonisolated struct SentAsk: Codable, Hashable, Identifiable {
        /// Where a message from this phone is before the daemon has it.
        enum Delivery: String, Codable { case sending, failed }

        var correlationId: String
        var peerId: String
        var text: String
        var sentAt: Date
        var notify: Bool? = nil
        var closed: Bool? = nil
        /// Set from the moment you tap send, so the bubble keeps its identity
        /// when the daemon's correlation id arrives.
        var localId: String? = nil
        /// Nil once the daemon accepted it.
        var delivery: Delivery? = nil
        /// Your answer to an agent's ask: the ask's correlation id, and the
        /// start of its question for the link row over your bubble. The agent
        /// gets the answer as the ask's result, not as a turn in its thread,
        /// so the thread would not show it otherwise.
        var answers: String? = nil
        var question: String? = nil
        /// The message this one replies to (Reply on a message's menu).
        var inReplyTo: String? = nil
        /// While sending, the step it is on ("Uploading 2 of 2…"); once failed,
        /// the step that failed and why.
        var step: String? = nil

        var id: String { localId ?? correlationId }
        var isOpenAsk: Bool { delivery == nil && notify != true && closed != true }

        /// Persisted progress describes an old process, not an active upload.
        static func restoring(from data: Data) -> [Self]? {
            guard let saved = try? JSONDecoder().decode([Self].self, from: data) else { return nil }
            return saved.map { ask in
                var ask = ask
                if ask.delivery == .sending {
                    ask.delivery = .failed
                    ask.step = nil
                }
                return ask
            }
        }
    }

    private(set) var phase: Phase = .onboarding
    private(set) var connection: Connection = .connecting
    private(set) var peers: [Peer] = []
    private(set) var peersError: String?
    private(set) var events: [MeshEvent] = []
    /// Work by the daemon's own groups, each with its own cursor.
    var jobGroups: [JobGroup: [Job]] { jobPages.work }
    private var jobPages = JobPages()
    var pastRuns: [Job] { jobPages.pastRuns }
    var recurringJobs: [RecurringJob] { jobPages.calendars.rows }
    var scheduledJobs: [RecurringJob] { jobPages.calendars.scheduled }
    var cancelledJobs: [RecurringJob] { jobPages.calendars.cancelled }
    var uncertainSchedules: Set<String> { jobPages.calendars.conflicts }
    var otherActiveWork: [Job] { jobPages.calendars.otherActiveWork(jobGroups[.active] ?? []) }
    private(set) var jobsReadAt: Date?
    private(set) var jobsLoading = false
    private(set) var jobsError: String?
    /// Bumps per job reload, so an older response never overwrites a newer one.
    private var jobsGeneration = 0
    private(set) var inboxItems: [InboxItem] = []
    private(set) var answering: Set<String> = []
    /// A reply begun in the Inbox, for that agent's conversation to take up.
    struct ReplyHandoff {
        var peerId: String
        var target: ReplyTarget?
        var chosenReply: String?
    }
    var replyHandoff: ReplyHandoff?
    private(set) var sentAsks: [SentAsk] = []
    /// The human's messages each peer received, from the daemon's record: what
    /// Prass sent from any surface, including messages that reached the agent
    /// mid-turn and so never became transcript turns.
    private(set) var humanMessages: [String: [PeerMessage]] = [:]
    private var messageBodies: [String: String] = [:]
    /// When the screens last matched the daemon. Failures keep the old data and this date.
    private(set) var lastUpdated: Date?
    /// Bumps when a peer's conversation may have changed; threads reload on it.
    private(set) var activity: [String: Int] = [:]
    var route: Route?
    /// Jobs load only while their tab is on screen: on a daemon that does not
    /// page, the list is megabytes, and the relay is the phone's only link.
    var jobsVisible = false {
        didSet { if jobsVisible && !oldValue { Task { await reloadJobs() } } }
    }
    var lastError: String?
    var chosenOrchestratorId: String? {
        didSet { UserDefaults.standard.set(chosenOrchestratorId, forKey: Keys.orchestrator) }
    }

    nonisolated private struct ActivityPeer: Hashable {
        let peerId: String
        let machine: String?
    }
    private(set) var connectionGeneration: UInt64 = 0
    private var activityCursor: String?
    private var commandWindow = ActivityWindow()
    private var commandScopes: [ActivityPeer: ActivityReadScope] = [:]
    private var commandReadTokens: [ActivityPeer: UUID] = [:]
    private var commandPending: Set<ActivityPeer> = []
    private var commandReadErrors: [ActivityPeer: String] = [:]

    func commandActivity(for peer: Peer) -> [CommandActivityRow] {
        let key = ActivityPeer(peerId: peer.peerId, machine: isRemote(peer) ? peer.machineId : nil)
        guard !commandPending.contains(key), let scope = commandScopes[key], scope.generation == connectionGeneration else { return [] }
        return commandWindow.rows(for: scope)
    }
    var commandActivityClipped: Bool { commandWindow.clipped }
    func commandActivityError(for peer: Peer) -> String? {
        commandReadErrors[ActivityPeer(peerId: peer.peerId, machine: isRemote(peer) ? peer.machineId : nil)]
    }
    func retryCommandActivity(for peer: Peer) async {
        let generation = connectionGeneration
        do {
            let page = try await transcript(for: peer)
            guard generation == connectionGeneration else { return }
            await prepareCommandActivity(for: peer, transcript: page, generation: generation, reconcile: true)
        } catch {
            guard generation == connectionGeneration else { return }
            let key = ActivityPeer(peerId: peer.peerId, machine: isRemote(peer) ? peer.machineId : nil)
            commandReadErrors[key] = "Retained activity could not be read. Reconnect or retry."
        }
    }

    private func clearCommandActivity() {
        commandWindow.clear()
        commandScopes = [:]
        commandReadTokens = [:]
        commandPending = []
        commandReadErrors = [:]
    }

    private func activityAuthorizationFailed(_ error: Error, generation: UInt64) {
        guard generation == connectionGeneration else { return }
        if case MeshError.unauthorized = error { clearCommandActivity() }
        if case MeshError.server(status: 403, message: _) = error { clearCommandActivity() }
    }

    private func ingestCommandActivity(_ incoming: [MeshEvent], machine: String?, generation: UInt64) {
        guard generation == connectionGeneration else { return }
        for event in incoming where event.type == "runtime_activity" {
            guard let id = event.peerId,
                let scope = commandScopes[ActivityPeer(peerId: id, machine: machine)], scope.generation == generation
            else { continue }
            commandWindow.ingest(event, scope: scope)
        }
    }

    /// One retained-window read on real focus or a newly confirmed binding;
    /// never triggered by a typed activity observation itself.
    func prepareCommandActivity(for peer: Peer, transcript: TranscriptPage, generation: UInt64, reconcile: Bool) async {
        do { try ActivityReadGuard.requireCurrent(generation: generation, currentGeneration: connectionGeneration) } catch { return }
        guard !Task.isCancelled else { return }
        let machine = isRemote(peer) ? peer.machineId : nil
        let key = ActivityPeer(peerId: peer.peerId, machine: machine)
        guard let binding = transcript.activityBinding, let service else {
            commandReadErrors.removeValue(forKey: key)
            commandPending.remove(key)
            commandReadTokens.removeValue(forKey: key)
            if let old = commandScopes.removeValue(forKey: key) { commandWindow.remove(scope: old) }
            return
        }
        let scope = ActivityReadScope(generation: generation, machine: machine, peerId: peer.peerId, binding: binding)
        guard reconcile || commandReadErrors[key] == nil else { return }
        let old = commandScopes[key]
        guard reconcile || old != scope else { return }
        if let old { commandWindow.remove(scope: old) }
        commandScopes[key] = scope
        let token = UUID()
        commandReadTokens[key] = token
        commandPending.insert(key)
        commandReadErrors.removeValue(forKey: key)
        do {
            let retained = try await ActivityReadGuard.read(
                generation: generation, currentGeneration: { [weak self] in self?.connectionGeneration ?? .max },
                operation: { try await service.events(since: nil, machine: machine) })
            guard generation == connectionGeneration, commandScopes[key] == scope, commandReadTokens[key] == token, !Task.isCancelled else {
                return
            }
            ingestCommandActivity(retained, machine: machine, generation: generation)
            commandPending.remove(key)
        } catch {
            guard generation == connectionGeneration, commandReadTokens[key] == token else { return }
            activityAuthorizationFailed(error, generation: generation)
            commandPending.remove(key)
            commandReadTokens.removeValue(forKey: key)
            commandScopes.removeValue(forKey: key)
            commandWindow.remove(scope: scope)
            commandReadErrors[key] = "Retained activity could not be read. Reconnect or retry."
        }
    }

    private var service: (any MeshService)?
    private var streamTask: Task<Void, Never>?
    private var pushToken: String?
    private let store: CredentialStore
    private let fixtures: Bool
    private let log = Logger(subsystem: "io.repowire.app", category: "mesh")
    private static let eventWindow = 500

    private enum Keys {
        static let orchestrator = "orchestrator.peerId"
        static let sentAsks = "sentAsks"
    }

    /// `fixtures` serves `FixtureMesh` instead of a relay (previews, UI tests,
    /// design screenshots); `onboarding` starts at the connect screen.
    init(store: CredentialStore = CredentialStore(), fixtures: Bool = false, onboarding: Bool = false) {
        self.store = store
        self.fixtures = fixtures
        chosenOrchestratorId = UserDefaults.standard.string(forKey: Keys.orchestrator)
        // Fixtures start clean each launch: one UI test's sends must not show
        // in the next, nor in the design screenshots.
        if !fixtures, let data = UserDefaults.standard.data(forKey: Keys.sentAsks),
            let saved = SentAsk.restoring(from: data)
        {
            // A send the app was killed during never finished: it can be retried.
            sentAsks = saved
        }
        // A UI fixture exercises the same Codable + restore path without
        // touching saved user messages or claiming recovery of attachment bytes.
        if fixtures, ProcessInfo.processInfo.arguments.contains("-interruptedSend") {
            let interrupted = SentAsk(
                correlationId: "local-fixture-interrupted", peerId: "p-orch", text: "Interrupted fixture send", sentAt: .now,
                localId: "fixture-interrupted", delivery: .sending, step: "Uploading 2 of 2…")
            // The optional step is absent from this legacy encoded record.
            let legacy = SentAsk(
                correlationId: "local-fixture-legacy", peerId: "p-orch", text: "Legacy failed fixture send", sentAt: .now,
                localId: "fixture-legacy", delivery: .failed)
            let failed = SentAsk(
                correlationId: "local-fixture-failed", peerId: "p-orch", text: "Failed fixture upload", sentAt: .now,
                localId: "fixture-failed", delivery: .failed, step: "Attachment 2 of 2 didn't upload (timed out)")
            if let data = try? JSONEncoder().encode([interrupted, legacy, failed]),
                let saved = SentAsk.restoring(from: data)
            {
                sentAsks = saved
            }
        }
        if onboarding { return }
        #if DEBUG
            // `-relayURL <url> -relayKey <key>`: live end-to-end runs without the Keychain.
            let defaults = UserDefaults.standard
            if let raw = defaults.string(forKey: "relayURL"), let url = URL(string: raw), let key = defaults.string(forKey: "relayKey") {
                attach(RelayAPI(baseURL: url, key: key), host: url.host() ?? "relay")
                return
            }
        #endif
        if fixtures {
            attach(Self.fixtureMesh(), host: "relay.repowire.io")
        } else if let saved = store.load() {
            attach(RelayAPI(baseURL: saved.relayURL, key: saved.key), host: saved.relayURL.host() ?? "relay")
        }
    }

    // MARK: Derived state

    /// Every peer with `role: orchestrator`; usually one.
    var orchestratorCandidates: [Peer] { peers.filter(\.isOrchestrator).sorted(by: Self.rosterOrder) }

    /// The human's main contact: the one they picked, else the only or the most
    /// available orchestrator. Found by role and kept by peer_id, never by name.
    var orchestrator: Peer? {
        let candidates = orchestratorCandidates
        if let id = chosenOrchestratorId, let chosen = candidates.first(where: { $0.peerId == id }) { return chosen }
        return candidates.first
    }

    /// More than one orchestrator and no pick that still exists: ask, don't guess.
    var orchestratorNeedsChoice: Bool {
        orchestratorCandidates.count > 1 && !orchestratorCandidates.contains { $0.peerId == chosenOrchestratorId }
    }

    /// Open asks, newest first, from the daemon's inbox and nothing else: every
    /// screen (Home, Inbox, the thread, the Agents list, the tab badge) reads
    /// this one list, keyed by inbox item. The event log only fills in a
    /// structured question the inbox item lacks; it no longer adds asks of its
    /// own, which only an ack event closed and which disagreed with the inbox.
    var needsYou: [NeedsYou] {
        let questions = Dictionary(
            PendingQuestion.derive(from: events).map { ($0.correlationId, $0.question) }, uniquingKeysWith: { _, last in last })
        return inboxItems.filter(\.needsReply).compactMap { item -> NeedsYou? in
            guard let cid = item.correlationId else { return nil }
            return NeedsYou(
                correlationId: cid, itemId: item.id, from: item.from, fromPeerId: item.fromPeerId, text: item.text,
                question: item.question ?? questions[cid], askedAt: item.date)
        }
        .sorted { ($0.askedAt ?? .distantPast) > ($1.askedAt ?? .distantPast) }
    }

    /// Everything in the inbox that is not an open ask: replies, notes, closed asks.
    var messages: [InboxItem] { inboxItems.filter { !$0.needsReply } }

    var unreadCount: Int { messages.filter { !$0.read }.count }

    var jobs: [Job] { JobGroup.allCases.flatMap { jobGroups[$0] ?? [] } }

    var listedPeers: [Peer] { peers.filter(\.isListed).sorted(by: Self.rosterOrder) }

    var workingPeers: [Peer] { listedPeers.filter { $0.isWorking && !$0.isOrchestrator } }

    /// Home's ids for agents on other machines (`remote:…`), as opaque keys,
    /// and the agent each names: the daemon says so beside every one
    /// (`remote`, `from_remote`, `to_remote`), and this keeps what it said.
    private(set) var remoteKeys: [String: RemoteRef] = [:]

    private func learn(_ pairs: [(String?, RemoteRef?)]) {
        for case (let id?, let ref?) in pairs where remoteKeys[id] != ref { remoteKeys[id] = ref }
    }

    /// By id: an agent's own, or home's key for one on another machine.
    func peer(id: String) -> Peer? {
        if let ref = remoteKeys[id] { return peers.first { $0.peerId == ref.peerId && $0.machineId == ref.machine } }
        return peers.first { $0.peerId == id }
    }

    /// Whether an id in home's records names this agent.
    func names(_ id: String?, _ peer: Peer) -> Bool {
        guard let id else { return false }
        if let ref = remoteKeys[id] { return ref.peerId == peer.peerId && ref.machine == peer.machineId }
        return id == peer.peerId && !isRemote(peer)
    }

    /// Falls back to a name only for items that predate `from_peer_id`.
    func peer(for item: InboxItem) -> Peer? {
        item.fromPeerId.flatMap(peer(id:)) ?? (item.from.isEmpty ? nil : peers.first { $0.name == item.from || $0.wireName == item.from })
    }

    /// The agent's open questions for you, under the id home files them by.
    func needsYou(from peer: Peer) -> [NeedsYou] {
        needsYou.filter { names($0.fromPeerId, peer) }
    }

    /// Replies and notes a peer sent the human, oldest first, for its thread.
    func messages(from peer: Peer) -> [InboxItem] {
        // A question you answered stays where it was asked, collapsed to text.
        inboxItems.filter { ["answer", "notify", "ask"].contains($0.kind) && !$0.needsReply && names($0.fromPeerId, peer) }
            .sorted { ($0.date ?? .distantPast) < ($1.date ?? .distantPast) }
    }

    /// Asks this phone sent the peer that have no reply yet.
    /// The latest ask this phone sent the peer that has no reply yet, if any.
    /// One row, under the newest unanswered ask, as Messages shows one status.
    func waiting(on peer: Peer) -> [SentAsk] {
        let answered = Set(inboxItems.filter { $0.kind == "answer" }.compactMap(\.correlationId))
            .union(events.filter { $0.type == "ack" }.compactMap(\.correlationId))
        return Array(sentAsks.filter { $0.peerId == peer.peerId && $0.isOpenAsk && !answered.contains($0.correlationId) }.suffix(1))
    }

    /// Everything this phone sent the peer, oldest first, for its thread.
    func sent(to peer: Peer) -> [SentAsk] {
        sentAsks.filter { $0.peerId == peer.peerId }
    }

    /// Keeps the last 200 messages and nothing older than 30 days.
    private func saveSent() {
        sentAsks = Array(sentAsks.filter { $0.sentAt > .now.addingTimeInterval(-30 * 86_400) }.suffix(200))
        guard !fixtures else { return }
        UserDefaults.standard.set(try? JSONEncoder().encode(sentAsks), forKey: Keys.sentAsks)
    }

    /// Where each open ask stands, from the daemon's wire view. Not persisted:
    /// it is re-read whenever the mesh changes.
    private(set) var askThreads: [String: AskThread] = [:]

    /// Reads where open asks stand and marks the ones the daemon closed. The
    /// event window forgets old acks, so it cannot be the judge; the daemon is.
    /// `all` checks every open ask; otherwise only each peer's latest, the one
    /// its thread shows.
    func reconcileSentAsks(all: Bool = false) async {
        guard let service else { return }
        var asks = sentAsks.filter(\.isOpenAsk)
        if !all { asks = Dictionary(asks.map { ($0.peerId, $0) }, uniquingKeysWith: { $1 }).map(\.value) }
        guard !asks.isEmpty else { return }
        var closed: Set<String> = []
        for ask in asks {
            guard let thread = try? await service.thread(correlationId: ask.correlationId) else { continue }
            askThreads[ask.correlationId] = thread
            if !thread.open { closed.insert(ask.correlationId) }
        }
        guard !closed.isEmpty else { return }
        for index in sentAsks.indices where closed.contains(sentAsks[index].correlationId) { sentAsks[index].closed = true }
        saveSent()
    }

    /// What the human sees under an open ask. Each state is what the daemon
    /// reports, never a guess: the breathing dot means the agent's turn is
    /// running with the ask delivered, and nothing else.
    nonisolated enum AskStatus: Equatable {
        /// Accepted by the relay; not yet confirmed in the agent's session.
        case sent
        /// In the agent's session or queue, and the agent has not started on it.
        case delivered
        /// Delivered, and the agent's turn is running.
        case working
        /// Delivered, the agent is idle, and the ask is still open.
        case unanswered(since: Date)
        /// The agent is offline with the ask open: the daemon holds it and
        /// delivers it when the agent is back.
        case offline
        /// The daemon gave up delivering it.
        case failed
    }

    func status(of ask: SentAsk, on peer: Peer) -> AskStatus {
        let thread = askThreads[ask.correlationId]
        if thread?.didFail == true { return .failed }
        if peer.status == .offline { return .offline }
        guard let thread else { return .sent }
        guard thread.isDelivered else { return thread.state == "deferred" ? .delivered : .sent }
        if peer.isWorking { return .working }
        // An idle agent that has taken a turn since, or has had a while, read it
        // and has not answered. Right after delivery it is still starting.
        let started = (thread.holderTurns ?? 0) > 0 || ask.sentAt < .now.addingTimeInterval(-120)
        return started ? .unanswered(since: ask.sentAt) : .delivered
    }

    /// The visible screen of a peer's pane.
    /// A read-only repowire share link to this agent's conversation.
    func share(_ peer: Peer) async throws -> MeshShare {
        guard let service else { throw MeshError.noDaemon }
        return try await service.share(peerName: peer.name)
    }

    func revokeShare(_ link: MeshShare) async throws {
        guard let service else { throw MeshError.noDaemon }
        try await service.revokeShare(id: link.id)
    }

    func pane(for peer: Peer) async throws -> PaneSnapshot {
        guard let service else { throw MeshError.noDaemon }
        return try await service.pane(peerId: peer.peerId, machine: peer.machineId)
    }

    /// The pane as it changes, while someone is looking.
    func paneStream(for peer: Peer) -> AsyncThrowingStream<PaneSnapshot, Error> {
        guard let service else { return AsyncThrowingStream { $0.finish(throwing: MeshError.noDaemon) } }
        return service.paneStream(peerId: peer.peerId, machine: peer.machineId)
    }

    /// Reminds the agent of an open ask (the daemon's wire nudge).
    func nudge(_ ask: SentAsk) async throws {
        guard let service else { return }
        try await service.nudge(correlationId: ask.correlationId)
    }

    /// The name a person reads for a peer.
    /// What to call an agent in lists and titles: the friendly label the
    /// daemon computes (#857), else its display name, else "an agent".
    /// Handles and @mentions use `wireName`.
    func name(_ peer: Peer) -> String { peer.label?.nilIfEmpty ?? peer.wireName.nilIfEmpty ?? "an agent" }

    /// The name for a sender known by id and by display name.
    /// An agent on another machine with no recorded name (an empty name,
    /// daemon #829) reads "an agent on <machine>", never its id.
    func name(id: String?, fallback: String, label: String? = nil) -> String {
        if let peer = id.flatMap(peer(id:)) { return name(peer) }
        // The daemon's friendly label for whoever the record names (#857).
        if let label = label?.nilIfEmpty { return label }
        if !fallback.isEmpty, let peer = peers.first(where: { $0.name == fallback || $0.wireName == fallback }) { return name(peer) }
        return id.map { name(key: $0, recorded: fallback) } ?? (fallback.isEmpty ? "an agent" : fallback)
    }

    /// The name for whoever sent an inbox item: the peer's, when it is known.
    func name(from item: InboxItem) -> String { name(id: item.fromPeerId, fallback: item.from, label: item.fromLabel) }

    /// By activity, as Linear lists what moves: working agents first, then
    /// ones waiting for input, online, busy, offline; the most recently seen
    /// first within each; then by name.
    private static func rosterOrder(_ lhs: Peer, _ rhs: Peer) -> Bool {
        if lhs.activityRank != rhs.activityRank { return lhs.activityRank < rhs.activityRank }
        let seen = (lhs.lastSeenDate ?? .distantPast, rhs.lastSeenDate ?? .distantPast)
        if seen.0 != seen.1 { return seen.0 > seen.1 }
        return lhs.wireName < rhs.wireName
    }

    // MARK: Connection

    /// Validates credentials against the relay before keeping them.
    /// `-noMachines`: fixtures as a relay without the machine registry.
    private static var fixtureRegistry: Bool { !ProcessInfo.processInfo.arguments.contains("-noMachines") }
    /// The fixture mesh, shaped by the launch arguments below.
    private static func fixtureMesh() -> FixtureMesh {
        FixtureMesh(
            registry: fixtureRegistry, nameless: fixtureNameless, excerptOnly: fixtureExcerptOnly,
            rowSamples: ProcessInfo.processInfo.arguments.contains("-rowSamples"),
            compactRecipients: ProcessInfo.processInfo.arguments.contains("-compactRecipientEntry"), jobDetailFixture: fixtureJobDetail,
            agentsHomeFixture: fixtureAgentsHome, commandActivityFixture: fixtureCommandActivity,
            filesMetadataFixture: fixtureFilesMetadata, recallFixture: fixtureRecall)
    }

    private static var fixtureFilesMetadata: FilesMetadataFixture? {
        let args = ProcessInfo.processInfo.arguments
        guard let index = args.firstIndex(of: "-filesMetadataFixture"), index + 1 < args.count else { return nil }
        return FilesMetadataFixture(rawValue: args[index + 1])
    }

    private static var fixtureCommandActivity: CommandActivityFixture? {
        let args = ProcessInfo.processInfo.arguments
        guard let index = args.firstIndex(of: "-commandActivityFixture"), index + 1 < args.count else { return nil }
        return CommandActivityFixture(rawValue: args[index + 1])
    }

    private static var fixtureRecall: RecallFixture? {
        let args = ProcessInfo.processInfo.arguments
        guard let index = args.firstIndex(of: "-recallFixture"), index + 1 < args.count else { return nil }
        return RecallFixture(rawValue: args[index + 1])
    }

    private static var fixtureAgentsHome: AgentsHomeFixture? {
        let args = ProcessInfo.processInfo.arguments
        guard let index = args.firstIndex(of: "-agentsHomeFixture"), index + 1 < args.count else { return nil }
        return AgentsHomeFixture(rawValue: args[index + 1])
    }

    private static var fixtureJobDetail: JobDetailFixture? {
        let args = ProcessInfo.processInfo.arguments
        guard let index = args.firstIndex(of: "-jobDetailFixture"), index + 1 < args.count else { return nil }
        return JobDetailFixture(rawValue: args[index + 1])
    }

    /// `-excerptOnly`: /conversation as a daemon before v0.22.0 serves it.
    private static var fixtureExcerptOnly: Bool { ProcessInfo.processInfo.arguments.contains("-excerptOnly") }
    /// `-namelessAgent`: adds a note from an agent home recorded no name for.
    private static var fixtureNameless: Bool { ProcessInfo.processInfo.arguments.contains("-namelessAgent") }

    func connect(relay: URL, key: String) async throws {
        if fixtures {
            try await Task.sleep(for: .milliseconds(300))
            guard key.hasSuffix("demo") else { throw MeshError.unauthorized }
            attach(Self.fixtureMesh(), host: relay.host() ?? "relay")
            return
        }
        let key = key.trimmingCharacters(in: .whitespacesAndNewlines)
        let api = RelayAPI(baseURL: relay, key: key)
        try await api.validate()
        store.save(Credentials(relayURL: relay, key: key))
        attach(api, host: relay.host() ?? "relay")
    }

    func signOut() {
        connectionGeneration &+= 1
        activityCursor = nil
        clearCommandActivity()
        streamTask?.cancel()
        if !fixtures { store.clear() }
        service = nil
        peers = []
        peersError = nil
        events = []
        jobsGeneration += 1
        jobPages = JobPages()
        jobsReadAt = nil
        jobsError = nil
        jobsLoading = false
        inboxItems = []
        lastUpdated = nil
        hasReadPeers = false
        peersReadShown = peersReadsStarted
        phase = .onboarding
    }

    private func attach(_ service: any MeshService, host: String) {
        connectionGeneration &+= 1
        activityCursor = nil
        clearCommandActivity()
        jobsGeneration += 1
        jobPages = JobPages()
        jobsReadAt = nil
        jobsError = nil
        jobsLoading = false
        self.service = service
        phase = .connected(host: host)
        streamTask?.cancel()
        streamTask = Task { await run(service) }
        if let pushToken { Task { await register(token: pushToken) } }
        Task { await sendCrashReports() }
    }

    /// Hands MetricKit crash reports to the orchestrator: each file goes up as
    /// an attachment on a notify, and leaves the phone once the daemon has it.
    /// Not shown in the thread; a failed send waits for the next connect.
    func sendCrashReports() async {
        guard !fixtures, let service, let orchestrator else { return }
        for url in CrashReports.pending() {
            guard let data = try? Data(contentsOf: url) else { continue }
            do {
                let ref = try await service.upload(data, filename: url.lastPathComponent, contentType: "application/json")
                let text =
                    "[crash report] Repowire crashed on the phone: \(CrashReports.summary(of: data)). "
                    + "MetricKit JSON (symbolicate with the build's dSYM).\n[Attachment: \(ref.path ?? url.lastPathComponent)]"
                _ = try await service.send(text, to: orchestrator.peerId, mode: .notify, attachments: [ref], inReplyTo: nil)
                try? FileManager.default.removeItem(at: url)
            } catch {
                log.error("crash report not sent: \(error.localizedDescription, privacy: .public)")
                return
            }
        }
    }

    /// Initial load, then the live stream. On a drop it backs off and recovers
    /// the gap with `/events?since=`, mirroring the dashboard's `useEventStream`.
    private func run(_ service: any MeshService) async {
        let generation = connectionGeneration
        var backoff: Double = 1
        var dropped = false
        connection = .connecting
        await refresh()
        while !Task.isCancelled, generation == connectionGeneration {
            // When the current stream opened; nil until it does.
            var opened: ContinuousClock.Instant?
            do {
                if let last = activityCursor {
                    let gap = try await service.events(since: last)
                    guard generation == connectionGeneration else { return }
                    merge(gap, generation: generation)
                }
                // Back after a real drop: everything reloads, so open threads
                // catch up (turns merge by id, so nothing repeats or goes missing).
                if dropped { await refresh() }
                dropped = false
                connection = .live
                opened = .now
                for try await event in service.eventStream(since: activityCursor) {
                    guard generation == connectionGeneration else { return }
                    merge([event], generation: generation)
                }
                // The stream ended cleanly. Proxies in front of the relay close
                // long responses on a timer (Google's load balancer at 30 s by
                // default), so this is routine: reopen at once, quietly; the gap
                // is recovered from the last event id above. A stream that ends
                // as soon as it opens is a fault, and backs off.
                if let opened, ContinuousClock.now - opened > .seconds(5) {
                    backoff = 1
                    continue
                }
            } catch is CancellationError {
                return
            } catch {
                guard generation == connectionGeneration else { return }
                activityAuthorizationFailed(error, generation: generation)
                log.error("stream dropped: \(error.localizedDescription, privacy: .public)")
                if case MeshError.unauthorized = error {
                    connection = .failed(error.localizedDescription)
                    return
                }
                // A stream that ran a while and then broke is the same timed cut,
                // seen as an error: reopen at once. Failing to reopen is a drop.
                if let opened, ContinuousClock.now - opened > .seconds(5) {
                    backoff = 1
                    continue
                }
                dropped = true
                connection = .reconnecting
            }
            try? await Task.sleep(for: .seconds(backoff))
            // A relay redeploy is about 10 s: keep the gaps short enough to be
            // back within a few seconds of it.
            backoff = min(backoff * 2, 8)
        }
    }

    /// Back in the foreground: iOS may have closed the live stream while the
    /// app was away, so a long absence reconnects, which also resyncs.
    func resume(after away: TimeInterval) {
        guard let service, case .connected = phase, away > 10 else { return }
        streamTask?.cancel()
        streamTask = Task { await run(service) }
    }

    /// Reloads everything. A part that fails keeps what it had, so a failure
    /// never looks like "nothing here"; `lastError` says what went wrong.
    func refresh() async {
        guard let service else { return }
        let generation = connectionGeneration
        let peersRead = startPeersRead()
        async let peers = loadPeers(service)
        async let events = service.events(since: nil)
        async let jobs: Void = loadJobsIfVisible()
        async let inbox = service.inbox()
        async let conversations = service.conversations()
        var failure: Error?
        do { apply(peers: try await peers, read: peersRead) } catch {
            if peersRead >= peersReadShown { peersError = error.localizedDescription }
            failure = error
        }
        do {
            let retained = try await events
            if generation == connectionGeneration {
                let batch = ActivityEventBatch(retained)
                activityCursor = batch.cursor
                ingestCommandActivity(batch.typed, machine: nil, generation: generation)
                self.events = Array(batch.legacy.suffix(Self.eventWindow))
            }
        } catch {
            activityAuthorizationFailed(error, generation: generation)
            failure = failure ?? error
        }
        do { try await jobs } catch { failure = failure ?? error }
        // What the daemon offers (Forward) before the items it applies to: a
        // question's menu read without Forward while the list still loaded.
        if let list = try? await conversations { apply(list) }
        // A daemon without a human peer answers 503 here; the rest still works.
        do { self.inboxItems = try await inbox } catch { log.error("inbox: \(error.localizedDescription, privacy: .public)") }
        if let failure {
            lastError = failure.localizedDescription
            if case MeshError.unauthorized = failure { connection = .failed(failure.localizedDescription) }
        } else {
            lastError = nil
            lastUpdated = .now
        }
        bumpAll()
        await reconcileSentAsks(all: true)
    }

    private func merge(_ batch: [MeshEvent], generation: UInt64, advanceCursor: Bool = true) {
        guard generation == connectionGeneration else { return }
        let split = ActivityEventBatch(batch)
        if advanceCursor, let cursor = split.cursor { activityCursor = cursor }
        ingestCommandActivity(split.typed, machine: nil, generation: generation)
        let incoming = split.legacy
        let known = Set(events.map(\.id))
        let fresh = incoming.filter { !known.contains($0.id) }
        guard !fresh.isEmpty else { return }
        events.append(contentsOf: fresh)
        if events.count > Self.eventWindow { events.removeFirst(events.count - Self.eventWindow) }
        lastUpdated = .now
        learn(fresh.flatMap { [($0.peerId, $0.remote), ($0.fromPeerId, $0.fromRemote), ($0.toPeerId, $0.toRemote)] })
        for event in fresh {
            for id in [event.peerId, event.fromPeerId, event.toPeerId].compactMap(\.self) { bump(id) }
        }
        // A status change patches its row; only a roster change reads the list
        // again, once per burst. Since #820 a read fans out to every machine on
        // home, so per-event reloads spent the tunnel budget (429s).
        let lifecycle = fresh.filter(\.isLifecycle)
        if lifecycle.map(patchRoster).contains(true) {
            scheduleRosterReload()
        } else if !lifecycle.isEmpty, rosterReadInFlight {
            // A patch landed during a read whose answer may predate it.
            rosterReadQueued = true
        }
        if jobsVisible, fresh.contains(where: { $0.type == "job_state_changed" }) { Task { await reloadJobs() } }
        // An ack closes an ask; a peer starting or ending a turn moves it along.
        if fresh.contains(where: { $0.type == "ack" || $0.isLifecycle }) { Task { await reconcileSentAsks() } }
        // Inbox events carry no text; the items are read from /inbox.
        let projection: Set<String> = ["ack", "conversation_item", "activity_item"]
        if fresh.contains(where: { $0.type.hasPrefix("inbox_") || projection.contains($0.type) }) {
            Task {
                await reloadInbox()
                await reloadConversations()
            }
        }
    }

    /// Keyed by the bare id: home names an agent elsewhere by its remote one.
    private func bump(_ id: String) {
        activity[remoteKeys[id]?.peerId ?? id, default: 0] += 1
    }

    private func bumpAll() {
        for peer in peers { activity[peer.peerId, default: 0] += 1 }
    }

    /// Show an item in its one home conversation (an Inbox tap, a notification):
    /// the Conversation tab switches to its peer and centres it.
    nonisolated struct FocusRequest: Equatable {
        /// Nil: the item's home is whatever conversation the daemon puts it in.
        var peer: String?
        var itemId: String?
    }

    var focusRequest: FocusRequest?

    /// The Talking to picker's rows (Every agent first), from the daemon.
    private(set) var conversations: [ConversationSummary] = []
    /// The daemon takes Forward on its front door (it says so on GET /conversations).
    private(set) var canForward = false

    func reloadConversations() async {
        guard let list = try? await service?.conversations() else { return }
        apply(list)
    }

    private func apply(_ list: ConversationList) {
        // Only on a change: every message's menu reads these, and an
        // @Observable set redraws its readers even when the value is the same.
        learn(list.conversations.map { ($0.peer, $0.remote) })
        if conversations != list.conversations { conversations = list.conversations }
        if canForward != list.canForward { canForward = list.canForward }
    }

    /// Forwards an item to an agent with a note (daemon #753). Reuse `key`
    /// on a retry. An open ask you held leaves Needs you: it is theirs now.
    func forward(_ itemId: String, to peerId: String, note: String, key: String) async throws -> ConversationSent {
        guard let service else { throw MeshError.server(status: 0, message: "Not connected") }
        let post = ConversationPost(
            text: note.trimmingCharacters(in: .whitespacesAndNewlines), to: try address(id: peerId), forward: itemId,
            idempotencyKey: key)
        let sent = try await Blip.ride { try await service.postConversation(post) }
        activity[peerId, default: 0] += 1
        await reloadInbox()
        return sent
    }

    /// A page of a conversation at a zoom, straight from the daemon's projection.
    func conversationPage(peer: String, zoom: Zoom, types: [ActivityType] = [], cursor: ConversationCursor) async throws
        -> ConversationPage
    {
        guard let service else { throw MeshError.server(status: 0, message: "Not connected") }
        let page = try await service.conversation(peer: peer, zoom: zoom, types: types, cursor: cursor, limit: 50)
        learn(
            page.items.flatMap { [($0.peer, $0.remote), ($0.from.peerId, $0.from.remote), ($0.to?.peerId, $0.to?.remote)] }
                + page.openAsks.map { ($0.peer, $0.remote) })
        return page
    }

    func reloadInbox() async {
        guard let items = try? await service?.inbox() else { return }
        let before = Set(inboxItems.map(\.id))
        learn(items.map { ($0.fromPeerId, $0.fromRemote) })
        inboxItems = items
        for item in items where !before.contains(item.id) {
            if let id = item.fromPeerId { bump(id) }
        }
    }

    /// Applies a lifecycle event to the rows: true when the roster itself
    /// changed (or the row is unknown) and the list must be read again.
    /// One rule with the web: a status event patches the row it names; a
    /// roster event, or a status event for no listed row, reads the list
    /// again (coalesced); a notice changes nothing.
    private func patchRoster(_ event: MeshEvent) -> Bool {
        switch event.type {
        case "peer_status", "peer_offline", "status_change", "peer_online":
            let raw = event.type == "peer_offline" ? "offline" : event.status ?? event.newStatus
            let status = raw.flatMap(Peer.Status.init(rawValue:))
            // peer_online without a status (daemons before it carries one) is a roster change.
            if event.type == "peer_online" && status == nil { return true }
            guard status != nil || event.turnState != nil, let index = rosterIndex(for: event) else { return true }
            if let status, peers[index].status != status { peers[index].status = status }
            // A daemon before #879 sends no turn_state: keep what the row has.
            if let turn = event.turnState, peers[index].turnState != turn { peers[index].turnState = turn }
            peers[index].lastSeen = event.timestamp
            return false
        case "peer_reaped", "peer_renamed", "peer_updated":
            return true
        default:
            // Notices (peer_contradiction, peer_not_addressable,
            // peer_restart_offline_ignored, offline_peer_still_has_runtime_evidence)
            // and any other type change no row, as on the web (#883).
            return false
        }
    }

    /// The listed row an event names: another machine's by its remote{}
    /// (machine and peer_id), home's by peer_id.
    private func rosterIndex(for event: MeshEvent) -> Int? {
        if let ref = event.remote {
            return peers.firstIndex { $0.peerId == ref.peerId && $0.machineId == ref.machine }
        }
        guard let id = event.peerId else { return nil }
        return peers.firstIndex { $0.peerId == id && $0.machineId == nil }
    }

    /// One read for a burst of roster changes, however many events it holds.
    /// As the web coalesces it (#883): a 250 ms debounce, one read in flight
    /// and at most one queued behind it, so a burst costs at most two reads.
    private var rosterReloadPending = false
    private var rosterReadInFlight = false
    private var rosterReadQueued = false

    private func scheduleRosterReload() {
        if rosterReadInFlight {
            rosterReadQueued = true
            return
        }
        guard !rosterReloadPending else { return }
        rosterReloadPending = true
        Task {
            try? await Task.sleep(for: .milliseconds(250))
            rosterReloadPending = false
            rosterReadInFlight = true
            await reloadPeers()
            rosterReadInFlight = false
            if rosterReadQueued {
                rosterReadQueued = false
                scheduleRosterReload()
            }
        }
    }

    private func reloadPeers() async {
        guard let service else { return }
        let read = startPeersRead()
        if let peers = try? await loadPeers(service) { apply(peers: peers, read: read) }
    }

    /// Agent reads overlap (a refresh, a lifecycle event, a spawn): each is
    /// numbered as it starts, and only an answer newer than the one shown
    /// replaces it. A failed read changes nothing (as the web, #873).
    private var peersReadsStarted = 0
    private var peersReadShown = 0
    /// Agents has had an answer: before it, the list says it is reading.
    private(set) var hasReadPeers = false

    private func startPeersRead() -> Int {
        peersReadsStarted += 1
        return peersReadsStarted
    }

    private func apply(peers: [Peer], read: Int) {
        guard read > peersReadShown else { return }
        peersReadShown = read
        peersError = nil
        self.peers = peers
        if !hasReadPeers { hasReadPeers = true }
    }

    // MARK: Machines (rfcs/machines.md)

    /// The owner's online machines, home first.
    private(set) var machines: [Machine] = []
    /// Set while the home machine is offline: the online ones, to show instead.
    private(set) var homeOffline: HomeOffline?

    var homeMachine: Machine? { machines.first(where: \.isHome) }
    /// Machines whose agents could not be read on the last load (not offline):
    /// their agents show as last read.
    private(set) var unreadMachines: [String] = []
    /// The web's sentence for them.
    var unreadMachinesText: String? {
        unreadMachines.isEmpty
            ? nil : "Could not read the agents on \(unreadMachines.joinedWithAnd) just now; they show as last read."
    }
    /// Rows name their machine only when there is more than one.
    /// Only once the relay has named home: a relay without the registry
    /// lists bare daemons, and home's agents are then simply the agents.
    var showsMachines: Bool { (homeMachine != nil || homeOffline != nil) && machines.count > 1 }
    /// Where a spawn can go. With home named: the machines that say they
    /// can spawn, and those too old to say (no capabilities), whose own spawn
    /// config decides. With home unknown there is one machine, where
    /// untargeted requests land, as the web spawns there.
    var spawnMachines: [Machine] {
        guard homeMachine != nil || homeOffline != nil else {
            // Named for sentences such as "Spawn is disabled on X.": the one
            // daemon the relay lists, else this machine.
            return [Machine(id: machines.count == 1 ? machines[0].id : "this machine", kind: nil, home: true)]
        }
        return machines.filter { $0.canSpawn || ($0.capabilities ?? [:]).isEmpty }
    }

    /// An agent on a machine other than home: what acts on that machine
    /// (nudge, share links) is not offered, as on the web.
    func isRemote(_ peer: Peer) -> Bool { peer.machineId != nil && peer.machineId != homeMachine?.id }

    /// Where an agent runs: its machine, else home.
    /// Never the row's own `machine` (a hostname, not a machine id): with
    /// home unknown there is one machine and no name for it.
    func machineName(_ peer: Peer) -> String? { peer.machineId ?? homeMachine?.id }

    /// Where the front door sends to reach an agent, one path for all: the
    /// address its row gives. A home agent from an older daemon's row (no
    /// address) is sent to by its id; one on another machine falls back to a
    /// record's `remote.address`. Never built here and never home's `remote:`
    /// key: with neither, it is unknown (nil).
    func address(_ peer: Peer) -> String? {
        if let address = peer.address { return address }
        guard isRemote(peer) else { return peer.peerId }
        return remoteKeys.values.first { $0.peerId == peer.peerId && $0.machine == peer.machineId }?.address
    }

    /// Home's stream does not carry chat from another machine: while an
    /// agent there is open, follow that machine's stream for its events, as the
    /// web does. Each (re)open counts as activity, so a gap is re-read.
    func follow(_ peer: Peer) async {
        guard isRemote(peer), let machine = peer.machineId, let service else { return }
        let generation = connectionGeneration
        var cursor: String?
        var backoff: Double = 1
        while !Task.isCancelled, generation == connectionGeneration {
            do {
                activity[peer.peerId, default: 0] += 1
                for try await event in service.eventStream(since: cursor, machine: machine) {
                    guard generation == connectionGeneration else { return }
                    cursor = event.id
                    if event.type == "runtime_activity" {
                        ingestCommandActivity([event], machine: machine, generation: generation)
                    } else if [event.peerId, event.fromPeerId, event.toPeerId].contains(peer.peerId) {
                        activity[peer.peerId, default: 0] += 1
                    }
                    backoff = 1
                }
            } catch is CancellationError { return } catch {
                guard generation == connectionGeneration else { return }
                activityAuthorizationFailed(error, generation: generation)
                if case MeshError.unauthorized = error { return }
                log.error("\(machine, privacy: .public) stream dropped: \(error.localizedDescription, privacy: .public)")
            }
            try? await Task.sleep(for: .seconds(backoff))
            backoff = min(backoff * 2, 8)
        }
    }

    /// How the web names an agent in a sentence: `@name`, and `@machine`
    /// after it for one on another machine. Never its peer_id.
    func handle(_ peer: Peer) -> String {
        // Another machine's agent: its remote_name as given (a direct read);
        // home's all-machines rows already name it name@machine.
        guard isRemote(peer), let remote = peer.remoteName?.nilIfEmpty else { return "@\(peer.wireName)" }
        return "@\(remote)"
    }

    /// The same for any id: a loaded agent's handle; else the name home
    /// recorded, with `@machine` when the record's remote{} says it is on
    /// another machine; with no name, "an agent on <machine>" or "an agent".
    /// Never a peer_id.
    func handle(id: String) -> String {
        if let peer = peer(id: id) { return handle(peer) }
        let named = recordedName(id)
        guard let ref = remoteKeys[id] else { return named.map { "@\($0)" } ?? "an agent" }
        guard let named else { return "an agent on \(ref.machine)" }
        // Home records a remote agent as name@machine; remote{} names the machine.
        let suffix = "@\(ref.machine)"
        return "@\(named.hasSuffix(suffix) ? String(named.dropLast(suffix.count)) : named)\(suffix)"
    }

    /// The name home recorded for a key: its conversation row's, else an
    /// item's. Never a remote: id.
    private func recordedName(_ id: String) -> String? {
        let row = conversations.first { $0.peer == id }?.displayName.nilIfEmpty
        let named = row ?? inboxItems.first { $0.fromPeerId == id }?.from.nilIfEmpty
        return named?.hasPrefix("remote:") == true ? nil : named
    }

    /// What to call whoever a conversation key names, as the web does: the
    /// loaded agent's current name, else the name home recorded; with
    /// neither (the daemon leaves the name empty), "an agent on <machine>"
    /// from remote{}, else "an agent". Never an id.
    func name(key: String, recorded: String?, label: String? = nil) -> String {
        if let peer = peer(id: key) { return name(peer) }
        if let label = label?.nilIfEmpty { return label }
        if let recorded = recorded?.nilIfEmpty, !recorded.hasPrefix("remote:") { return recorded }
        if let ref = remoteKeys[key] { return "an agent on \(ref.machine)" }
        return "an agent"
    }

    /// What to send to for an id from any record: never home's `remote:`
    /// key, which home refuses as `to`, but the address it stands for.
    func address(id: String) throws -> String {
        if let peer = peer(id: id) {
            guard let address = address(peer) else { throw MeshError.unaddressable(handle(peer)) }
            return address
        }
        if let ref = remoteKeys[id] {
            guard let address = ref.address else { throw MeshError.unaddressable(handle(id: id)) }
            return address
        }
        return id
    }

    /// Every online machine's agents: home's, then each other machine's, read
    /// through the tunnel with its name. A relay without the registry names no
    /// home, and its tunnel picks any daemon, so only home is read then.
    private func loadPeers(_ service: any MeshService) async throws -> [Peer] {
        if let list = try? await service.machines() { machines = list }
        var all: [Peer] = []
        do {
            // One read lists every machine's agents, as the web lists them
            // (#820): names, labels and addresses as home gives them.
            if let every = try await service.everyPeer() {
                homeOffline = nil
                if unreadMachines != every.partial { unreadMachines = every.partial }
                // An unreadable machine keeps its last rows, and the banner says so.
                let kept = peers.filter { $0.machineId.map(every.partial.contains) ?? false }
                var seen = Set<String>()
                return (every.peers + kept).filter { seen.insert($0.peerId).inserted }
            }
            // A daemon before #820: its own rows, then each machine's below.
            all = try await service.peers()
            homeOffline = nil
        } catch let offline as HomeOffline {
            // Home unreachable: each online machine is read directly below.
            homeOffline = offline
            if machines.isEmpty { machines = offline.machines }
        }
        var unread: [String] = []
        if homeMachine != nil || homeOffline != nil {
            for machine in machines where !machine.isHome {
                do {
                    all += try await service.peers(machine: machine.id)
                } catch MeshError.machineOffline {
                    // Gone: its agents go with it.
                } catch {
                    // A read that failed any other way keeps what was last read, and says so.
                    unread.append(machine.id)
                    all += peers.filter { $0.machineId == machine.id }
                }
            }
        }
        if unreadMachines != unread { unreadMachines = unread }
        if all.isEmpty, let homeOffline { throw homeOffline }
        var seen = Set<String>()
        return all.filter { seen.insert($0.peerId).inserted }
    }

    /// What a machine lets you spawn.
    func spawnConfig(_ machine: Machine) async throws -> SpawnConfig {
        guard let service else { throw MeshError.noDaemon }
        return try await service.spawnConfig(machine: machine.isHome ? nil : machine.id)
    }

    /// Starts an agent on a machine; it appears in Agents once it registers.
    func spawn(_ request: SpawnRequest, on machine: Machine) async throws -> String? {
        guard let service else { throw MeshError.noDaemon }
        let name = try await service.spawn(request, machine: machine.isHome ? nil : machine.id)
        Task {
            try? await Task.sleep(for: .seconds(2))
            await reloadPeers()
        }
        return name
    }

    func reloadJobs() async {
        try? await loadJobs()
    }

    private func loadJobsIfVisible() async throws {
        if jobsVisible { try await loadJobs() }
    }

    /// First pages of each group. An older daemon answers the first request with
    /// the complete list, which is split locally the same way.
    private func loadJobs() async throws {
        guard let service else { return }
        jobsGeneration += 1
        let generation = jobsGeneration
        let request = jobPages.beginRefresh()
        jobsLoading = true
        defer { if generation == jobsGeneration { jobsLoading = false } }
        do {
            let first = try await service.jobs(group: .active, cursor: nil)
            if !first.paged {
                guard generation == jobsGeneration else { return }
                let pages = Dictionary(
                    uniqueKeysWithValues: JobGroup.allCases.map { group in
                        (
                            group,
                            JobsPage(
                                work: first.work.filter(group.contains), recurring: group == .active ? first.recurring : [],
                                nextCursor: nil, paged: false)
                        )
                    })
                guard jobPages.receive(pages, for: request) else { return }
            } else {
                async let attention = service.jobs(group: .attention, cursor: nil)
                async let closed = service.jobs(group: .closed, cursor: nil)
                let (needsLook, recent) = try await (attention, closed)
                guard generation == jobsGeneration else { return }
                guard jobPages.receive([.active: first, .attention: needsLook, .closed: recent], for: request) else { return }
            }
            jobsReadAt = .now
            jobsError = nil
        } catch {
            if generation == jobsGeneration, !Task.isCancelled { jobsError = error.localizedDescription }
            throw error
        }
    }

    func jobRuns(calendarId: String, cursor: String?) async throws -> JobRunsPage {
        guard let service else { throw MeshError.noDaemon }
        return try await service.jobRuns(calendarId: calendarId, cursor: cursor)
    }

    func jobStatus(id: String) async throws -> JobStatus {
        guard let service else { throw MeshError.noDaemon }
        return try await service.jobStatus(id: id)
    }

    func jobResult(id: String) async throws -> JobResult {
        guard let service else { throw MeshError.noDaemon }
        return try await service.jobResult(id: id)
    }

    func recurringJob(id: String) async throws -> RecurringJob {
        guard let service else { throw MeshError.noDaemon }
        return try await service.recurringJob(id: id)
    }

    func hasMoreJobs(_ group: JobGroup) -> Bool { jobPages.next(group) != nil }

    /// Pages stay within their daemon-owned group; no totals are inferred.
    func loadMoreJobs(_ group: JobGroup) async {
        guard let service, let request = jobPages.next(group) else { return }
        let generation = jobsGeneration
        do {
            let page = try await service.jobs(group: group, cursor: request.cursor)
            guard generation == jobsGeneration, jobPages.append(page, for: request) else { return }
            jobsError = nil
        } catch {
            if generation == jobsGeneration, !Task.isCancelled { jobsError = error.localizedDescription }
        }
    }

    // MARK: Actions

    func answer(_ item: NeedsYou, optionId: String? = nil, outcome: String? = nil, text: String? = nil) async {
        guard let service else { return }
        answering.insert(item.correlationId)
        defer { answering.remove(item.correlationId) }
        do {
            if let itemId = item.itemId, item.question == nil, let text {
                // A plain ask: the inbox reply acks it and marks it replied everywhere.
                try await service.reply(itemId: itemId, text: text, optionId: nil)
            } else {
                try await service.answer(correlationId: item.correlationId, optionId: optionId, outcome: outcome, text: text)
            }
            close(item.correlationId)
            record(answer: item, text: text, optionId: optionId, outcome: outcome)
        } catch {
            lastError = error.localizedDescription
        }
    }

    /// Your answer as your own message in the agent's thread, linked to its question.
    private func record(answer item: NeedsYou, text: String?, optionId: String?, outcome: String?) {
        // Sent rows are keyed by the bare id, as `send` keys them.
        guard let peerId = item.fromPeerId.map({ remoteKeys[$0]?.peerId ?? $0 }) else { return }
        let shown =
            text
            ?? item.options.first { $0.id == optionId }?.title
            ?? (outcome == "denied" ? "Denied" : item.isApproval ? "Allowed" : nil)
        guard let shown, !shown.isEmpty else { return }
        sentAsks.append(
            SentAsk(
                correlationId: "answer-\(item.correlationId)", peerId: peerId, text: shown, sentAt: .now, closed: true,
                // Its own id: two answers to one ask must not share a row id.
                localId: UUID().uuidString, answers: item.correlationId, question: item.text))
        saveSent()
    }

    /// Optimistically closes an ask; the ack event and the inbox reload confirm.
    private func close(_ correlationId: String) {
        for index in inboxItems.indices where inboxItems[index].correlationId == correlationId && inboxItems[index].kind == "ask" {
            inboxItems[index].replied = true
            inboxItems[index].read = true
        }
        merge(
            [
                MeshEvent(
                    id: "local-ack-\(correlationId)", type: "ack", timestamp: ISO8601DateFormatter().string(from: .now),
                    correlationId: correlationId)
            ], generation: connectionGeneration, advanceCursor: false)
    }

    /// Answers by correlation id, for notification actions that arrive before
    /// the inbox has loaded.
    func answer(correlationId: String, optionId: String?, outcome: String?, text: String?) async {
        let item = needsYou.first { $0.correlationId == correlationId } ?? NeedsYou(correlationId: correlationId, from: "", text: "")
        await answer(item, optionId: optionId, outcome: outcome, text: text)
    }

    func markRead(_ item: InboxItem) async {
        guard let service, !item.read else { return }
        if let index = inboxItems.firstIndex(where: { $0.id == item.id }) { inboxItems[index].read = true }
        do {
            try await service.markRead(itemId: item.id)
        } catch {
            log.error("mark read failed: \(error.localizedDescription, privacy: .public)")
        }
    }

    /// Marks read the replies and notes a peer sent the human: they are in its
    /// thread, so opening the thread reads them (on every surface).
    func markRead(from peer: Peer) async {
        let shown = inboxItems.filter {
            !$0.read && ($0.kind == "answer" || $0.kind == "notify") && self.peer(for: $0)?.peerId == peer.peerId
        }
        for item in shown { await markRead(item) }
    }

    /// Replies through the inbox, for notification actions: the daemon acks or
    /// answers the ask behind the item and marks it replied on every surface.
    func reply(itemId: String, text: String, optionId: String? = nil) async {
        guard let service else { return }
        do {
            try await service.reply(itemId: itemId, text: text, optionId: optionId)
            await reloadInbox()
        } catch {
            lastError = error.localizedDescription
        }
    }

    /// A notification was opened: mark it read and go to the conversation it belongs to.
    func open(itemId: String) async {
        if !inboxItems.contains(where: { $0.id == itemId }) { await reloadInbox() }
        guard let item = inboxItems.first(where: { $0.id == itemId }) else {
            route = .inbox
            return
        }
        await markRead(item)
        route = item.needsReply ? .inbox : peer(for: item).map { .conversation(peerId: $0.peerId) } ?? .inbox
    }

    /// What a send needs to be tried again, kept while the app runs, with
    /// the files already uploaded (Uploads: a retry uploads only the rest).
    private struct Outgoing {
        var text: String
        var attachments: [PendingAttachment]
        var inReplyTo: String?
        var uploaded: [UUID: AttachmentRef] = [:]
    }
    private var outbox: [String: Outgoing] = [:]

    /// Sends as the human. The message shows in the thread at once and is
    /// delivered in the background, riding through a relay blip; if it still
    /// cannot get through it says so, with a retry. Every send is an ask
    /// (daemon #753), remembered until its reply arrives.
    func send(_ text: String, to peer: Peer, attachments: [PendingAttachment] = [], inReplyTo: String? = nil) {
        let localId = UUID().uuidString
        let shown = ([text] + attachments.map { "[Attachment: \($0.filename)]" }).filter { !$0.isEmpty }.joined(separator: "\n")
        sentAsks.append(
            SentAsk(
                correlationId: "local-\(localId)", peerId: peer.peerId, text: shown, sentAt: .now,
                localId: localId, delivery: .sending, inReplyTo: inReplyTo))
        saveSent()
        outbox[localId] = Outgoing(text: text, attachments: attachments, inReplyTo: inReplyTo)
        activity[peer.peerId, default: 0] += 1
        Task { await deliver(localId, to: peer) }
    }

    nonisolated enum SendRecovery { case unavailable, review, retry }

    /// Resolve against the current stored record, never the row snapshot a tap carried.
    /// A saved display copy is not the original text/files held by Outgoing.
    func sendRecovery(_ localId: String?) -> SendRecovery {
        guard let localId, !localId.isEmpty,
            let current = sentAsks.first(where: { $0.localId == localId }),
            current.answers == nil, current.delivery == .failed
        else { return .unavailable }
        return outbox[localId] == nil ? .review : .retry
    }

    /// Read-only recovery evidence; opening it cannot deliver, answer, or change a draft.
    func savedSendReview(_ localId: String?) -> (details: String, copy: String)? {
        guard sendRecovery(localId) == .review,
            let current = sentAsks.first(where: { $0.localId == localId })
        else { return nil }
        let details = """
            Delivery not confirmed
            This message may already have arrived. Sending it again could duplicate the instruction.

            Saved display copy
            \(current.text)

            Files are not recovered
            Original files and upload state are not available here. Recheck the text and select files again if you choose to send another message. Attachment labels are only saved text.

            Recorded destination peer ID: \(current.peerId)
            Recorded reply reference: \(current.inReplyTo ?? "None")
            Original machine, relay, account and session: Not recorded
            Recorded detail: \(current.step ?? "None")

            Copying does not send or answer anything. Before sending elsewhere, check the recipient, machine and whether the composer says “Reply to” an open question. A current recipient lookup does not prove the original destination.
            """
        return (details, current.text)
    }

    /// Existing in-process retry only. Failed delivery is not proof it never arrived.
    func retry(_ sent: SentAsk) {
        guard sendRecovery(sent.localId) == .retry, let localId = sent.localId,
            let current = sentAsks.first(where: { $0.localId == localId }),
            let peer = peer(id: current.peerId)
        else { return }
        update(localId) {
            $0.delivery = .sending
            $0.step = nil
        }
        Task { await deliver(localId, to: peer) }
    }

    private func deliver(_ localId: String, to peer: Peer) async {
        guard let service, let pending = outbox[localId] else { return }
        do {
            var text = pending.text
            // Each file goes up on its own, then one message carries them all,
            // as the dashboard sends them. The bubble says which one is going
            // up, and which one failed.
            let refs = try await Uploads.refs(
                pending.attachments, key: \.id, done: { self.outbox[localId]?.uploaded[$0] },
                starting: { number, count in self.update(localId) { $0.step = "Uploading \(number) of \(count)…" } },
                upload: { file in
                    try await Blip.ride {
                        try await service.upload(file.data, filename: file.filename, contentType: file.contentType)
                    }
                },
                landed: { id, ref in self.outbox[localId]?.uploaded[id] = ref })
            for ref in refs {
                // The daemon's convention: the agent reads the path.
                if let path = ref.path { text = text.isEmpty ? "[Attachment: \(path)]" : "\(text)\n[Attachment: \(path)]" }
            }
            // The front door, as the human on this phone (surface "ios"). The
            // local id is the idempotency key, so a retry never sends twice.
            guard let to = address(peer) else { throw MeshError.unaddressable(handle(peer)) }
            update(localId) { $0.step = nil }
            let post = ConversationPost(
                text: text, to: to, inReplyTo: pending.inReplyTo, idempotencyKey: localId, attachments: refs)
            let result: SendResult
            do {
                let sent = try await Blip.ride { try await service.postConversation(post) }
                result = SendResult(correlationId: sent.correlationId, answered: sent.answered)
            } catch is ConversationUnsupported {
                // A daemon from before the front door.
                result = try await Blip.ride {
                    try await service.send(text, to: peer.peerId, mode: .ask, attachments: refs, inReplyTo: pending.inReplyTo)
                }
            }
            outbox[localId] = nil
            // A reply to one of its open asks answered that ask (daemon #734):
            // it is your answer, linked to the question, not a new ask to wait on.
            let answered = result.answered != nil ? result.correlationId : nil
            update(localId) {
                $0.delivery = nil
                $0.step = nil
                $0.text = text
                if let answered {
                    $0.closed = true
                    $0.answers = answered
                    $0.question = inboxItems.first { $0.correlationId == answered }?.text
                } else if let cid = result.correlationId {
                    $0.correlationId = cid
                }
            }
            if let answered { close(answered) }
            sent += 1
            // One look once the daemon has had a moment to hand it over; after
            // that, the peer's own status events move it along.
            if answered == nil {
                try? await Task.sleep(for: .seconds(2))
                await reconcileSentAsks()
            }
        } catch {
            log.error("send failed: \((error as? Uploads.Failed)?.description ?? error.localizedDescription, privacy: .public)")
            // Nowhere to send, or the daemon's own reason: say it, as the web
            // does. A network blip only marks the message for retry.
            if case MeshError.unaddressable = error {
                lastError = error.localizedDescription
            } else if let said = (error as? MeshError)?.said {
                lastError = said
            }
            update(localId) {
                $0.delivery = .failed
                $0.step = (error as? Uploads.Failed)?.description
            }
            failedSends += 1
        }
        activity[peer.peerId, default: 0] += 1
    }

    /// Bumps on each delivered and each failed send, for haptics.
    private(set) var sent = 0
    private(set) var failedSends = 0

    private func update(_ localId: String, _ change: (inout SentAsk) -> Void) {
        guard let index = sentAsks.firstIndex(where: { $0.localId == localId }) else { return }
        change(&sentAsks[index])
        saveSent()
    }

    /// The newest messages the human sent this peer, with bodies (cached).
    /// The human's messages to an agent, from any surface, for its thread:
    /// one read of the Direct conversation, whose items carry their `text`
    /// (daemon v0.22.0, up to 8 KB). Only an older daemon's cut excerpt is
    /// read again, by id, once (#876: this was 30 body reads per open, on
    /// the tunnel budget the web shares).
    func loadHumanMessages(for peer: Peer) async {
        guard let service, let key = conversationKey(peer),
            let page = try? await service.conversation(peer: key, zoom: .direct, types: [], cursor: .newest, limit: 50)
        else { return }
        let human = page.items.filter(\.isFromHuman)
        for item in human where item.text == nil && item.excerpt.hasSuffix("…") && itemBodies[item.id] == nil {
            if let body = try? await service.itemBody(id: item.id), !body.isEmpty { itemBodies[item.id] = body }
        }
        humanMessages[peer.peerId] = human.map { item in
            var message = PeerMessage(
                messageId: item.messageId ?? item.id, kind: item.kind == .ask ? "ask" : "notify", from: item.from.name,
                fromPeerId: item.from.peerId,
                correlationId: item.correlationId, createdAt: item.createdAt, body: itemBodies[item.id] ?? item.text ?? item.excerpt)
            message.fromRole = "human"
            message.inReplyTo = item.inReplyTo
            return message
        }
    }

    /// The key home files an agent's conversation under: its id at home, the
    /// `remote:` key it learned for one on another machine.
    private func conversationKey(_ peer: Peer) -> String? {
        guard isRemote(peer) else { return peer.peerId }
        return remoteKeys.first { $0.value.peerId == peer.peerId && $0.value.machine == peer.machineId }?.key
    }

    /// A message's own text by id, once read (`loadMessageTexts`).
    /// Full texts of conversation items the daemon cut to an excerpt, pulled
    /// on Show all, by item id.
    private(set) var itemBodies: [String: String] = [:]

    /// What a conversation bubble shows: the full text once pulled, else the
    /// body the daemon sent (`text`), else its excerpt (an older daemon).
    func body(of item: ConversationItem) -> String { itemBodies[item.id] ?? item.text ?? item.excerpt }

    /// More than the bubble holds, pullable by id, as the web's "show all":
    /// the daemon says the text was cut, or an older daemon sent only an
    /// excerpt that ends in "…" (conversation.ExcerptLen).
    func isCut(_ item: ConversationItem) -> Bool {
        guard itemBodies[item.id] == nil, item.id.hasPrefix("inb-") || item.id.hasPrefix("msg-") else { return false }
        return item.textCut == true || (item.text == nil && item.excerpt.hasSuffix("…"))
    }

    /// Pulls a cut item's full text (on tap, never up front).
    func expand(_ item: ConversationItem) async throws {
        guard let service else { throw MeshError.noDaemon }
        if let text = try await service.itemBody(id: item.id), !text.isEmpty { itemBodies[item.id] = text }
    }

    func messageText(_ id: String) -> String? {
        messageBodies[id].map { MessageEnvelope.make(sender: .terminal, kind: .message, body: $0).body }
    }

    /// Reads the text behind nudged turns: a pull delivery puts only a pointer
    /// in the agent's session, and the daemon keeps the message by id.
    func loadMessageTexts(for turns: [TranscriptTurn], peer: Peer) async {
        guard let service else { return }
        let ids = turns.compactMap(\.envelope).filter { $0.nudged && $0.verified }.compactMap(\.messageId)
            .filter { messageBodies[$0] == nil }
        for id in Set(ids).prefix(20) {
            if let body = try? await service.messageBody(id: id, peerId: peer.peerId) { messageBodies[id] = body }
        }
    }

    var saveCopyHomeTarget: SaveCopyHomeTarget? {
        guard connection == .live, let service else { return nil }
        return SaveCopyHomeTarget.resolve(
            connection: connectionGeneration, route: service.boundAttachmentHomeRoute,
            machines: machines, homeOffline: homeOffline != nil)
    }

    func readSaveCopy(_ key: SaveCopyKey, currentKey: @MainActor () -> SaveCopyKey?) async throws -> BoundAttachmentFile {
        guard let service, let target = saveCopyHomeTarget,
            let id = key.reference.attachmentId, let binding = key.reference.localOpenBinding
        else { throw SaveCopyReadError.homeUnavailable }
        return try await SaveCopyHomeRead.perform(
            key: key, target: target, currentKey: currentKey,
            currentTarget: { self.saveCopyHomeTarget },
            registry: { try await service.machines() },
            download: { try await service.boundAttachment(id: id, binding: binding) })
    }

    func recallMachine(for peer: Peer) -> RecallMachine {
        if let machine = peer.machineId, machine != homeMachine?.id { return .remote(machine) }
        return .home
    }

    func recall(for peer: Peer, machine: RecallMachine, query: String?, binding: RecallBinding?) async throws -> PeerRecallPage {
        guard let service else { throw RecallFailure.unavailable }
        guard peers.contains(where: { $0.peerId == peer.peerId && $0.machineId == peer.machineId }),
            recallMachine(for: peer) == machine
        else { throw RecallFailure.scopeChanged }
        let generation = connectionGeneration
        let response = try await RecallConnectionRead.perform(
            generation: generation, currentGeneration: { [weak self] in self?.connectionGeneration ?? .max },
            operation: {
                if let query {
                    return try await service.searchPeerTimeline(
                        peerId: peer.peerId, query: query, sessionId: binding?.runtime, machine: machine)
                }
                return try await service.peerTimeline(peerId: peer.peerId, sessionId: nil, machine: machine)
            })
        guard response.sessionId == nil || response.sessionId == binding?.runtime,
            query == nil ? response.items != nil : response.results != nil,
            peers.contains(where: { $0.peerId == peer.peerId && $0.machineId == peer.machineId })
        else { throw RecallFailure.scopeChanged }
        try response.validate(peerId: peer.peerId, binding: binding, query: query)
        return response
    }

    /// A page of a peer's conversation by peer_id; `before` pages back.
    func transcript(for peer: Peer, before: String? = nil) async throws -> TranscriptPage {
        guard let service else { return TranscriptPage(turns: [], nextBefore: nil, repowireSessionId: nil) }
        let generation = connectionGeneration
        do {
            return try await ActivityReadGuard.read(
                generation: generation, currentGeneration: { [weak self] in self?.connectionGeneration ?? .max },
                operation: { try await service.transcript(peerId: peer.peerId, limit: 50, before: before, machine: peer.machineId) })
        } catch {
            activityAuthorizationFailed(error, generation: generation)
            throw error
        }
    }

    /// Answers the relay's possession challenge for this device's token.
    func verifyDevice(nonce: String) async {
        guard let service, let pushToken else { return }
        do {
            try await service.verifyDevice(token: pushToken, nonce: nonce)
        } catch {
            log.error("push verification failed: \(error.localizedDescription, privacy: .public)")
        }
    }

    func register(token: String) async {
        pushToken = token
        guard let service else { return }
        #if DEBUG
            let environment = "sandbox"
        #else
            let environment = "production"
        #endif
        do {
            try await service.registerDevice(token: token, environment: environment, name: DeviceName.current)
        } catch {
            log.error("push registration failed: \(error.localizedDescription, privacy: .public)")
        }
    }
}

extension Peer.Status {
    fileprivate var rank: Int {
        switch self {
        case .online: 2
        case .busy: 3
        case .offline: 4
        }
    }
}

extension Peer {
    /// 0 working, 1 waiting for input, then the status rank.
    fileprivate var activityRank: Int {
        if isWorking { return 0 }
        if turnState == "awaiting_input" { return 1 }
        return status.rank
    }
}
