import Foundation

/// Talks to a daemon through the relay tunnel, authenticated with the relay key.
public struct RelayAPI: MeshService {
    /// The sender name the daemon frames as the human's direct instructions.
    public static let senderName = "dashboard"
    /// This app's name as a human-inbox surface (reads, replies, APNs pushes).
    public static let inboxSurface = "ios"

    public let baseURL: URL
    let key: String
    let session: URLSession
    /// The machine every tunnel request goes to (`X-Repowire-Machine`); nil
    /// is the owner's home machine, the relay's default (rfcs/machines.md).
    public private(set) var machine: String?

    public init(baseURL: URL, key: String, session: URLSession = .shared) {
        self.baseURL = baseURL
        self.key = key
        self.session = session
    }

    /// The same client, aimed at one machine; nil for home.
    public func on(_ machine: String?) -> RelayAPI {
        var copy = self
        copy.machine = machine
        return copy
    }

    static let decoder: JSONDecoder = {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        return decoder
    }()

    func request(_ path: String, method: String = "GET", query: [URLQueryItem] = [], body: [String: Any]? = nil) throws -> URLRequest {
        guard var components = URLComponents(url: baseURL.appending(path: path), resolvingAgainstBaseURL: false) else {
            throw MeshError.invalidURL
        }
        if !query.isEmpty { components.queryItems = query }
        guard let url = components.url else { throw MeshError.invalidURL }
        var request = URLRequest(url: url)
        request.httpMethod = method
        // X-API-Key covers the relay's API routes; the rw_token cookie covers
        // tunnel routes on relays that predate header auth there. Both are
        // stripped before the request reaches the daemon on current relays.
        request.setValue(key, forHTTPHeaderField: "X-API-Key")
        request.setValue("rw_token=\(key)", forHTTPHeaderField: "Cookie")
        request.httpShouldHandleCookies = false
        request.setValue("application/json", forHTTPHeaderField: "Accept")
        if let machine { request.setValue(machine, forHTTPHeaderField: "X-Repowire-Machine") }
        if let body {
            request.setValue("application/json", forHTTPHeaderField: "Content-Type")
            request.httpBody = try JSONSerialization.data(withJSONObject: body)
        }
        return request
    }

    func data(for request: URLRequest) async throws -> Data {
        let (data, response) = try await session.data(for: request)
        try Self.check(response, data: data)
        return data
    }

