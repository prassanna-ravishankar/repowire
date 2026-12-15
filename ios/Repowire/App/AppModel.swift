import Foundation
import Network
import OSLog
import Observation
import RepowireKit

/// App state. Owns the mesh service, follows the daemon's event stream, and
/// keeps what the two screens read: the agents, the conversation rows with
/// their counts, and what is on its way out. Every conversation's content is
/// the daemon's projection (`GET /conversation`), read by the Chat screen.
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
        /// The relay refused the key it once took (a 401): rotated, or
        /// revoked. Nothing retries; the human enters a new key.
        case keyRejected
    }

    /// A message on its way to an agent, shown at the end of its thread until
    /// the daemon's own record of it arrives.
    nonisolated struct Outgoing: Identifiable, Equatable {
        nonisolated enum State: Equatable {
            case sending(step: String?)
            /// The daemon has it, as this item (nil: an older daemon named none).
            case accepted(itemId: String?)
            case failed(String)
        }

        var id = UUID().uuidString
        var peerId: String
        var text: String
        var attachments: [PendingAttachment]
        var inReplyTo: String?
        var state: State = .sending(step: nil)
        /// The daemon took it with a caveat: an uncertain delivery (#1431),
        /// shown until its record, which carries the same, replaces the row.
        var warning: String?
        var sentAt = Date.now
        /// Files already uploaded, so a retry sends only the rest.
        var uploaded: [UUID: AttachmentRef] = [:]

        /// What the bubble shows.
        var shown: String {
            ([text] + attachments.map { "[Attachment: \($0.filename)]" }).filter { !$0.isEmpty }.joined(separator: "\n")
        }
    }

    private(set) var phase: Phase = .onboarding
    private(set) var connection: Connection = .connecting
    private(set) var peers: [Peer] = []
    private(set) var peersError: String?
    /// Agents has had an answer: before it, the list says it is reading.
    private(set) var hasReadPeers = false
    /// Each conversation with its open asks and unread, Every agent first.
    private(set) var conversations: [ConversationSummary] = []
    /// The daemon has `mail`: Done closes a question without words, and your
    /// sends read sent, then read.
    private(set) var mail = false
    /// When the screens last matched the daemon. Failures keep the old data and this date.
    private(set) var lastUpdated: Date?
    /// Bumps when a conversation may have changed; the open thread reloads on it.
    private(set) var conversationSignal = 0
    /// Bumps per agent on each of its chat turn events, by peer_id.
    private(set) var turnSignal: [String: Int] = [:]
    /// Messages on their way out, oldest first.
    private(set) var outbox: [Outgoing] = []
    /// Asks being answered right now.
    private(set) var answering: Set<String> = []
    /// The agent the Chat shows. Nil: the orchestrator.
    var chatPeerId: String? {
        didSet { if chatPeerId != oldValue { UserDefaults.standard.set(chatPeerId, forKey: Keys.chatPeer) } }
    }
    /// Bumps to bring the Chat screen up (a notification tap, Simplified on an agent).
    private(set) var showChatRequest = 0
    /// The agent to open on the Agents tab, in its Expanded view (Expanded in Chat).
    private(set) var showAgentRequest: AgentRequest?
    var lastError: String?
    var chosenOrchestratorId: String? {
        didSet { UserDefaults.standard.set(chosenOrchestratorId, forKey: Keys.orchestrator) }
    }

    private(set) var connectionGeneration: UInt64 = 0
    private var readRetry = ReadRetry()
    private var retryTask: Task<Void, Never>?
    private let network = NWPathMonitor()
    private var eventCursor: String?
    private var service: (any MeshService)?
    private var streamTask: Task<Void, Never>?
    private var pushToken: String?
    private let store: CredentialStore
    private let fixtures: Bool
    private let log = Logger(subsystem: "io.repowire.app", category: "mesh")

    private enum Keys {
        static let orchestrator = "orchestrator.peerId"
        static let chatPeer = "chat.peerId"
    }

    /// `fixtures` serves `FixtureMesh` instead of a relay (previews, UI tests,
    /// design screenshots); `onboarding` starts at the connect screen.
    init(store: CredentialStore = CredentialStore(), fixtures: Bool = false, onboarding: Bool = false) {
        self.store = store
        self.fixtures = fixtures
        chosenOrchestratorId = UserDefaults.standard.string(forKey: Keys.orchestrator)
        chatPeerId = fixtures ? nil : UserDefaults.standard.string(forKey: Keys.chatPeer)
        // The network back: an owed read retries at once.
        network.pathUpdateHandler = { [weak self] path in
            guard path.status == .satisfied else { return }
            Task { @MainActor in self?.retryNow() }
        }
        network.start(queue: .main)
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

    /// The human's main contact: the one they picked, else the most available
    /// orchestrator. Found by role and kept by peer_id, never by name.
    var orchestrator: Peer? {
        let candidates = orchestratorCandidates
        if let id = chosenOrchestratorId, let chosen = candidates.first(where: { $0.peerId == id }) { return chosen }
        return candidates.first
    }

    /// The conversation key the Chat shows: the chosen agent, else the orchestrator.
    var chatKey: String? { chatPeerId ?? orchestrator?.peerId }

    var listedPeers: [Peer] { peers.filter(\.isListed).sorted(by: Self.rosterOrder) }

    /// The daemon's row for a conversation key.
    func conversation(_ key: String) -> ConversationSummary? { conversations.first { $0.peer == key } }

    /// Open asks waiting on the human, every conversation: the Every agent
    /// row's count, as the web's pill reads it.
    var needsYouCount: Int {
        if let all = conversations.first(where: \.isEveryAgent) { return all.openAsksCount }
        return conversations.reduce(0) { $0 + $1.openAsksCount }
    }

    /// Open asks waiting on the human outside the conversation shown.
    func needsYouElsewhere(than key: String?) -> Int {
        max(0, needsYouCount - (key.flatMap(conversation)?.openAsksCount ?? 0))
    }

    /// Unread outside the conversation shown.
    func unreadElsewhere(than key: String?) -> Int {
        let total = conversations.first(where: \.isEveryAgent)?.unreadCount ?? conversations.reduce(0) { $0 + $1.unreadCount }
        return max(0, total - (key.flatMap(conversation)?.unreadCount ?? 0))
    }

    /// The switcher's rows: conversations the daemon lists, then live agents
    /// without one yet. Who needs you first, then unread, then the roster's order.
    var switcherKeys: [String] {
        var keys = conversations.filter { !$0.isEveryAgent }.map(\.peer)
        for peer in listedPeers where peer.status != .offline && !keys.contains(where: { names($0, peer) }) {
            keys.append(peer.peerId)
        }
        let order = Dictionary(listedPeers.enumerated().map { ($1.peerId, $0) }, uniquingKeysWith: { first, _ in first })
        return keys.sorted { lhs, rhs in
            let left = conversation(lhs)
            let right = conversation(rhs)
            if (left?.openAsksCount ?? 0) != (right?.openAsksCount ?? 0) { return (left?.openAsksCount ?? 0) > (right?.openAsksCount ?? 0) }
            if (left?.unreadCount ?? 0) != (right?.unreadCount ?? 0) { return (left?.unreadCount ?? 0) > (right?.unreadCount ?? 0) }
            let leftOrch = peer(id: lhs)?.isOrchestrator == true
            let rightOrch = peer(id: rhs)?.isOrchestrator == true
            if leftOrch != rightOrch { return leftOrch }
            return (peer(id: lhs).flatMap { order[$0.peerId] } ?? .max) < (peer(id: rhs).flatMap { order[$0.peerId] } ?? .max)
        }
    }

    /// Messages on their way to a conversation.
    func outgoing(to key: String) -> [Outgoing] { outbox.filter { $0.peerId == key } }

    /// By activity, as Linear lists what moves: working agents first, then
    /// ones waiting for input, online, busy, offline; the most recently seen
    /// first within each; then by name.
    private static func rosterOrder(_ lhs: Peer, _ rhs: Peer) -> Bool {
        if lhs.activityRank != rhs.activityRank { return lhs.activityRank < rhs.activityRank }
        let seen = (lhs.lastSeenDate ?? .distantPast, rhs.lastSeenDate ?? .distantPast)
        if seen.0 != seen.1 { return seen.0 > seen.1 }
        return lhs.wireName < rhs.wireName
    }

    // MARK: Names and addresses

    /// Home's ids for agents on other machines (`remote:…`), as opaque keys,
    /// and the agent each names: the daemon says so beside every one.
    private(set) var remoteKeys: [String: RemoteRef] = [:]

    private func learn(_ pairs: [(String?, RemoteRef?)]) {
        for case (let id?, let ref?) in pairs where remoteKeys[id] != ref { remoteKeys[id] = ref }
    }

    /// By id: an agent's own, or home's key for one on another machine.
    func peer(id: String) -> Peer? {
        if let ref = remoteRef(id) { return peers.first { $0.peerId == ref.peerId && $0.machineId == ref.machine } }
        return peers.first { $0.peerId == id }
    }

    /// Home's `remote:<machine>:<peer_id>` key, as learned from a record or
    /// as the key reads (docs/reference/http-api.md).
    private func remoteRef(_ id: String) -> (machine: String, peerId: String)? {
        if let ref = remoteKeys[id] { return (ref.machine, ref.peerId) }
        let parts = id.split(separator: ":", maxSplits: 2).map(String.init)
        guard parts.count == 3, parts[0] == "remote" else { return nil }
        return (parts[1], parts[2])
    }

    /// Whether an id in home's records names this agent.
    func names(_ id: String?, _ peer: Peer) -> Bool {
        guard let id else { return false }
        if let ref = remoteRef(id) { return ref.peerId == peer.peerId && ref.machine == peer.machineId }
        return id == peer.peerId && !isRemote(peer)
    }

    /// The key home files an agent's conversation under: its id at home, the
    /// `remote:` key it learned for one on another machine.
    func conversationKey(_ peer: Peer) -> String {
        guard isRemote(peer), let machine = peer.machineId else { return peer.peerId }
        return remoteKeys.first { $0.value.peerId == peer.peerId && $0.value.machine == machine }?.key
            ?? "remote:\(machine):\(peer.peerId)"
    }

    /// What to call an agent: the friendly label the daemon computes (#857),
    /// else its display name. Handles and @mentions use `wireName`.
    func name(_ peer: Peer) -> String { peer.label?.nilIfEmpty ?? peer.wireName.nilIfEmpty ?? "an agent" }

    /// What to call whoever a conversation key names: the loaded agent's
    /// name, else the name home recorded; with neither, "an agent on
    /// <machine>" from remote{}, else "an agent". Never an id.
    func name(key: String) -> String {
        if let peer = peer(id: key) { return name(peer) }
        let row = conversation(key)
        if let label = row?.label?.nilIfEmpty { return label }
        if let recorded = row?.displayName.nilIfEmpty, !recorded.hasPrefix("remote:") { return recorded }
        if let ref = remoteKeys[key] { return "an agent on \(ref.machine)" }
        return "an agent"
    }

    /// The name for a party of a conversation item.
    func name(_ party: Party) -> String {
        if party.isHuman { return "You" }
        if let id = party.peerId, let peer = peer(id: id) { return name(peer) }
        if let label = party.label?.nilIfEmpty { return label }
        if !party.name.isEmpty, !party.name.hasPrefix("remote:") { return party.name }
        if let ref = party.remote { return "an agent on \(ref.machine)" }
        return "an agent"
    }

    /// An agent on a machine other than home.
    func isRemote(_ peer: Peer) -> Bool { peer.machineId != nil && peer.machineId != homeMachine?.id }

    /// Whether files can go with a send to whoever a conversation key names:
    /// always at home; on another machine, only when its descriptor and
    /// home's say so (#1134). An older machine would be refused (422).
    func takesAttachments(key: String) -> Bool {
        let machine: String?
        if let peer = peer(id: key) { machine = isRemote(peer) ? peer.machineId : nil } else { machine = remoteRef(key)?.machine }
        guard let machine else { return true }
        return homeMachine?.takesAttachments == true && machines.first { $0.id == machine }?.takesAttachments == true
    }

    /// Where an agent runs: its machine, else home.
    func machineName(_ peer: Peer) -> String? { peer.machineId ?? homeMachine?.id }

    /// Where the front door sends to reach an agent: the address its row gives;
    /// a home agent from an older daemon by its id; one on another machine by
    /// a record's `remote.address`. Never home's `remote:` key.
    func address(_ peer: Peer) -> String? {
        if let address = peer.address { return address }
        guard isRemote(peer) else { return peer.peerId }
        return remoteKeys.values.first { $0.peerId == peer.peerId && $0.machine == peer.machineId }?.address
    }

    /// The same for any conversation key.
    func address(key: String) -> String? {
        if let peer = peer(id: key) { return address(peer) }
        if let ref = remoteKeys[key] { return ref.address }
        return key.hasPrefix("remote:") ? nil : key
    }

    // MARK: Machines (rfcs/machines.md)

    /// The owner's online machines, home first.
    private(set) var machines: [Machine] = []
    /// Set while the home machine is offline: the online ones, to show instead.
    private(set) var homeOffline: HomeOffline?
    var homeMachine: Machine? { machines.first(where: \.isHome) }
    /// Machines whose agents could not be read on the last load (not offline).
    private(set) var unreadMachines: [String] = []
    var unreadMachinesText: String? {
        unreadMachines.isEmpty
            ? nil : "Could not read the agents on \(unreadMachines.joinedWithAnd) just now; they show as last read."
    }
    /// Rows name their machine only when there is more than one.
    var showsMachines: Bool { (homeMachine != nil || homeOffline != nil) && machines.count > 1 }
    /// Where a spawn can go: machines that say they can spawn, and those too
    /// old to say. With home unknown, the one machine requests land on.
    var spawnMachines: [Machine] {
        guard homeMachine != nil || homeOffline != nil else {
            return [Machine(id: machines.count == 1 ? machines[0].id : "this machine", kind: nil, home: true)]
        }
        return machines.filter { $0.canSpawn || ($0.capabilities ?? [:]).isEmpty }
    }

    // MARK: Connection

    /// `-noMachines`: fixtures as a relay without the machine registry.
    /// `-manyAgents`: 60 more agents, for measuring the agent list.
    /// `-remoteAttachments`: machines that take files across (#1134).
    /// `-uncertainAcross`: a send to the build box is accepted but uncertain (#1431).
    /// `-keyRejected`: a relay that refuses the key, until it is replaced.
    /// `-rowSamples`: the same agents with long names, for text that must truncate.
    private static func fixtureMesh(keyRejected: Bool = ProcessInfo.processInfo.arguments.contains("-keyRejected")) -> FixtureMesh {
        let arguments = ProcessInfo.processInfo.arguments
        return FixtureMesh(
            keyRejected: keyRejected,
            registry: !arguments.contains("-noMachines"), nameless: arguments.contains("-namelessAgent"),
            excerptOnly: arguments.contains("-excerptOnly"), rowSamples: arguments.contains("-rowSamples"),
            trickle: arguments.contains("-trickle"),
            oldAsk: arguments.contains("-oldAsk"), buriedAsk: arguments.contains("-buriedAsk"),
            longNewest: arguments.contains("-longNewest"), longWork: arguments.contains("-longWork"),
            seamWork: arguments.contains("-seamWork"),
            mail: !arguments.contains("-noMail"), manyAgents: arguments.contains("-manyAgents"),
            remoteAttachments: arguments.contains("-remoteAttachments"), uncertainAcross: arguments.contains("-uncertainAcross"))
    }

    #if DEBUG
        /// What the fixtures hold until a UI test's cue: the pairing
        /// computer's answer.
        let fixtureCue = FixtureCue()

        /// A UI test's cue to the fixtures, through the debug probe
        /// (`-trickle`'s notes start on it; a pairing's answer comes on it).
        func cueFixtures() {
            Task { await fixtureCue.fire() }
            guard let fixture = service as? FixtureMesh else { return }
            Task { await fixture.cue() }
        }
    #endif

    /// Validates credentials against the relay before keeping them. A key
    /// from pairing comes with its id, kept beside it for signing out.
    func connect(relay: URL, key: String, keyId: String? = nil) async throws {
        if fixtures {
            try await Task.sleep(for: .milliseconds(300))
            guard key.hasSuffix("demo") else { throw MeshError.unauthorized }
            attach(Self.fixtureMesh(), host: relay.host() ?? "relay")
            return
        }
        let key = key.trimmingCharacters(in: .whitespacesAndNewlines)
        let api = RelayAPI(baseURL: relay, key: key)
        try await api.validate()
        store.save(Credentials(relayURL: relay, key: key, keyId: keyId))
        attach(api, host: relay.host() ?? "relay")
    }

    /// Pairing with a code (#1143): the relay's, or the fixture's.
    /// With the debug probe, a test can cue, so the fixture's computer
    /// answers on the cue.
    var pairing: any Pairing {
        guard fixtures else { return RelayPairing() }
        #if DEBUG
            return FixturePairing(cue: SpeechAudit.enabled ? fixtureCue : nil)
        #else
            return FixturePairing()
        #endif
    }

    /// A new key for the same relay, after a rotation or a leak: validated
    /// first, then kept in the same Keychain item. The relay, the
    /// conversations and push stay; they belong to the tenant, not the key.
    func replaceKey(_ key: String) async throws {
        let key = key.trimmingCharacters(in: .whitespacesAndNewlines)
        if fixtures {
            try await Task.sleep(for: .milliseconds(300))
            guard key.hasSuffix("demo") else { throw MeshError.unauthorized }
            attach(Self.fixtureMesh(keyRejected: false), host: "relay.repowire.io")
            return
        }
        guard let saved = store.load() else { throw MeshError.invalidURL }
        let relay = saved.relayURL
        let api = RelayAPI(baseURL: relay, key: key)
        try await api.validate()
        store.save(Credentials(relayURL: relay, key: key))
        // A paired key this one replaces is revoked, not left live.
        if saved.key != key { revoke(saved) }
        attach(api, host: relay.host() ?? "relay")
    }

    func signOut() {
        connectionGeneration &+= 1
        eventCursor = nil
        streamTask?.cancel()
        if !fixtures {
            if let saved = store.load() { revoke(saved) }
            store.clear()
        }
        service = nil
        peers = []
        peersError = nil
        conversations = []
        outbox = []
        lastUpdated = nil
        hasReadPeers = false
        peersReadShown = peersReadsStarted
        phase = .onboarding
    }

    /// Revokes a paired device's own key on the relay, which also unbinds
    /// the push tokens it verified. A pasted key has no id and stays: it is
    /// the owner's. A failure is logged: the owner can still revoke it from
    /// the computer's device list.
    private func revoke(_ saved: Credentials) {
        guard let keyId = saved.keyId else { return }
        let api = RelayAPI(baseURL: saved.relayURL, key: saved.key)
        Task {
            do {
                try await api.revokeDevice(keyId: keyId)
            } catch {
                log.error("revoking paired key \(keyId, privacy: .public) failed: \(error.localizedDescription, privacy: .public)")
            }
        }
    }

    private func attach(_ service: any MeshService, host: String) {
        connectionGeneration &+= 1
        eventCursor = nil
        self.service = service
        phase = .connected(host: host)
        streamTask?.cancel()
        streamTask = Task { await run(service) }
        if let pushToken { Task { await register(token: pushToken) } }
        Task { await sendCrashReports() }
    }

    /// Hands MetricKit crash reports to the orchestrator as attachments on a
    /// message; each file leaves the phone once the daemon has it.
    func sendCrashReports() async {
        guard !fixtures, let service, let orchestrator, let to = address(orchestrator) else { return }
        for url in CrashReports.pending() {
            guard let data = try? Data(contentsOf: url) else { continue }
            do {
                let ref = try await service.upload(data, filename: url.lastPathComponent, contentType: "application/json")
                let text =
                    "[crash report] Repowire crashed on the phone: \(CrashReports.summary(of: data)). "
                    + "MetricKit JSON (symbolicate with the build's dSYM).\n[Attachment: \(ref.path ?? url.lastPathComponent)]"
                _ = try await service.postConversation(
                    ConversationPost(text: text, to: to, idempotencyKey: url.lastPathComponent, attachments: [ref]))
                try? FileManager.default.removeItem(at: url)
            } catch {
                log.error("crash report not sent: \(error.localizedDescription, privacy: .public)")
                return
            }
        }
    }

    /// Initial load, then the live stream. On a drop it backs off and recovers
    /// the gap with `/events?since=`, as the dashboard's `useEventStream` does.
    private func run(_ service: any MeshService) async {
        let generation = connectionGeneration
        var backoff: Double = 1
        var dropped = false
        connection = .connecting
        await refresh()
        while !Task.isCancelled, generation == connectionGeneration {
            var opened: ContinuousClock.Instant?
            do {
                if let last = eventCursor {
                    let gap = try await service.events(since: last)
                    guard generation == connectionGeneration else { return }
                    merge(gap)
                }
                if dropped { await refresh() }
                dropped = false
                connection = .live
                opened = .now
                for try await event in service.eventStream(since: eventCursor) {
                    guard generation == connectionGeneration else { return }
                    merge([event])
                }
                // Proxies close long responses on a timer: a stream that ran a
                // while and ended is routine, and reopens at once.
                if let opened, ContinuousClock.now - opened > .seconds(5) {
                    backoff = 1
                    continue
                }
            } catch is CancellationError {
                return
            } catch {
                guard generation == connectionGeneration else { return }
                log.error("stream dropped: \(error.localizedDescription, privacy: .public)")
                if case MeshError.unauthorized = error {
                    connection = .keyRejected
                    return
                }
                if let opened, ContinuousClock.now - opened > .seconds(5) {
                    backoff = 1
                    continue
                }
                dropped = true
                connection = .reconnecting
            }
            try? await Task.sleep(for: .seconds(backoff))
            backoff = min(backoff * 2, 8)
        }
    }

    // MARK: Read retry

    /// A counts or thread read failed with the stream still up: read again
    /// with backoff until one lands (ReadRetry). The thread rereads on the
    /// signal a landed retry bumps.
    func readFailed() {
        let wait = readRetry.failed()
        retryTask?.cancel()
        retryTask = Task { [weak self] in
            try? await Task.sleep(for: .seconds(wait))
            guard !Task.isCancelled else { return }
            await self?.retryReads()
        }
    }

    private func readLanded() {
        guard readRetry.pending else { return }
        readRetry.landed()
        retryTask?.cancel()
        retryTask = nil
    }

    /// The foreground or the network is back: an owed retry runs at once.
    func retryNow() {
        guard readRetry.pending else { return }
        retryTask?.cancel()
        retryTask = Task { await retryReads() }
    }

    private func retryReads() async {
        conversationSignal += 1
        await reloadConversations()
    }

    /// Back in the foreground after a while: reconnect, which also resyncs.
    func resume(after away: TimeInterval) {
        retryNow()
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
        var failure: Error?
        do {
            apply(peers: try await peers, read: peersRead)
            await reloadChanges(service)
        } catch {
            if peersRead >= peersReadShown { peersError = error.localizedDescription }
            failure = error
        }
        do {
            let retained = try await events
            if generation == connectionGeneration { eventCursor = retained.last?.id }
        } catch {
            failure = failure ?? error
        }
        await reloadConversations()
        if let failure {
            lastError = failure.localizedDescription
            if case MeshError.unauthorized = failure { connection = .keyRejected }
        } else {
            lastError = nil
            lastUpdated = .now
        }
        conversationSignal += 1
    }

    private func merge(_ batch: [MeshEvent]) {
        guard let last = batch.last else { return }
        eventCursor = last.id
        lastUpdated = .now
        learn(batch.flatMap { [($0.peerId, $0.remote), ($0.fromPeerId, $0.fromRemote), ($0.toPeerId, $0.toRemote)] })
        batch.forEach(noteTurn)
        // A status change patches its row; only a roster change reads the list again.
        let lifecycle = batch.filter(\.isLifecycle)
        if lifecycle.map(patchRoster).contains(true) {
            scheduleRosterReload()
        } else if !lifecycle.isEmpty, rosterReadInFlight {
            rosterReadQueued = true
        }
        // New items, answers and reads: the counts and the open thread move.
        let projection: Set<String> = ["ack", "conversation_item", "activity_item"]
        if batch.contains(where: { $0.type.hasPrefix("inbox_") || projection.contains($0.type) }) {
            conversationSignal += 1
            Task { await reloadConversations() }
        }
    }

    /// A `chat_turn` or `chat_turn_delta` is a signal to read that agent's
    /// timeline again (#965), not the tree itself.
    private func noteTurn(_ event: MeshEvent) {
        guard event.type == "chat_turn" || event.type == "chat_turn_delta", let id = event.peerId ?? event.fromPeerId else { return }
        turnSignal[remoteKeys[id]?.peerId ?? id, default: 0] += 1
    }

    /// A page of an agent's timeline, on the machine it runs on: the newest
    /// work without `before`.
    func timeline(of peer: Peer, limit: Int, before: String?, around: String? = nil) async throws -> TimelinePage {
        guard let service else { throw MeshError.noDaemon }
        return try await service.timeline(
            peerId: peer.peerId, limit: limit, before: before, around: around, machine: isRemote(peer) ? peer.machineId : nil)
    }

    /// One of the agent's tool calls read whole, on the machine it runs on.
    func toolCall(_ id: String, of peer: Peer, session: String?) async throws -> ToolCallDetail {
        guard let service else { throw MeshError.noDaemon }
        return try await service.toolCall(
            peerId: peer.peerId, callId: id, sessionId: session, machine: isRemote(peer) ? peer.machineId : nil)
    }

    /// The tools this agent's session runs without asking.
    func approvalGrants(of peer: Peer) async throws -> [ApprovalGrant] {
        guard let service else { throw MeshError.noDaemon }
        return try await service.approvalGrants(peerId: peer.peerId, machine: isRemote(peer) ? peer.machineId : nil)
    }

    func revoke(_ grant: ApprovalGrant, of peer: Peer) async throws {
        guard let service else { throw MeshError.noDaemon }
        try await service.revokeApprovalGrant(peerId: peer.peerId, grantId: grant.id, machine: isRemote(peer) ? peer.machineId : nil)
    }

    func reloadConversations() async {
        guard let service else { return }
        let list: ConversationList
        do {
            list = try await service.conversations()
        } catch {
            readFailed()
            return
        }
        readLanded()
        learn(list.conversations.map { ($0.peer, $0.remote) })
        // Only on a change: an @Observable set redraws its readers even when equal.
        if conversations != list.conversations { conversations = list.conversations }
        if mail != list.hasMail { mail = list.hasMail }
    }

    /// A page of one conversation, Direct: asks, answers and messages with you.
    func conversationPage(_ key: String, cursor: ConversationCursor) async throws -> ConversationPage {
        guard let service else { throw MeshError.noDaemon }
        let page = try await service.conversation(peer: key, zoom: .direct, types: [], cursor: cursor, limit: 50)
        learn(
            page.items.flatMap { [($0.peer, $0.remote), ($0.from.peerId, $0.from.remote), ($0.to?.peerId, $0.to?.remote)] }
                + page.openAsks.map { ($0.peer, $0.remote) })
        return page
    }

    /// The full text of an item the daemon cut, by id.
    func itemBody(_ id: String) async throws -> String? {
        guard let service else { throw MeshError.noDaemon }
        return try await service.itemBody(id: id)
    }

    /// Applies a lifecycle event to the rows: true when the roster itself
    /// changed (or the row is unknown) and the list must be read again.
    private func patchRoster(_ event: MeshEvent) -> Bool {
        switch event.type {
        case "peer_status", "peer_offline", "status_change", "peer_online":
            let raw = event.type == "peer_offline" ? "offline" : event.status ?? event.newStatus
            let status = raw.flatMap(Peer.Status.init(rawValue:))
            if event.type == "peer_online" && status == nil { return true }
            guard status != nil || event.turnState != nil, let index = rosterIndex(for: event) else { return true }
            if let status, peers[index].status != status { peers[index].status = status }
            if let turn = event.turnState, peers[index].turnState != turn { peers[index].turnState = turn }
            peers[index].lastSeen = event.timestamp
            return false
        case "peer_reaped", "peer_renamed", "peer_updated":
            return true
        default:
            return false
        }
    }

    private func rosterIndex(for event: MeshEvent) -> Int? {
        if let ref = event.remote {
            return peers.firstIndex { $0.peerId == ref.peerId && $0.machineId == ref.machine }
        }
        guard let id = event.peerId else { return nil }
        return peers.firstIndex { $0.peerId == id && $0.machineId == nil }
    }

    /// One read for a burst of roster changes: a 250 ms debounce, one read in
    /// flight and at most one queued behind it, as the web coalesces it.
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
        if let peers = try? await loadPeers(service) {
            apply(peers: peers, read: read)
            await reloadChanges(service)
        }
    }

    /// Each live agent's +N −M this session, by peer id: home's, then each
    /// other machine's. A machine that can't say keeps what it said last.
    private(set) var changes: [String: SessionChanges] = [:]

    private func reloadChanges(_ service: any MeshService) async {
        var next: [String: SessionChanges] = [:]
        for machine in [nil] + machines.filter({ !$0.isHome }).map(\.id) {
            if let read = try? await service.sessionChanges(machine: machine) {
                next.merge(read) { $1 }
            } else {
                next.merge(changes.filter { id, _ in peers.contains { $0.peerId == id && $0.machineId == machine } }) { $1 }
            }
        }
        if next != changes { changes = next }
    }

    /// Agent reads overlap: each is numbered as it starts, and only an answer
    /// newer than the one shown replaces it. A failed read changes nothing.
    private var peersReadsStarted = 0
    private var peersReadShown = 0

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

    /// Every online machine's agents, home's then each other machine's.
    private func loadPeers(_ service: any MeshService) async throws -> [Peer] {
        if let list = try? await service.machines() { machines = list }
        var all: [Peer] = []
        do {
            if let every = try await service.everyPeer() {
                homeOffline = nil
                if unreadMachines != every.partial { unreadMachines = every.partial }
                let kept = peers.filter { $0.machineId.map(every.partial.contains) ?? false }
                var seen = Set<String>()
                return (every.peers + kept).filter { seen.insert($0.peerId).inserted }
            }
            all = try await service.peers()
            homeOffline = nil
        } catch let offline as HomeOffline {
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

    /// Home's stream does not carry chat from another machine: while an agent
    /// there is open, follow that machine's stream, as the web does.
    func follow(remote key: String) async {
        guard let peer = peer(id: key), isRemote(peer), let machine = peer.machineId, let service else { return }
        let generation = connectionGeneration
        var cursor: String?
        var backoff: Double = 1
        while !Task.isCancelled, generation == connectionGeneration {
            do {
                conversationSignal += 1
                for try await event in service.eventStream(since: cursor, machine: machine) {
                    guard generation == connectionGeneration else { return }
                    cursor = event.id
                    if [event.peerId, event.fromPeerId, event.toPeerId].contains(peer.peerId) {
                        conversationSignal += 1
                        noteTurn(event)
                    }
                    backoff = 1
                }
            } catch is CancellationError { return } catch {
                guard generation == connectionGeneration else { return }
                if case MeshError.unauthorized = error { return }
                log.error("\(machine, privacy: .public) stream dropped: \(error.localizedDescription, privacy: .public)")
            }
            try? await Task.sleep(for: .seconds(backoff))
            backoff = min(backoff * 2, 8)
        }
    }

    // MARK: Spawn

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

    // MARK: Navigation

    /// Opens the Chat on a conversation (an agent's Message button, a notification).
    /// The current orchestrator is the default (nil), so a change of
    /// orchestrator in Settings still moves the Chat.
    func showChat(_ key: String?) {
        chatPeerId = key.flatMap { peer(id: $0)?.peerId == orchestrator?.peerId ? nil : $0 }
        showChatRequest += 1
    }

    /// Opens an agent's work, its Expanded view, on the Agents tab.
    /// Its work in Expanded; `turn` (`session_id:turn_id`) opens it there.
    func showAgent(_ peerId: String, at turn: String? = nil) {
        showAgentRequest = AgentRequest(peerId: peerId, turn: turn)
    }

    // MARK: Actions

    /// Answers an open ask in one tap: an option, an approval's outcome, or
    /// Done: an empty reply that closes it (with `mail`; "Got it." before).
    /// An option or an outcome answers a question with a schema (`/answer`).
    /// Words alone are the human's reply to the item (`/inbox/{id}/reply`),
    /// which closes a plain ask and answers a structured one: `/answer`
    /// refuses a plain ask. A failure says so in plain words; the
    /// daemon's own text, ids and all, goes to the log.
    func answer(correlationId: String, itemId: String? = nil, optionId: String?, outcome: String?, text: String?) async {
        guard let service else { return }
        answering.insert(correlationId)
        defer { answering.remove(correlationId) }
        do {
            if optionId == nil, outcome == nil, let itemId {
                try await service.reply(itemId: itemId, text: text ?? "", optionId: nil)
            } else {
                try await service.answer(correlationId: correlationId, optionId: optionId, outcome: outcome, text: text)
            }
            conversationSignal += 1
            await reloadConversations()
        } catch {
            log.error("answer \(correlationId, privacy: .public) failed: \(error.localizedDescription, privacy: .public)")
            lastError = "Couldn't send your answer. Try again."
        }
    }

    /// Marks an item read on every surface. The counts move when the daemon
    /// says so (`inbox_updated`), never by local arithmetic.
    func markRead(_ item: ConversationItem) async {
        guard let service, item.isUnreadForHuman else { return }
        do {
            try await service.markRead(itemId: item.id)
        } catch {
            log.error("mark read failed: \(error.localizedDescription, privacy: .public)")
        }
    }

    /// Replies through the inbox, for a notification's Reply action.
    func reply(itemId: String, text: String) async {
        guard let service else { return }
        do {
            try await service.reply(itemId: itemId, text: text, optionId: nil)
            await reloadConversations()
        } catch {
            lastError = error.localizedDescription
        }
    }

    /// A notification was opened: mark it read and show its conversation.
    func open(itemId: String) async {
        let item = try? await service?.inbox().first { $0.id == itemId }
        if let item, !item.read, let service {
            try? await service.markRead(itemId: item.id)
            await reloadConversations()
        }
        showChat(item?.fromPeerId)
    }

    /// Sends as the human through the front door. The message shows at the
    /// end of its thread at once; a reply to an open ask answers it (#734).
    func send(_ text: String, to key: String, attachments: [PendingAttachment] = [], inReplyTo: String? = nil) {
        let outgoing = Outgoing(peerId: key, text: text, attachments: attachments, inReplyTo: inReplyTo)
        outbox.append(outgoing)
        Task { await deliver(outgoing.id) }
    }

    /// Tries a failed send again with the same idempotency key, so it is never sent twice.
    func retry(_ id: String) {
        guard let index = outbox.firstIndex(where: { $0.id == id }), case .failed = outbox[index].state else { return }
        outbox[index].state = .sending(step: nil)
        Task { await deliver(id) }
    }

    func discard(_ id: String) { outbox.removeAll { $0.id == id } }

    /// Bumps on each failed send, for haptics.
    private(set) var failedSends = 0

    private func update(_ id: String, _ change: (inout Outgoing) -> Void) {
        guard let index = outbox.firstIndex(where: { $0.id == id }) else { return }
        change(&outbox[index])
    }

    /// A send keeps going for a while if the phone locks mid-upload.
    private func deliver(_ id: String) async {
        await BackgroundTime.run("Send") { await deliverNow(id) }
    }

    private func deliverNow(_ id: String) async {
        guard let service, let pending = outbox.first(where: { $0.id == id }) else { return }
        do {
            guard let to = address(key: pending.peerId) else { throw MeshError.unaddressable(name(key: pending.peerId)) }
            var text = pending.text
            let refs = try await Uploads.refs(
                pending.attachments, key: \.id, done: { file in self.outbox.first { $0.id == id }?.uploaded[file] },
                starting: { number, count in self.update(id) { $0.state = .sending(step: "Uploading \(number) of \(count)…") } },
                upload: { file in
                    try await Blip.ride { try await service.upload(file.data, filename: file.filename, contentType: file.contentType) }
                },
                landed: { file, ref in self.update(id) { $0.uploaded[file] = ref } })
            // The daemon's convention: the agent reads the path.
            for ref in refs {
                if let path = ref.path { text = text.isEmpty ? "[Attachment: \(path)]" : "\(text)\n[Attachment: \(path)]" }
            }
            update(id) { $0.state = .sending(step: nil) }
            let post = ConversationPost(text: text, to: to, inReplyTo: pending.inReplyTo, idempotencyKey: id, attachments: refs)
            let sent = try await Blip.ride { try await service.postConversation(post) }
            update(id) {
                $0.state = .accepted(itemId: sent.id)
                $0.warning = sent.warning
            }
            // The thread reads the daemon's record of it, then lets this go.
            conversationSignal += 1
            await reloadConversations()
        } catch {
            log.error("send failed: \((error as? Uploads.Failed)?.description ?? error.localizedDescription, privacy: .public)")
            let reason =
                (error as? Uploads.Failed)?.description ?? (error as? MeshError)?.said ?? (error as? MeshError)?.errorDescription
                ?? "Not sent"
            update(id) { $0.state = .failed(reason) }
            failedSends += 1
        }
    }

    /// A thread read the daemon's record: accepted sends it holds leave the outbox.
    func settle(shown items: Set<String>) {
        outbox.removeAll { outgoing in
            guard case .accepted(let itemId) = outgoing.state else { return false }
            return itemId.map(items.contains) ?? true
        }
    }

    // MARK: Push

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

    /// Status in words, never colour alone.
    var activityLabel: String {
        if turnState == "awaiting_input" { return "Waiting for input" }
        if isWorking { return "Working" }
        return status.label
    }
}

extension String {
    var nilIfEmpty: String? { isEmpty ? nil : self }
}

/// A request to open an agent on the Agents tab: new each time, so asking for
/// the same agent twice opens it twice.
nonisolated struct AgentRequest: Equatable {
    let id = UUID()
    let peerId: String
    var turn: String?
}
