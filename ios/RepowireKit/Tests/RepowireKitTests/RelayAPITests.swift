import Foundation
import Testing

@testable import RepowireKit

/// Serves canned responses and records requests, keyed per test via a header.
final class StubProtocol: URLProtocol, @unchecked Sendable {
    nonisolated(unsafe) static var handlers: [String: (URLRequest) -> (Int, Data)] = [:]
    nonisolated(unsafe) static var seen: [String: [URLRequest]] = [:]
    static let lock = NSLock()

    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

    override func startLoading() {
        let id = request.url?.host() ?? ""
        var captured = request
        if let stream = request.httpBodyStream {
            stream.open()
            var body = Data()
            let buffer = UnsafeMutablePointer<UInt8>.allocate(capacity: 4096)
            while stream.hasBytesAvailable {
                let n = stream.read(buffer, maxLength: 4096)
                if n <= 0 { break }
                body.append(buffer, count: n)
            }
            buffer.deallocate()
            stream.close()
            captured.httpBody = body
        }
        Self.lock.lock()
        Self.seen[id, default: []].append(captured)
        let handler = Self.handlers[id]
        Self.lock.unlock()
        let (status, data) = handler?(captured) ?? (404, Data())
        guard let url = request.url, let response = HTTPURLResponse(url: url, statusCode: status, httpVersion: nil, headerFields: nil)
        else {
            client?.urlProtocol(self, didFailWithError: URLError(.badURL))
            return
        }
        client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: data)
        client?.urlProtocolDidFinishLoading(self)
    }

    override func stopLoading() {}

    static func api(_ host: String, _ handler: @escaping (URLRequest) -> (Int, Data)) -> RelayAPI {
        lock.lock()
        handlers[host] = handler
        lock.unlock()
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [StubProtocol.self]
        let base = URL(string: "https://\(host)") ?? URL(fileURLWithPath: "/")
        return RelayAPI(baseURL: base, key: "rw_test_key_123", session: URLSession(configuration: config))
    }

    static func requests(_ host: String) -> [URLRequest] {
        lock.lock()
        defer { lock.unlock() }
        return seen[host] ?? []
    }
}

private func json(_ text: String) -> Data { Data(text.utf8) }