    static func check(_ response: URLResponse, data: Data) throws {
        guard let http = response as? HTTPURLResponse else { return }
        switch http.statusCode {
        case 200..<300: return
        case 401, 403: throw MeshError.unauthorized
        case 502 where String(decoding: data, as: UTF8.self).contains("No daemon"): throw MeshError.noDaemon
        case 421:
            let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any]
            throw MeshError.machineMismatch(
                reached: object?["self"] as? String ?? "another computer", asked: object?["machine"] as? String ?? "that computer")
        case 404 where (try? Self.decoder.decode(HomeOfflineWire.self, from: data))?.error == "machine_offline":
            let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any]
            throw MeshError.machineOffline(object?["machine"] as? String ?? "That computer")
        case 503 where (try? Self.decoder.decode(HomeOfflineWire.self, from: data))?.error == "home_offline":
            let wire = try? Self.decoder.decode(HomeOfflineWire.self, from: data)
            throw HomeOffline(machines: (wire?.machines ?? []).map { Machine(id: $0) }, homeId: wire?.homeId, homeSeenAt: wire?.homeSeenAt)
        default:
            let message = Self.errorSentence(data) ?? ""
            throw MeshError.server(status: http.statusCode, message: message)
        }
    }

    /// The sentence an error body carries: `detail` when it is a string, else
    /// `error`, else an older daemon's nested detail (`detail.detail`,
    /// `detail.message` or `detail.error`).
    static func errorSentence(_ data: Data) -> String? {
        guard let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else { return nil }
        if let detail = object["detail"] as? String { return detail }
        if let error = object["error"] as? String { return error }
        guard let nested = object["detail"] as? [String: Any] else { return nil }
        return (nested["detail"] ?? nested["message"] ?? nested["error"]) as? String
    }

    /// The relay answers `/health` itself, so key and daemon checks use its
    /// own daemon listing: 401 for a bad key, an empty list for no daemon.
    public func validate() async throws {
        let data = try await data(for: request("api/v1/daemons"))
        let daemons = try JSONSerialization.jsonObject(with: data) as? [Any] ?? []
        if daemons.isEmpty { throw MeshError.noDaemon }
    }

    /// The owner's machines, home first. A relay from before the registry
    /// lists its daemons, which become bare machines.
    public func machines() async throws -> [Machine] {
        let list: [Machine]
        do {
            let data = try await data(for: on(nil).request("api/v1/machines"))
            let wire = try Self.decoder.decode(MachinesWire.self, from: data)
            // `home_id` is the relay's answer; a row's own flag agrees with it.
            list = wire.machines.elements.map { machine in
                var machine = machine
                if let home = wire.homeId { machine.home = machine.id == home }
                return machine
            }
        } catch MeshError.server(status: 404, _) {
            let data = try await data(for: on(nil).request("api/v1/daemons"))
            list = try Self.decoder.decode([LegacyDaemon].self, from: data).map { Machine(id: $0.daemonId, connectedAt: $0.connectedAt) }
        }
        return list.sorted { ($0.isHome ? 0 : 1, $0.id) < ($1.isHome ? 0 : 1, $1.id) }
    }

    public func everyPeer() async throws -> EveryPeer? {
        struct Wire: Decodable {
            var peers: Lossy<Peer>
            var selfId: String?
            var partial: [String]?
            enum CodingKeys: String, CodingKey {
                case peers
                case selfId = "self"
                case partial
            }
        }
        let query = [URLQueryItem(name: "machines", value: "all")]
        let wire = try Self.decoder.decode(Wire.self, from: await data(for: request("peers", query: query)))
        // A daemon before #820 ignores the query and names no `self`.
        guard let selfId = wire.selfId, !selfId.isEmpty else { return nil }
        let peers = wire.peers.elements.map { peer in
            var peer = peer
            if let machine = peer.machine, machine != selfId { peer.machineId = machine }
            return peer
        }
        return EveryPeer(peers: peers, selfId: selfId, partial: wire.partial ?? [])
    }

    /// That machine's agents, each marked with where it runs.
    public func peers(machine: String?) async throws -> [Peer] {
        // Every row is that machine's: a row's `machine` is its host, which
        // need not be the machine id (containers, a configured daemon_id). A
        // daemon reached directly refuses another machine's name (421).
        try await on(machine).peers().map { peer in
            var peer = peer
            peer.machineId = machine
            // Read on its own machine: the label and handle every other machine
            // shows, as given. A daemon too old to send remote_name: its
            // name@machine, made here once.
            if let machine {
                if let remote = peer.remoteLabel, !remote.isEmpty { peer.label = remote }
                if peer.remoteName?.isEmpty != false { peer.remoteName = "\(peer.wireName)@\(machine)" }
            }
            return peer
        }
    }

    public func transcript(peerId: String, limit: Int, before: String?, machine: String?) async throws -> TranscriptPage {
        try await on(machine).transcript(peerId: peerId, limit: limit, before: before)
    }

    public func pane(peerId: String, machine: String?) async throws -> PaneSnapshot {
        try await on(machine).pane(peerId: peerId)
    }

    public func paneStream(peerId: String, machine: String?) -> AsyncThrowingStream<PaneSnapshot, Error> {
        on(machine).paneStream(peerId: peerId)
    }

    /// Through the tunnel with the header: the app's stream is URLSession, not
    /// EventSource, so it never needs `?machine=`.
    public func eventStream(since: String?, machine: String?) -> AsyncThrowingStream<MeshEvent, Error> {
        on(machine).eventStream(since: since)
    }

    public func spawnConfig(machine: String?) async throws -> SpawnConfig {
        try Self.decoder.decode(SpawnConfig.self, from: await on(machine).data(for: on(machine).request("spawn/config")))
    }

    /// Starts an agent on that machine (its own `POST /spawn`, through the tunnel).
    public func spawn(_ spawn: SpawnRequest, machine: String?) async throws -> String? {
        var body: [String: Any] = ["path": spawn.path, "backend": spawn.backend]
        if let profile = spawn.profile { body["profile"] = profile }
        if let circle = spawn.circle, !circle.isEmpty { body["circle"] = circle }
        let data = try await data(for: on(machine).request("spawn", method: "POST", body: body))
        let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any]
        if object?["ok"] as? Bool == false { throw MeshError.server(status: 200, message: object?["error"] as? String ?? "") }
        return object?["display_name"] as? String
    }

    public func peers() async throws -> [Peer] {
        let data = try await data(for: request("peers"))
        if let wrapped = try? Self.decoder.decode(PeersEnvelope.self, from: data) {
            return wrapped.peers.elements
        }
        return try Self.decoder.decode(Lossy<Peer>.self, from: data).elements
    }

    public func events(since: String?) async throws -> [MeshEvent] {
        let query = since.map { [URLQueryItem(name: "since", value: $0)] } ?? []
        return try Self.decoder.decode(Lossy<ReceivedMeshEvent>.self, from: await data(for: request("events", query: query))).elements.map(
            \.event)
    }

    public func events(since: String?, machine: String?) async throws -> [MeshEvent] {
        try await on(machine).events(since: since)
    }

    public func eventStream(since: String?) -> AsyncThrowingStream<MeshEvent, Error> {
        AsyncThrowingStream { continuation in
            let task = Task {
                do {
                    var request = try request("events/stream", query: since.map { [URLQueryItem(name: "since", value: $0)] } ?? [])
                    request.setValue("text/event-stream", forHTTPHeaderField: "Accept")
                    request.timeoutInterval = .infinity
                    let (bytes, response) = try await session.bytes(for: request)
                    try Self.check(response, data: Data())
                    for try await line in bytes.lines {
                        guard let payload = ServerSentEvents.payload(line),
                            let event = try? Self.decoder.decode(ReceivedMeshEvent.self, from: Data(payload.utf8))
                        else { continue }
                        continuation.yield(event.event)
                    }
                    continuation.finish()
                } catch {
                    continuation.finish(throwing: error)
                }
            }
            continuation.onTermination = { _ in task.cancel() }
        }
    }

    /// By peer_id: display names collide, ids do not.
    public func transcript(peerId: String, limit: Int, before: String?) async throws -> TranscriptPage {
        var query = [URLQueryItem(name: "limit", value: String(limit))]
        if let before { query.append(URLQueryItem(name: "before", value: before)) }
        let data = try await data(for: request("peers/\(peerId)/transcript", query: query))
        var page = try Self.decoder.decode(TranscriptPage.self, from: data)
        page.turns = TranscriptPage.oldestFirst(page.turns)
        return page
    }

    public func peerTimeline(peerId: String, sessionId: String?, machine: RecallMachine) async throws -> PeerRecallPage {
        try await recall(peerId: peerId, query: nil, sessionId: sessionId, machine: machine)
    }

    public func searchPeerTimeline(peerId: String, query: String, sessionId: String?, machine: RecallMachine) async throws -> PeerRecallPage
    {
        try await recall(peerId: peerId, query: query, sessionId: sessionId, machine: machine)
    }

    private func recall(peerId: String, query: String?, sessionId: String?, machine: RecallMachine) async throws -> PeerRecallPage {
        guard !peerId.isEmpty, peerId != ".", peerId != "..",
            peerId.rangeOfCharacter(from: CharacterSet(charactersIn: "/%?#\\").union(.controlCharacters)) == nil
        else { throw MeshError.invalidURL }
        var parameters = [URLQueryItem(name: "limit", value: query == nil ? "100" : "20")]
        if let query { parameters.append(URLQueryItem(name: "q", value: query)) }
        if let sessionId { parameters.append(URLQueryItem(name: "session_id", value: sessionId)) }
        let client = on(machine.header)
        let route = "peers/\(peerId)/timeline" + (query == nil ? "" : "/search")
        return try Self.decoder.decode(PeerRecallPage.self, from: await client.data(for: client.request(route, query: parameters)))
    }

    public func send(
        _ text: String, to peerId: String, mode: SendMode, attachments: [AttachmentRef], inReplyTo: String?
    ) async throws -> SendResult {
        var body: [String: Any] = ["from_peer": Self.senderName, "to_peer": peerId, "text": text, "bypass_circle": true]
        if !attachments.isEmpty { body["attachments"] = attachments.map(\.payload) }
        // The message it replies to (daemon schema 22); an older daemon ignores it.
        if let inReplyTo { body["in_reply_to"] = inReplyTo }
        let data = try await data(for: request(mode.rawValue, method: "POST", body: body))
        let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any]
        if let error = object?["error"] as? String { throw MeshError.server(status: 200, message: error) }
        return SendResult(correlationId: object?["correlation_id"] as? String, answered: object?["answered"] as? String)
    }

    public func messages(to peerId: String, limit: Int) async throws -> [PeerMessage] {
        struct Page: Decodable { var messages: Lossy<PeerMessage>? }
        do {
            let query = [URLQueryItem(name: "peer", value: peerId), URLQueryItem(name: "limit", value: String(limit))]
            return try Self.decoder.decode(Page.self, from: await data(for: request("messages", query: query))).messages?.elements ?? []
        } catch MeshError.server(status: 404, _) {
            return []
        }
    }

    public func itemBody(id: String) async throws -> String? {
        struct One: Decodable {
            var body: String?
            var text: String?
        }
        let path: String
        if id.hasPrefix("inb-") {
            path = "inbox/\(id)"
        } else if id.hasPrefix("msg-") {
            path = "messages/\(id)"
        } else {
            return nil
        }
        let one = try Self.decoder.decode(One.self, from: await data(for: request(path)))
        return one.text ?? one.body
    }

    public func messageBody(id: String, peerId: String) async throws -> String {
        struct One: Decodable {
            var body: String?
            var text: String?
        }
        let data = try await data(for: request("messages/\(id)", query: [URLQueryItem(name: "peer", value: peerId)]))
        let one = try Self.decoder.decode(One.self, from: data)
        return one.body ?? one.text ?? ""
    }

    /// The stages the daemon recorded for an ask (`GET /traces/{cid}`), oldest
    /// first: the authoritative answer to "is it still open", unlike the event
    /// window, which forgets.
    public func trace(correlationId: String) async throws -> [String] {
        struct Trace: Decodable {
            struct Stage: Decodable { var stage: String? }
            var stages: [Stage]?
        }
        let data = try await data(for: request("traces/\(correlationId)"))
        return (try Self.decoder.decode(Trace.self, from: data).stages ?? []).compactMap(\.stage)
    }

    public func thread(correlationId: String) async throws -> AskThread {
        try Self.decoder.decode(AskThread.self, from: try await data(for: request("wire/threads/\(correlationId)")))
    }

    public func pane(peerId: String) async throws -> PaneSnapshot {
        let (data, response) = try await session.data(for: request("peers/\(peerId)/pane"))
        if let http = response as? HTTPURLResponse, !(200..<300).contains(http.statusCode),
            let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
            let code = object["error"] as? String, object["hint"] != nil || code.contains("_")
        {
            throw PaneUnavailable(code: code, hint: object["hint"] as? String ?? "The terminal could not be read.")
        }
        // A daemon from before the pane view (#701) has no such route: its
        // peer router answers "Peer route not found" (any other router, plain
        // text), not an error about the agent.
        if let http = response as? HTTPURLResponse, http.statusCode == 404 {
            let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any]
            if object == nil || Self.errorSentence(data) == "Peer route not found" { throw PaneUnavailable.unsupported }
        }
        try Self.check(response, data: data)
        return try Self.decoder.decode(PaneSnapshot.self, from: data)
    }

    public func paneStream(peerId: String) -> AsyncThrowingStream<PaneSnapshot, Error> {
        AsyncThrowingStream { continuation in
            let task = Task {
                do {
                    var request = try request("peers/\(peerId)/pane/stream")
                    request.setValue("text/event-stream", forHTTPHeaderField: "Accept")
                    request.timeoutInterval = .infinity
                    let (bytes, response) = try await session.bytes(for: request)
                    try Self.check(response, data: Data())
                    for try await line in bytes.lines {
                        guard let payload = ServerSentEvents.payload(line) else { continue }
                        let data = Data(payload.utf8)
                        if let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
                            let code = object["error"] as? String
                        {
                            throw PaneUnavailable(code: code, hint: object["hint"] as? String ?? "The terminal could not be read.")
                        }
                        if let snapshot = try? Self.decoder.decode(PaneSnapshot.self, from: data) { continuation.yield(snapshot) }
                    }
                    continuation.finish()
                } catch {
                    continuation.finish(throwing: error)
                }
            }
            continuation.onTermination = { _ in task.cancel() }
        }
    }

    public func nudge(correlationId: String) async throws {
        _ = try await data(for: request("wire/threads/\(correlationId)/nudge", method: "POST", body: [String: Any]()))
    }

    public func share(peerName: String) async throws -> MeshShare {
        // Read-only, with the relay's default lifetime, as `repowire share` makes it.
        let data = try await data(for: request("shares", method: "POST", body: ["peer_name": peerName, "permissions": "ro"]))
        guard let object = try JSONSerialization.jsonObject(with: data) as? [String: Any], let link = MeshShare(json: object) else {
            throw MeshError.server(status: 502, message: "The relay's answer had no link.")
        }
        return link
    }

    public func revokeShare(id: String) async throws {
        _ = try await data(for: request("shares/\(id)", method: "DELETE"))
    }

    /// Multipart `file` field, as the dashboard sends it.
    public func upload(_ data: Data, filename: String, contentType: String) async throws -> AttachmentRef {
        guard data.count <= AttachmentRef.maxBytes else { throw MeshError.attachmentTooLarge(bytes: data.count) }
        let boundary = "repowire-\(UUID().uuidString)"
        var request = try request("attachments", method: "POST")
        request.setValue("multipart/form-data; boundary=\(boundary)", forHTTPHeaderField: "Content-Type")
        let safeName = filename.replacingOccurrences(of: "\"", with: "'")
        var body = Data("--\(boundary)\r\nContent-Disposition: form-data; name=\"file\"; filename=\"\(safeName)\"\r\n".utf8)
        body.append(Data("Content-Type: \(contentType)\r\n\r\n".utf8))
        body.append(data)
        body.append(Data("\r\n--\(boundary)--\r\n".utf8))
        request.httpBody = body
        return try Self.decoder.decode(AttachmentRef.self, from: await self.data(for: request))
    }

    public func answer(correlationId: String, optionId: String?, outcome: String?, text: String?) async throws {
        var body: [String: Any] = ["correlation_id": correlationId]
        if let optionId { body["option_id"] = optionId }
        if let outcome { body["outcome"] = outcome }
        if let text { body["text"] = text }
        _ = try await data(for: request("answer", method: "POST", body: body))
    }

    public func conversation(
        peer: String, zoom: Zoom, types: [ActivityType], cursor: ConversationCursor, limit: Int
    ) async throws -> ConversationPage {
        var query = [
            URLQueryItem(name: "peer", value: peer), URLQueryItem(name: "zoom", value: zoom.rawValue),
            URLQueryItem(name: "limit", value: String(limit)),
        ]
        if zoom == .all, !types.isEmpty { query.append(URLQueryItem(name: "types", value: types.map(\.rawValue).joined(separator: ","))) }
        switch cursor {
        case .newest: break
        case .before(let older): query.append(URLQueryItem(name: "before", value: older))
        case .after(let newer): query.append(URLQueryItem(name: "after", value: newer))
        case .around(let id): query.append(URLQueryItem(name: "around", value: id))
        }
        let data = try await projection(request("conversation", query: query))
        return try Self.decoder.decode(ConversationPageWire.self, from: data).page
    }

    public func conversations() async throws -> ConversationList {
        let wire = try Self.decoder.decode(ConversationsWire.self, from: try await projection(request("conversations")))
        return ConversationList(
            conversations: wire.conversations.elements, canForward: wire.capabilities?["forward"] == true,
            hasOutboundState: wire.capabilities?["outbound_state"] == true)
    }

    /// The front door (gateway step 2; a tracked ask since daemon #753). A
    /// reply passes no `to` with `inReplyTo`, so it goes to the item's agent
    /// (an explicit `to` wins over it). The response's `peer` is the
    /// conversation the message sits in.
    public func postConversation(_ post: ConversationPost) async throws -> ConversationSent {
        var body: [String: Any] = ["text": post.text, "idempotency_key": post.idempotencyKey, "surface": Self.inboxSurface]
        if let to = post.to { body["to"] = to }
        if let inReplyTo = post.inReplyTo { body["in_reply_to"] = inReplyTo }
        if let forward = post.forward { body["forward"] = forward }
        if !post.attachments.isEmpty { body["attachments"] = post.attachments.map(\.payload) }
        let data = try await projection(request("conversation", method: "POST", body: body))
        return try Self.decoder.decode(ConversationSent.self, from: data)
    }

    /// A projection route's body. A daemon from before the projection has no
    /// such route: its router answers a plain-text 404, which says "update",
    /// where a JSON 404 is about the peer or the item asked for.
    private func projection(_ request: URLRequest) async throws -> Data {
        let (data, response) = try await session.data(for: request)
        if let http = response as? HTTPURLResponse, http.statusCode == 404,
            (try? JSONSerialization.jsonObject(with: data)) == nil
        {
            throw ConversationUnsupported()
        }
        try Self.check(response, data: data)
        return data
    }

    /// The newest page of the inbox, plus every ask still waiting on the human
    /// however old (`needs_reply=1`, daemon #722): an open ask past the page
    /// would otherwise drop out of Needs you. A daemon that predates the
    /// filter ignores it; only open asks are kept from its answer either way.
    public func inbox() async throws -> [InboxItem] {
        async let page = data(for: request("inbox", query: [URLQueryItem(name: "limit", value: "100")]))
        async let open = data(for: request("inbox", query: [URLQueryItem(name: "needs_reply", value: "1")]))
        var items = try Self.decoder.decode(InboxPage.self, from: try await page).items.elements
        let older = (try? Self.decoder.decode(InboxPage.self, from: try await open).items.elements) ?? []
        let known = Set(items.map(\.id))
        items += older.filter { $0.needsReply && !known.contains($0.id) }
        return items
    }

    public func markRead(itemId: String) async throws {
        _ = try await data(for: request("inbox/\(itemId)/read", method: "POST", body: ["surface": Self.inboxSurface]))
    }

    public func reply(itemId: String, text: String, optionId: String?) async throws {
        var body: [String: Any] = ["surface": Self.inboxSurface, "text": text]
        if let optionId { body["option_id"] = optionId }
        _ = try await data(for: request("inbox/\(itemId)/reply", method: "POST", body: body))
    }

    /// The summary view, a page at a time: the full view carries each job's
    /// provenance and runner, tens of megabytes on a busy daemon.
    public func jobs(group: JobGroup, cursor: String?) async throws -> JobsPage {
        var query = [
            URLQueryItem(name: "view", value: "summary"), URLQueryItem(name: "limit", value: "100"),
            URLQueryItem(name: "group", value: group.rawValue),
        ]
        if let cursor { query.append(URLQueryItem(name: "cursor", value: cursor)) }
        return try Self.decoder.decode(JobsPage.self, from: await data(for: request("jobs", query: query)))
    }

    private func jobSegment(_ id: String) throws -> String {
        guard id.range(of: "^[A-Za-z0-9_-]+$", options: .regularExpression) != nil else { throw MeshError.invalidURL }
        return id
    }

    public func jobRuns(calendarId: String, cursor: String?) async throws -> JobRunsPage {
        var query = [URLQueryItem(name: "limit", value: "12")]
        if let cursor { query.append(URLQueryItem(name: "cursor", value: cursor)) }
        return try Self.decoder.decode(
            JobRunsPage.self, from: await data(for: request("jobs/\(jobSegment(calendarId))/runs", query: query)))
    }

    public func jobStatus(id: String) async throws -> JobStatus {
        struct Envelope: Decodable { var status: JobStatus }
        return try Self.decoder.decode(Envelope.self, from: await data(for: request("jobs/\(jobSegment(id))/status"))).status
    }

    public func jobResult(id: String) async throws -> JobResult {
        struct Envelope: Decodable { var result: JobResult }
        return try Self.decoder.decode(Envelope.self, from: await data(for: request("jobs/\(jobSegment(id))/result"))).result
    }

    public func recurringJob(id: String) async throws -> RecurringJob {
        struct Envelope: Decodable { var status: RecurringJob }
        return try Self.decoder.decode(Envelope.self, from: await data(for: request("jobs/\(jobSegment(id))/status"))).status
    }

    public func registerDevice(token: String, environment: String, name: String) async throws {
        _ = try await data(for: request("push/devices", method: "POST", body: ["token": token, "environment": environment, "name": name]))
    }

    /// A relay-owned route: the relay, not the daemon, checks the nonce.
    public func verifyDevice(token: String, nonce: String) async throws {
        _ = try await data(for: request("push/devices/verify", method: "POST", body: ["token": token, "nonce": nonce]))
    }

    private struct PeersEnvelope: Decodable {
        var peers: Lossy<Peer>
    }

    private struct InboxPage: Decodable {
        var items: Lossy<InboxItem>
    }
}

/// `text/event-stream` framing: the daemon writes one JSON object per `data:` line.
enum ServerSentEvents {
    static func payload(_ line: String) -> String? {
        guard line.hasPrefix("data:") else { return nil }
        let payload = line.dropFirst(5).trimmingCharacters(in: .whitespaces)
        return payload.isEmpty ? nil : payload
    }
}