@Suite struct RelayAPITests {
    @Test func `validates the key against the relay's daemon list`() async throws {
        let api = StubProtocol.api("auth.test") { _ in (200, json(#"[{"daemon_id":"studio"}]"#)) }
        try await api.validate()
        let request = try #require(StubProtocol.requests("auth.test").first)
        #expect(request.value(forHTTPHeaderField: "X-API-Key") == "rw_test_key_123")
        #expect(request.value(forHTTPHeaderField: "Cookie") == "rw_token=rw_test_key_123")
        #expect(request.url?.path() == "/api/v1/daemons")
        await #expect(throws: MeshError.noDaemon) {
            try await StubProtocol.api("nodaemon.test") { _ in (200, json("[]")) }.validate()
        }
    }

    @Test(arguments: [
        #"[{"peer_id":"p1","name":"backend","status":"online"}]"#,
        #"{"peers":[{"peer_id":"p1","name":"backend","status":"online"}]}"#,
    ])
    func `decodes peers bare or wrapped`(body: String) async throws {
        let host = "peers\(body.count).test"
        let peers = try await StubProtocol.api(host) { _ in (200, json(body)) }.peers()
        #expect(peers.map(\.name) == ["backend"])
    }

    @Test func `skips malformed events instead of failing the feed`() async throws {
        let api = StubProtocol.api("events.test") { _ in
            (
                200,
                json(
                    #"[{"id":"1","type":"ask","timestamp":"t","correlation_id":"c1"},{"bogus":true},{"id":"2","type":"ack","timestamp":"t","correlation_id":"c1"}]"#
                )
            )
        }
        let events = try await api.events(since: "0")
        #expect(events.map(\.id) == ["1", "2"])
        #expect(events.first?.correlationId == "c1")
        #expect(StubProtocol.requests("events.test").first?.url?.query() == "since=0")
    }

    @Test func `maps relay failures to readable errors`() async throws {
        await #expect(throws: MeshError.unauthorized) {
            try await StubProtocol.api("e401.test") { _ in (401, json(#"{"detail":"Invalid API key"}"#)) }.peers()
        }
        await #expect(throws: MeshError.noDaemon) {
            try await StubProtocol.api("e502.test") { _ in (502, json(#"{"detail":"No daemon connected"}"#)) }.peers()
        }
        await #expect(throws: MeshError.server(status: 500, message: "boom")) {
            try await StubProtocol.api("e500.test") { _ in (500, json(#"{"detail":"boom"}"#)) }.jobs(group: .active, cursor: nil)
        }
    }

    @Test func `asks for a page of a job group in the summary view`() async throws {
        let api = StubProtocol.api("jobs.test") { _ in (200, json(#"{"work":[{"job_id":"j1","state":"running"}],"next_cursor":"c2"}"#)) }
        let page = try await api.jobs(group: .active, cursor: nil)
        #expect(page.work.map(\.id) == ["j1"])
        #expect(page.paged)
        #expect(page.nextCursor == "c2")
        let request = try #require(StubProtocol.requests("jobs.test").first)
        #expect(request.url?.path() == "/jobs")
        #expect(request.url?.query() == "view=summary&limit=100&group=active")
    }

    @Test func `a null cursor is the last page; a missing key is an older daemon`() async throws {
        let last = try await StubProtocol.api("jobs-last.test") { _ in (200, json(#"{"work":[],"next_cursor":null}"#)) }
            .jobs(group: .closed, cursor: "c2")
        #expect(last.paged && last.nextCursor == nil)
        #expect(StubProtocol.requests("jobs-last.test").first?.url?.query()?.hasSuffix("&cursor=c2") == true)
        let complete = try await StubProtocol.api("jobs-old.test") { _ in (200, json(#"{"work":[{"job_id":"a","state":"failed"}]}"#)) }
            .jobs(group: .active, cursor: nil)
        #expect(!complete.paged)
        #expect(JobGroup.attention.contains(complete.work[0]))
    }

    @Test func `uploads a file as multipart`() async throws {
        let api = StubProtocol.api("upload.test") { _ in
            (
                200,
                json(
                    #"{"id":"a1","path":"/home/u/.repowire/attachments/a1.png","filename":"shot.png","size":3,"content_type":"image/png"}"#)
            )
        }
        let ref = try await api.upload(Data([1, 2, 3]), filename: "shot.png", contentType: "image/png")
        #expect(ref.path == "/home/u/.repowire/attachments/a1.png")
        let upload = try #require(StubProtocol.requests("upload.test").first)
        #expect(upload.value(forHTTPHeaderField: "Content-Type")?.hasPrefix("multipart/form-data; boundary=") == true)
        #expect(String(decoding: upload.httpBody ?? Data(), as: UTF8.self).contains(#"name="file"; filename="shot.png""#))
    }

    @Test func `refuses a file over the daemon's limit before sending it`() async throws {
        let api = StubProtocol.api("big.test") { _ in (200, json("{}")) }
        await #expect(throws: MeshError.attachmentTooLarge(bytes: AttachmentRef.maxBytes + 1)) {
            _ = try await api.upload(Data(count: AttachmentRef.maxBytes + 1), filename: "big.mov", contentType: "video/quicktime")
        }
        #expect(StubProtocol.requests("big.test").isEmpty)
    }

    @Test func `registers push devices with the daemon`() async throws {
        let api = StubProtocol.api("push.test") { _ in (200, json(#"{"ok":true}"#)) }
        try await api.registerDevice(token: "abc", environment: "sandbox", name: "phone")
        let request = try #require(StubProtocol.requests("push.test").first)
        #expect(request.url?.path() == "/push/devices")
    }

    @Test func `echoes the possession nonce to the relay`() async throws {
        let api = StubProtocol.api("verify.test") { _ in (200, json(#"{"ok":true,"bound":true}"#)) }
        try await api.verifyDevice(token: "abc", nonce: "pv_1")
        let request = try #require(StubProtocol.requests("verify.test").first)
        let body = try #require(try JSONSerialization.jsonObject(with: request.httpBody ?? Data()) as? [String: Any])
        #expect(request.url?.path() == "/push/devices/verify")
        #expect(body["nonce"] as? String == "pv_1")
    }

    @Test func `reads the inbox and replies as the ios surface`() async throws {
        let api = StubProtocol.api("inbox.test") { request in
            if request.url?.path() == "/inbox" {
                return (
                    200,
                    json(
                        #"{"human":"human","items":[{"id":"inb-1","kind":"ask","from":"ci","text":"ship?","created_at":"2026-11-25T10:00:00.000Z","read":false,"replied":false,"correlation_id":"ask-1","pushes":[]},{"broken":true}]}"#
                    )
                )
            }
            return (200, json(#"{"ok":true,"action":"acked"}"#))
        }
        let items = try await api.inbox()
        #expect(items.map(\.id) == ["inb-1"])
        #expect(items.first?.correlationId == "ask-1")
        try await api.markRead(itemId: "inb-1")
        try await api.reply(itemId: "inb-1", text: "yes", optionId: nil)
        let requests = StubProtocol.requests("inbox.test")
        // The newest page and every open ask, concurrently, then read and reply.
        #expect(requests.map { $0.url?.path() } == ["/inbox", "/inbox", "/inbox/inb-1/read", "/inbox/inb-1/reply"])
        #expect(Set(requests.prefix(2).compactMap { $0.url?.query() }) == ["limit=100", "needs_reply=1"])
        let reply = try #require(try JSONSerialization.jsonObject(with: requests[3].httpBody ?? Data()) as? [String: Any])
        #expect(reply["surface"] as? String == "ios")
        #expect(reply["text"] as? String == "yes")
    }

    @Test func `keeps an open ask older than the newest page`() async throws {
        let api = StubProtocol.api("inbox-open.test") { request in
            let item = { (id: String, replied: Bool) in
                #"{"id":"\#(id)","kind":"ask","from":"ci","text":"q","created_at":"","read":true,"replied":\#(replied),"correlation_id":"c-\#(id)"}"#
            }
            if request.url?.query() == "needs_reply=1" {
                return (200, json(#"{"items":[\#(item("old", false)),\#(item("closed", true))]}"#))
            }
            return (200, json(#"{"items":[\#(item("new", false))]}"#))
        }
        // The old open ask joins the page; a closed one from a daemon that
        // ignores the filter does not.
        #expect(try await api.inbox().map(\.id) == ["new", "old"])
    }

    @Test func `forward and mail show only when the daemon says it can`() async throws {
        let current = StubProtocol.api("caps-new.test") { _ in
            (200, json(#"{"conversations":[],"capabilities":{"forward":true,"outbound_state":true,"mail":true}}"#))
        }
        let list = try await current.conversations()
        #expect(list.canForward && list.hasOutboundState && list.hasMail)
        let older = StubProtocol.api("caps-old.test") { _ in (200, json(#"{"conversations":[]}"#)) }
        #expect(try await older.conversations() == ConversationList(conversations: []))
    }

    @Test func `an agent's session grants read, and an older daemon has none`() async throws {
        let current = StubProtocol.api("grants.test") { request in
            #expect(request.url?.path.hasSuffix("/peers/p-backend/approval-grants") == true)
            return (
                200,
                json(
                    #"{"grants":[{"id":"grant-1","peer_id":"p-backend","session_id":"s-1","tool":"Bash","granted_at":"2026-12-08T10:00:00Z","granted_via":"ios"}]}"#
                )
            )
        }
        let grants = try await current.approvalGrants(peerId: "p-backend", machine: nil)
        #expect(grants.map(\.tool) == ["Bash"] && grants.first?.grantedVia == "ios" && grants.first?.grantedDate != nil)
        let older = StubProtocol.api("grants-old.test") { _ in (404, json(#"{"error":"not found"}"#)) }
        #expect(try await older.approvalGrants(peerId: "p-backend", machine: nil).isEmpty)
    }

    @Test func `session changes keep their peer ids as sent, and an older daemon has none`() async throws {
        let current = StubProtocol.api("changes.test") { request in
            #expect(request.url?.path.hasSuffix("/peers/changes") == true)
            return (200, json(#"{"changes":{"peer_back_end":{"session_id":"s1","added":120,"removed":34,"files":5}}}"#))
        }
        let changes = try await current.sessionChanges(machine: nil)
        #expect(changes == ["peer_back_end": SessionChanges(sessionId: "s1", added: 120, removed: 34, files: 5)])
        let older = StubProtocol.api("changes-old.test") { _ in (404, json(#"{"error":"not found"}"#)) }
        #expect(try await older.sessionChanges(machine: nil).isEmpty)
    }

    @Test func `a daemon without conversations says it needs an update`() async throws {
        let old = StubProtocol.api("conv-old.test") { _ in (404, Data("404 page not found\n".utf8)) }
        await #expect(throws: ConversationUnsupported.self) {
            _ = try await old.conversation(peer: "*", zoom: .direct, types: [], cursor: .newest, limit: 50)
        }
        await #expect(throws: ConversationUnsupported.self) { _ = try await old.conversations() }
        // A JSON 404 is about the peer or item asked for, not the daemon's age.
        let current = StubProtocol.api("conv-404.test") { _ in (404, json(#"{"error":"unknown peer"}"#)) }
        await #expect(throws: MeshError.self) {
            _ = try await current.conversation(peer: "nobody", zoom: .direct, types: [], cursor: .newest, limit: 50)
        }
    }

    @Test func `the front door posts with a key and the ios surface`() async throws {
        let api = StubProtocol.api("conv-post.test") { _ in
            (200, json(#"{"ok":true,"id":"inb-1","peer":"p1","answered":"acked","correlation_id":"ask-1","duplicate":false}"#))
        }
        let sent = try await api.postConversation(ConversationPost(text: "yes", to: nil, inReplyTo: "inb-1", idempotencyKey: "k1"))
        #expect(sent.answered == "acked" && sent.correlationId == "ask-1" && sent.duplicate == false)
        let request = try #require(StubProtocol.requests("conv-post.test").first)
        let body = try #require(try JSONSerialization.jsonObject(with: request.httpBody ?? Data()) as? [String: Any])
        #expect(request.httpMethod == "POST" && request.url?.path() == "/conversation")
        #expect(body["idempotency_key"] as? String == "k1" && body["surface"] as? String == "ios" && body["to"] == nil)
    }

    @Test func `a post carries an uploaded file by its reference`() async throws {
        let api = StubProtocol.api("conv-att.test") { _ in
            (200, json(#"{"ok":true,"id":"inb-2","peer":"p1","duplicate":false}"#))
        }
        let ref = AttachmentRef(
            id: "a1", path: "/home/u/.repowire/attachments/a1.png", filename: "shot.png", size: 3, contentType: "image/png")
        _ = try await api.postConversation(ConversationPost(text: "see this", to: "p1", idempotencyKey: "k2", attachments: [ref]))
        let request = try #require(StubProtocol.requests("conv-att.test").first)
        let body = try #require(try JSONSerialization.jsonObject(with: request.httpBody ?? Data()) as? [String: Any])
        let sent = try #require(body["attachments"] as? [[String: Any]])
        #expect(sent.first?["path"] as? String == "/home/u/.repowire/attachments/a1.png")
    }

    @Test func `a forward names the item, the agent and the note`() async throws {
        let api = StubProtocol.api("conv-fwd.test") { _ in
            (200, json(#"{"ok":true,"id":"inb-9","peer":"p2","forwarded":"delegated","correlation_id":"ask-9","duplicate":false}"#))
        }
        let sent = try await api.postConversation(
            ConversationPost(text: "can you take this?", to: "p1", forward: "inb-9", idempotencyKey: "k2"))
        #expect(sent.forwarded == "delegated" && sent.correlationId == "ask-9")
        let request = try #require(StubProtocol.requests("conv-fwd.test").first)
        let body = try #require(try JSONSerialization.jsonObject(with: request.httpBody ?? Data()) as? [String: Any])
        #expect(body["forward"] as? String == "inb-9" && body["to"] as? String == "p1" && body["text"] as? String == "can you take this?")
        #expect(body["in_reply_to"] == nil && body["surface"] as? String == "ios")
    }

    @Test func `machines list home first, and an older relay's daemons count`() async throws {
        let current = StubProtocol.api("machines-new.test") { _ in
            (
                200,
                json(
                    #"{"machines":[{"id":"build-box","capabilities":{"spawn":true}},{"id":"studio","capabilities":{}}],"home_id":"studio"}"#
                )
            )
        }
        let list = try await current.machines()
        #expect(list.map(\.id) == ["studio", "build-box"] && list[1].canSpawn)
        let older = StubProtocol.api("machines-old.test") { request in
            request.url?.path() == "/api/v1/machines"
                ? (404, json(#"{"error":"not found"}"#)) : (200, json(#"[{"daemon_id":"studio","connected_at":"2026-12-02T10:00:00Z"}]"#))
        }
        #expect(try await older.machines().map(\.id) == ["studio"])
    }

    @Test func `a machine takes attachments only when its descriptor says so`() async throws {
        let api = StubProtocol.api("machines-files.test") { _ in
            (
                200,
                json(
                    #"{"machines":[{"id":"studio","capabilities":{"remote_attachments":true}},{"id":"old-box","capabilities":{"spawn":true}},{"id":"bare"}],"home_id":"studio"}"#
                )
            )
        }
        let list = try await api.machines()
        #expect(list.map(\.takesAttachments) == [true, false, false])
    }

    @Test func `a machine is named on every request to it, home on none`() async throws {
        let rows =
            #"{"peers":[{"peer_id":"p1","name":"a","status":"online","machine":"build-box"},"#
            + #"{"peer_id":"p2","name":"b","status":"online","machine":"studio"}]}"#
        let api = StubProtocol.api("machine-header.test") { _ in (200, json(rows)) }
        let remote = try await api.peers(machine: "build-box")
        // Every row it answers is that machine's, whatever host a row names
        // (a container's hostname, a configured daemon_id).
        #expect(remote.map(\.peerId) == ["p1", "p2"] && remote.allSatisfy { $0.machineId == "build-box" })
        _ = try await api.peers()
        let sent = StubProtocol.requests("machine-header.test")
        #expect(sent.first?.value(forHTTPHeaderField: "X-Repowire-Machine") == "build-box")
        #expect(sent.last?.value(forHTTPHeaderField: "X-Repowire-Machine") == nil)
    }

    @Test func `home's remote ids come with the agent they name`() throws {
        let item = try RelayAPI.decoder.decode(
            InboxItem.self,
            from: Data(
                #"{"id":"inb-1","kind":"answer","from":"gpu-runner","from_peer_id":"remote:build-box:p-gpu","#
                    .appending(#""from_remote":{"machine":"build-box","peer_id":"p-gpu"},"text":"hi","created_at":"","#)
                    .appending(#""read":false,"replied":false}"#)
                    .utf8))
        #expect(item.fromRemote == RemoteRef(machine: "build-box", peerId: "p-gpu"))
        let addressed = try RelayAPI.decoder.decode(
            RemoteRef.self, from: Data(#"{"machine":"build-box","peer_id":"p-gpu","address":"p-gpu@build-box"}"#.utf8))
        #expect(addressed.address == "p-gpu@build-box" && RemoteRef(machine: "a", peerId: "p1").address == nil)
        #expect(
            MeshError.server(status: 404, message: "Unknown peer: nobody on build-box").errorDescription
                == "Unknown peer: nobody on build-box")
        // No address from the daemon: the app says so rather than guess one.
        #expect(
            MeshError.unaddressable("@gpu-runner@build-box").errorDescription
                == "Can't send to @gpu-runner@build-box: its machine didn't say where. Update Repowire there.")
        #expect(MeshError.server(status: 503, message: "Peer x@m has no live connection").said == "Peer x@m has no live connection")
        let event = try RelayAPI.decoder.decode(
            MeshEvent.self,
            from: Data(
                #"{"id":"1","type":"query","timestamp":"","peer_id":"remote:a:p1","remote":{"machine":"a","peer_id":"p1"},"#
                    .appending(#""to_peer_id":"remote:b:p2","to_remote":{"machine":"b","peer_id":"p2"}}"#).utf8))
        #expect(event.remote?.peerId == "p1" && event.toRemote?.machine == "b" && event.fromRemote == nil)
        let row = try RelayAPI.decoder.decode(
            ConversationSummary.self,
            from: Data(
                #"{"peer":"remote:a:p1","remote":{"machine":"a","peer_id":"p1"},"display_name":"x","unread_count":0,"open_asks_count":0}"#
                    .utf8))
        #expect(row.remote == RemoteRef(machine: "a", peerId: "p1"))
    }

    @Test func `a cut item's full text is pulled by its id`() async throws {
        let api = StubProtocol.api("item-body.test") { request in
            request.url?.path.hasSuffix("/inbox/inb-7") == true
                ? (200, json(#"{"id":"inb-7","text":"the whole reply"}"#)) : (200, json(#"{"id":"msg-7","body":"the whole message"}"#))
        }
        #expect(try await api.itemBody(id: "inb-7") == "the whole reply")
        #expect(try await api.itemBody(id: "msg-7") == "the whole message")
        #expect(try await api.itemBody(id: "turn-7") == nil)
        #expect(StubProtocol.requests("item-body.test").compactMap(\.url?.path) == ["/inbox/inb-7", "/messages/msg-7"])
    }

    @Test func `a conversation item carries its full text and whether it was cut`() throws {
        let item = try RelayAPI.decoder.decode(
            ConversationItem.self,
            from: Data(
                #"{"id":"inb-9","source":"inbox","kind":"message","type":"message","peer":"p1","from":{"name":"a"},"#
                    .appending(#""excerpt":"Status …","text":"Status on everything","text_cut":true,"created_at":""}"#).utf8))
        #expect(item.text == "Status on everything" && item.textCut == true)
    }

    @Test func `the fixture cuts excerpts as the daemon does`() {
        #expect(FixtureMesh.excerpt("short\nand two lines") == "short and two lines")
        let long = FixtureMesh.excerpt(String(repeating: "a ", count: 300))
        #expect(long.count == 200 && long.hasSuffix("…"))
    }

    @Test func `a party with nothing to name it is no recipient`() {
        #expect(!Party(peerId: nil, name: "", role: nil).isRecipient)
        #expect(Party(peerId: "p1", name: "", role: nil).isRecipient)
        #expect(Party(peerId: nil, name: "docs", role: nil).isRecipient)
        #expect(Party(peerId: nil, name: "", role: "human").isRecipient)
        var remote = Party(peerId: nil, name: "", role: nil)
        remote.remote = RemoteRef(machine: "build-box", peerId: "p9")
        #expect(remote.isRecipient)
    }

    @Test func `the daemon's friendly labels decode everywhere a name shows (#857)`() throws {
        let peer = try RelayAPI.decoder.decode(
            Peer.self, from: Data(#"{"peer_id":"p1","name":"repowire-3-claude-code","status":"online","label":"Repowire 3"}"#.utf8))
        #expect(peer.label == "Repowire 3" && peer.wireName == "repowire-3-claude-code")
        let item = try RelayAPI.decoder.decode(
            InboxItem.self,
            from: Data(
                #"{"id":"inb-1","kind":"notify","from":"bob-claude-code@desk","from_label":"Bob on desk","text":"","created_at":"","#
                    .appending(#""read":false,"replied":false}"#).utf8))
        #expect(item.fromLabel == "Bob on desk")
        let row = try RelayAPI.decoder.decode(
            ConversationSummary.self,
            from: Data(
                #"{"peer":"p1","display_name":"repowire-3-claude-code","label":"Repowire 3","unread_count":0,"open_asks_count":0}"#.utf8))
        #expect(row.label == "Repowire 3")
        let conv = try RelayAPI.decoder.decode(
            ConversationItem.self,
            from: Data(
                #"{"id":"i","source":"inbox","kind":"message","type":"message","peer":"p1","peer_label":"Repowire 3","#
                    .appending(#""from":{"name":"repowire-3-claude-code","label":"Repowire 3"},"excerpt":"","created_at":""}"#).utf8))
        #expect(conv.peerLabel == "Repowire 3" && conv.from.label == "Repowire 3")
        let human = try RelayAPI.decoder.decode(Peer.self, from: Data(#"{"peer_id":"h","name":"human","status":"online"}"#.utf8))
        #expect(human.label == nil, "The human and bridges get no label")
    }

    @Test func `every machine's agents come in one read, the other machine's marked by self (#820)`() async throws {
        let body =
            #"{"self":"studio","partial":["spare"],"peers":[{"peer_id":"p1","name":"web","status":"online","machine":"studio","label":"Web"},"#
            + #"{"peer_id":"p2","name":"bob@desk","display_name":"bob@desk","status":"online","machine":"desk","#
            + #""address":"p2@desk","label":"Bob on desk"}]}"#
        let api = StubProtocol.api("every-peer.test") { _ in (200, json(body)) }
        let every = try #require(try await api.everyPeer())
        #expect(every.selfId == "studio" && every.partial == ["spare"])
        #expect(every.peers.map(\.machineId) == [nil, "desk"])
        #expect(every.peers[1].label == "Bob on desk" && every.peers[1].address == "p2@desk" && every.peers[1].wireName == "bob@desk")
        #expect(StubProtocol.requests("every-peer.test").first?.url?.query == "machines=all")
        // A daemon before #820 ignores the query: no self, so the app reads each machine.
        let old = StubProtocol.api("every-peer-old.test") { _ in
            (200, json(#"{"peers":[{"peer_id":"p1","name":"web","status":"online"}]}"#))
        }
        #expect(try await old.everyPeer() == nil)
    }

    @Test func `a row read on its own machine takes the label every other machine shows`() async throws {
        let rows =
            #"{"peers":[{"peer_id":"p2","name":"bob","status":"online","label":"Bob","remote_label":"Bob on desk","address":"p2@desk"}]}"#
        let api = StubProtocol.api("remote-label.test") { _ in (200, json(rows)) }
        let peer = try #require(try await api.peers(machine: "desk").first)
        #expect(peer.label == "Bob on desk" && peer.address == "p2@desk" && peer.machineId == "desk")
        let named = #"{"peers":[{"peer_id":"p3","name":"ann","status":"online","remote_name":"ann@desk"}]}"#
        let given = StubProtocol.api("remote-name.test") { _ in (200, json(named)) }
        #expect(try await given.peers(machine: "desk").first?.remoteName == "ann@desk")
        // A daemon too old to send remote_name: made once, in the read.
        #expect(peer.remoteName == "bob@desk")
    }

    @Test func `a peer_status event carries its new status at the top level`() throws {
        let event = try RelayAPI.decoder.decode(
            MeshEvent.self,
            from: Data(
                #"{"id":"e9","type":"peer_status","timestamp":"2026-12-03T10:00:00Z","peer_id":"p1","peer_name":"web","status":"busy"}"#
                    .utf8))
        #expect(event.status == "busy" && event.peerId == "p1" && event.isLifecycle)
        let turn = try RelayAPI.decoder.decode(
            MeshEvent.self,
            from: Data(#"{"id":"e10","type":"peer_status","timestamp":"","peer_id":"p1","turn_state":"awaiting_input"}"#.utf8))
        #expect(turn.turnState == "awaiting_input" && turn.status == nil)
        #expect(event.turnState == nil, "Before #879: absent, so the row keeps its turn state")
    }

    @Test func `an error's sentence: detail, else error, else a nested detail`() {
        #expect(RelayAPI.errorSentence(Data(#"{"detail":"Unknown peer: x"}"#.utf8)) == "Unknown peer: x")
        #expect(RelayAPI.errorSentence(Data(#"{"error":"machine_offline","detail":{"x":1}}"#.utf8)) == "machine_offline")
        #expect(
            RelayAPI.errorSentence(Data(#"{"detail":{"detail":"Peer x has no live connection"}}"#.utf8)) == "Peer x has no live connection")
        #expect(RelayAPI.errorSentence(Data(#"{"detail":{"message":"held"}}"#.utf8)) == "held")
        #expect(RelayAPI.errorSentence(Data("not json".utf8)) == nil)
    }

    @Test func `machine lists join with and, no serial comma`() {
        #expect([String]().joinedWithAnd == "" && ["a"].joinedWithAnd == "a")
        #expect(["a", "b"].joinedWithAnd == "a and b" && ["a", "b", "c"].joinedWithAnd == "a, b and c")
    }

    @Test func `another machine's stream goes there by header`() async throws {
        let line = #"data: {"id":"1","type":"chat_turn","timestamp":"2026-12-02T10:00:00Z","peer_id":"p-gpu"}"#
        let api = StubProtocol.api("machine-stream.test") { _ in (200, Data("\(line)\n\n".utf8)) }
        var seen: [MeshEvent] = []
        for try await event in api.eventStream(since: nil, machine: "build-box") { seen.append(event) }
        #expect(seen.map(\.peerId) == ["p-gpu"])
        let sent = StubProtocol.requests("machine-stream.test")
        #expect(sent.first?.value(forHTTPHeaderField: "X-Repowire-Machine") == "build-box")
        #expect(sent.first?.url?.query?.contains("machine=") != true)
    }

    @Test func `a spawn with no circle sends none, for the daemon to decide`() async throws {
        let api = StubProtocol.api("spawn-nocircle.test") { _ in
            (200, json(#"{"ok":true,"display_name":"bench-claude-code"}"#))
        }
        _ = try await api.spawn(SpawnRequest(path: "~/bench", backend: "claude-code"), machine: "build-box")
        let request = try #require(StubProtocol.requests("spawn-nocircle.test").first)
        let body = try #require(try JSONSerialization.jsonObject(with: request.httpBody ?? Data()) as? [String: Any])
        #expect(body["circle"] == nil && body["path"] as? String == "~/bench")
    }

    @Test func `an offline machine says which`() async throws {
        let api = StubProtocol.api("machine-off.test") { _ in
            (404, json(#"{"error":"machine_offline","machine":"build-box","detail":"Machine build-box is not connected"}"#))
        }
        await #expect(throws: MeshError.machineOffline("build-box")) { _ = try await api.peers(machine: "build-box") }
        #expect(MeshError.machineOffline("build-box").errorDescription == "build-box is offline.")
    }

    @Test func `a daemon that is not the machine asked says so`() async throws {
        let api = StubProtocol.api("machine-mismatch.test") { _ in
            (421, json(#"{"error":"machine_mismatch","self":"studio","machine":"build-box"}"#))
        }
        await #expect(throws: MeshError.machineMismatch(reached: "studio", asked: "build-box")) {
            _ = try await api.peers(machine: "build-box")
        }
    }

    @Test func `home offline names the machines that are on`() async throws {
        let body =
            #"{"error":"home_offline","home_id":"studio","home_seen_at":"2026-12-02T10:00:00Z","machines":["build-box"],"#
            + #""detail":"Home machine studio is offline (last seen 2026-12-02T10:00:00Z). Name one of the online machines."}"#
        let api = StubProtocol.api("home-off.test") { _ in (503, json(body)) }
        let expected = HomeOffline(machines: [Machine(id: "build-box")], homeId: "studio", homeSeenAt: "2026-12-02T10:00:00Z")
        await #expect(throws: expected) { _ = try await api.peers() }
        let sentence = try #require(expected.errorDescription)
        #expect(sentence.hasPrefix("Your home machine, studio, is offline (last seen "))
        #expect(sentence.hasSuffix("). Your inbox and messages wait there until it is back."))
        // The relay's agent-facing detail never reaches a person.
        #expect(!sentence.contains("Name one of") && MeshError.server(status: 0, message: sentence).detail == nil)
        // No home_seen_at: no parenthesis rather than a blank.
        #expect(
            HomeOffline(machines: [], homeId: "studio").errorDescription
                == "Your home machine, studio, is offline. Your inbox and messages wait there until it is back.")
    }

    @Test func `a forward to another machine keeps the ask`() async throws {
        let api = StubProtocol.api("conv-kept.test") { _ in
            (200, json(#"{"ok":true,"id":"inb-3","peer":"p9@build-box","forwarded":"sent","kept_ask":"ask-3","duplicate":false}"#))
        }
        let sent = try await api.postConversation(ConversationPost(text: "", to: "p9@build-box", forward: "inb-3", idempotencyKey: "k3"))
        #expect(sent.forwarded == "sent" && sent.keptAsk == "ask-3")
    }

    @Test func `a send whose delivery is uncertain is accepted with its warning`() async throws {
        let api = StubProtocol.api("conv-uncertain.test") { _ in
            let body = #"{"ok":true,"id":"inb-4","peer":"remote:build-box:p9","duplicate":false,"#
            return (200, json(body + #""warning":"delivery to p9 is uncertain; do not resend"}"#))
        }
        let sent = try await api.postConversation(ConversationPost(text: "hi", to: "p9@build-box", idempotencyKey: "k4"))
        #expect(sent.id == "inb-4" && sent.warning == "delivery to p9 is uncertain; do not resend")
    }

    @Test(arguments: [("data: {\"id\":\"1\"}", "{\"id\":\"1\"}"), (": keepalive", nil), ("data:", nil)] as [(String, String?)])
    func `extracts sse data payloads`(line: String, expected: String?) {
        #expect(ServerSentEvents.payload(line) == expected)
    }
}

@Suite struct ModelTests {
    @Test func `derives open questions until acked`() {
        let question = AskQuestion(
            kind: "choice", prompt: "ok?", options: [QuestionOption(id: "y", title: "Yes")], blocking: true, scope: "tool_permission")
        let events = [
            MeshEvent(id: "1", type: "ask", from: "a", text: "first", correlationId: "c1", question: question),
            MeshEvent(id: "2", type: "ask", from: "b", text: "second", correlationId: "c2", question: question),
            MeshEvent(id: "3", type: "ask", from: "c", text: "no question", correlationId: "c3"),
            MeshEvent(id: "4", type: "ack", correlationId: "c1"),
        ]
        let pending = PendingQuestion.derive(from: events)
        #expect(pending.map(\.correlationId) == ["c2"])
        #expect(pending.first?.question.isApproval == true)
    }

    @Test(arguments: [
        ("repowire.io", "https://repowire.io"),
        ("https://relay.example.com/", "https://relay.example.com"),
        ("http://localhost:8080", "http://localhost:8080"),
    ])
    func `normalizes relay urls`(raw: String, expected: String) {
        #expect(Credentials.normalizedRelayURL(raw)?.absoluteString == expected)
    }

    @Test func `rejects implausible relay keys`() {
        #expect(Credentials.isPlausibleKey("rw_abcdefgh123"))
        #expect(!Credentials.isPlausibleKey("abc"))
        #expect(!Credentials.isPlausibleKey("rw_ has space"))
    }
}

@Suite struct FixtureMeshTests {
    /// The build box's answer, which the fixture sends about a second after a
    /// send: waited for, not slept for (CI runners are slower).
    private func remoteAnswer(_ mesh: FixtureMesh) async throws -> InboxItem {
        for _ in 0..<50 {
            if let answer = try await mesh.inbox().first(where: { $0.fromRemote != nil }) { return answer }
            try await Task.sleep(for: .milliseconds(100))
        }
        throw MeshError.server(status: 0, message: "no answer from the build box")
    }

    @Test func `an agent on another machine answers under home's remote id, its chat on its own stream`() async throws {
        let mesh = FixtureMesh()
        let home = mesh.eventStream(since: nil)
        let buildBox = mesh.eventStream(since: nil, machine: "build-box")
        try await Task.sleep(for: .milliseconds(20))
        let sent = try await mesh.postConversation(ConversationPost(text: "How fast?", to: "p-gpu@build-box", idempotencyKey: "k-gpu"))
        #expect(sent.peer == "remote:build-box:p-gpu")
        var remote = buildBox.makeAsyncIterator()
        #expect(try await remote.next()?.type == "chat_turn")
        var local = home.makeAsyncIterator()
        #expect(try await local.next()?.toPeerId == "remote:build-box:p-gpu")
        let reply = try await remoteAnswer(mesh)
        #expect(reply.fromRemote == RemoteRef(machine: "build-box", peerId: "p-gpu", address: "p-gpu@build-box"))
        #expect(try await mesh.events(since: nil).allSatisfy { $0.type != "chat_turn" })
    }

    @Test func `a send to another machine is mail: it opens nothing, the reply threads under it, and it stays sent`() async throws {
        let mesh = FixtureMesh()
        let sent = try await mesh.postConversation(ConversationPost(text: "How fast?", to: "p-gpu@build-box", idempotencyKey: "k-mail"))
        #expect(sent.correlationId == nil)
        let reply = try await remoteAnswer(mesh)
        #expect(reply.kind == "notify" && reply.correlationId == nil && reply.inReplyTo == sent.id)
        let page = try await mesh.conversation(peer: "*", zoom: .direct, types: [], cursor: .newest, limit: 50)
        let mine = page.items.first { $0.id == sent.id }
        #expect(mine?.state == "sent")
    }

    @Test func `before mail a send to another machine is an ask, answered`() async throws {
        let mesh = FixtureMesh(mail: false)
        let sent = try await mesh.postConversation(ConversationPost(text: "How fast?", to: "p-gpu@build-box", idempotencyKey: "k-ask"))
        let answer = try await remoteAnswer(mesh)
        #expect(sent.correlationId != nil && answer.kind == "answer" && answer.correlationId == sent.correlationId)
    }

    @Test func `an agent on another machine is sent to at its address, never home's remote: key`() async throws {
        let mesh = FixtureMesh()
        await #expect(throws: MeshError.self) {
            _ = try await mesh.postConversation(ConversationPost(text: "hi", to: "remote:build-box:p-gpu", idempotencyKey: "k-key"))
        }
        let sent = try await mesh.postConversation(ConversationPost(text: "hi", to: "p-gpu@build-box", idempotencyKey: "k-addr"))
        #expect(sent.peer == "remote:build-box:p-gpu")
        let answer = try await remoteAnswer(mesh)
        #expect(answer.fromRemote?.address == "p-gpu@build-box")
        // Forwarding to it: an open ask is copied, and stays yours.
        let ask = try #require(try await mesh.inbox().first(where: \.needsReply))
        let copied = try await mesh.postConversation(
            ConversationPost(text: "", to: answer.fromRemote?.address, forward: ask.id, idempotencyKey: "k-fwd"))
        #expect(copied.keptAsk == ask.correlationId && copied.forwarded == "sent")
    }

    @Test func `answering closes the question and streams the ack`() async throws {
        let mesh = FixtureMesh()
        let stream = mesh.eventStream(since: nil)
        try await Task.sleep(for: .milliseconds(20))
        let before = PendingQuestion.derive(from: try await mesh.events(since: nil))
        #expect(before.count == 2)
        try await mesh.answer(correlationId: "ask-backend-1", optionId: "allow", outcome: nil, text: nil)
        var iterator = stream.makeAsyncIterator()
        let streamed = try await iterator.next()
        #expect(streamed?.type == "ack")
        let after = PendingQuestion.derive(from: try await mesh.events(since: nil))
        #expect(after.map(\.correlationId) == ["ask-docs-1"])
    }
}

@Suite struct FixtureInboxTests {
    @Test func `answering a question marks its inbox item replied`() async throws {
        let mesh = FixtureMesh()
        try await mesh.answer(correlationId: "ask-backend-1", optionId: "allow", outcome: nil, text: nil)
        let item = try #require(try await mesh.inbox().first { $0.correlationId == "ask-backend-1" })
        #expect(item.replied && item.read)
    }

    @Test func `reading an item is shared state`() async throws {
        let mesh = FixtureMesh()
        try await mesh.markRead(itemId: "inb-1")
        #expect(try await mesh.inbox().first { $0.id == "inb-1" }?.read == true)
    }
}
