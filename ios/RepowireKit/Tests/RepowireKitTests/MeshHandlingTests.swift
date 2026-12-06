import Foundation
import Testing

@testable import RepowireKit

@Suite struct MeshHandlingTests {
    func scope(_ epoch: UInt64 = 1, machine: String = "owner", item: String = "inb-a", cid: String = "ask-a") -> MeshHandlingScope {
        .init(connectionGeneration: epoch, ownerMachine: machine, sourcePeerID: "peer-a", sourceItemID: item, correlationID: cid)
    }
    func decode(_ json: String) throws -> AskThread { try RelayAPI.decoder.decode(AskThread.self, from: Data(json.utf8)) }
    let body =
        #"{"id":"ask-a","kind":"ask","state":"closed","open":false,"from":{"peer_id":"","known":false,"private":true},"holder":{"peer_id":"retired-b","display_name":"old name","known":false},"via":[{"peer_id":"peer-a","known":true}],"protected":true,"protected_by":"unknown","stages":[{"seq":1,"stage":"delegated","peer":{"peer_id":"retired-b","known":false}},{"seq":2,"stage":"closed","peer":{"peer_id":"retired-b","known":false},"close_reason":"declined"}]}"#
    @Test func recordedPartiesRemainHistoricalNotResponderOrAddressability() throws {
        let read = try #require(MeshHandling.project(decode(body), responseScope: scope(), currentScope: scope()))
        #expect(read.asker?.canonicalPeerID == nil && read.asker?.private == true)
        #expect(read.recordedHandler?.canonicalPeerID == "retired-b" && read.recordedHandler?.known == false)
        #expect(read.priorHandlers.map(\.canonicalPeerID) == ["peer-a"])
        #expect(read.protected == true && read.protectedBy == "unknown")
        #expect(read.stages.last?.closeReason == "declined")
        #expect(!read.open && !read.stagesLimited)
    }
    @Test func exactCorrelationAndEpochMachineSourceAreRequired() throws {
        let thread = try decode(body)
        for different in [scope(2), scope(machine: "other"), scope(item: "inb-b"), scope(cid: "different")] {
            #expect(MeshHandling.project(thread, responseScope: scope(), currentScope: different) == nil)
        }
        for changed in [
            body.replacingOccurrences(of: "ask-a", with: "h-alias"),
            body.replacingOccurrences(of: #""kind":"ask""#, with: #""kind":"notify""#),
        ] {
            #expect(MeshHandling.project(try decode(changed), responseScope: scope(), currentScope: scope()) == nil)
        }
    }
    @Test func legacyStatusOnlyRemainsReadableWithoutInventingHandling() throws {
        let thread = try decode(#"{"state":"delivered","open":true,"holder_turns":3}"#)
        #expect(thread.isDelivered && thread.holderTurns == 3)
        #expect(MeshHandling.project(thread, responseScope: scope(), currentScope: scope()) == nil)
        let fixture = AskThread(state: "pending", open: true)
        #expect(fixture.id == nil && fixture.from == nil)
    }
    @Test func snapshotUsesServerHandlerNotFailedStageAndCapsSourceOrder() throws {
        var thread = try decode(body)
        // A failed attempt remains a source stage; handler is server-reduced.
        let failed = #"{"seq":3,"stage":"delegate_failed","peer":{"peer_id":"attempted-c","known":true}}"#
        let stage = try RelayAPI.decoder.decode(RecordedWireStage.self, from: Data(failed.utf8))
        thread.stages = Array(repeating: stage, count: 260)
        let read = try #require(MeshHandling.project(thread, responseScope: scope(), currentScope: scope()))
        #expect(read.recordedHandler?.canonicalPeerID == "retired-b")
        #expect(read.stages.count == 256 && read.omittedStages == 4 && read.stagesLimited)
        thread.stages = nil
        #expect(MeshHandling.project(thread, responseScope: scope(), currentScope: scope())?.stagesLimited == true)
    }
}

private final class MeshHandlingProtocol: URLProtocol, @unchecked Sendable {
    struct Reply: Sendable {
        var status = 200
        var headers: [String: String] = [:]
        var chunks: [Data] = []
        var finish = true
        var redirect: URL?
    }
    nonisolated(unsafe) static var handlers: [String: @Sendable (URLRequest) -> Reply] = [:]
    nonisolated(unsafe) static var seen: [String: [URLRequest]] = [:]
    static let lock = NSLock()
    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }
    override func startLoading() {
        let host = request.url?.host ?? ""
        Self.lock.lock()
        Self.seen[host, default: []].append(request)
        let handler = Self.handlers[host]
        Self.lock.unlock()
        guard let reply = handler?(request), let url = request.url,
            let response = HTTPURLResponse(url: url, statusCode: reply.status, httpVersion: "HTTP/1.1", headerFields: reply.headers)
        else { return }
        if let redirect = reply.redirect {
            var next = request
            next.url = redirect
            client?.urlProtocol(self, wasRedirectedTo: next, redirectResponse: response)
            client?.urlProtocolDidFinishLoading(self)
            return
        }
        client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
        for data in reply.chunks { client?.urlProtocol(self, didLoad: data) }
        if reply.finish { client?.urlProtocolDidFinishLoading(self) }
    }
    override func stopLoading() {}
}

@Suite struct MeshHandlingReadTests {
    private func fixture(_ handler: @escaping @Sendable (URLRequest) -> MeshHandlingProtocol.Reply) throws -> (RelayAPI, String) {
        let host = UUID().uuidString.lowercased() + ".invalid"
        MeshHandlingProtocol.lock.lock()
        MeshHandlingProtocol.handlers[host] = handler
        MeshHandlingProtocol.lock.unlock()
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [MeshHandlingProtocol.self]
        return (
            RelayAPI(baseURL: try #require(URL(string: "https://\(host)")), key: "fixture-key", session: URLSession(configuration: config)),
            host
        )
    }
    func seen(_ host: String) -> [URLRequest] {
        MeshHandlingProtocol.lock.lock()
        defer { MeshHandlingProtocol.lock.unlock() }
        return MeshHandlingProtocol.seen[host] ?? []
    }
    @Test func preservesAuthExactPathMachineAndLegacyDefault() async throws {
        let (api, host) = try fixture { _ in .init(chunks: [Data(#"{"state":"delivered","open":true}"#.utf8)]) }
        #expect(try await api.thread(correlationId: "ask-a").isDelivered)
        _ = try await api.thread(correlationId: "ask-a", machine: "owner-b")
        let requests = seen(host)
        #expect(requests.count == 2 && requests[0].url?.path == "/wire/threads/ask-a")
        #expect(requests[0].value(forHTTPHeaderField: "X-Repowire-Machine") == nil)
        #expect(requests[1].value(forHTTPHeaderField: "X-Repowire-Machine") == "owner-b")
        #expect(
            requests.allSatisfy {
                $0.value(forHTTPHeaderField: "X-API-Key") == "fixture-key"
                    && $0.value(forHTTPHeaderField: "Cookie") == "rw_token=fixture-key"
            })
    }
    @Test func chunkedResponseIsBoundedBeforeJSONDecode() async throws {
        let (api, host) = try fixture { _ in
            .init(chunks: [Data(repeating: 32, count: 256 * 1024), Data(repeating: 32, count: 256 * 1024 + 1)])
        }
        await #expect(throws: MeshHandlingReadError.tooLarge) { try await api.thread(correlationId: "ask-a") }
        #expect(seen(host).count == 1)
    }
    @Test func authLossAndHomeOfflineRetainExistingClassification() async throws {
        for status in [401, 403] {
            let (api, _) = try fixture { _ in .init(status: status, chunks: [Data(#"{"error":"denied"}"#.utf8)]) }
            await #expect(throws: MeshError.unauthorized) { try await api.thread(correlationId: "ask-a") }
        }
        let (api, _) = try fixture { _ in .init(status: 502, chunks: [Data(#"{"error":"No daemon"}"#.utf8)]) }
        await #expect(throws: MeshError.noDaemon) { try await api.thread(correlationId: "ask-a") }
    }
    // The fixture says when the request starts: no wall-clock wait to lose on a slow runner.
    @Test(.timeLimit(.minutes(1)))
    func rejectsInvalidSourceIDsWithoutSendingAndCancelsWaitingRead() async throws {
        let (started, signal) = AsyncStream.makeStream(of: Void.self)
        let (api, host) = try fixture { _ in
            signal.yield()
            return .init(finish: false)
        }
        for id in ["", "../other", "ask/a", "ask?x", "ask%2Fa"] {
            await #expect(throws: MeshHandlingReadError.invalidCorrelation) { try await api.thread(correlationId: id) }
        }
        #expect(seen(host).isEmpty)
        let operation = Task { try await api.thread(correlationId: "ask-a") }
        // Wait for the fixture to see the request itself, then cancel the waiting read.
        var arrivals = started.makeAsyncIterator()
        _ = await arrivals.next()
        #expect(seen(host).count == 1)
        operation.cancel()
        await #expect(throws: (any Error).self) { try await operation.value }
    }
    @Test func refusesRedirectWithoutForwardingOwnerCredentials() async throws {
        let (api, host) = try fixture { _ in .init(status: 302, redirect: URL(string: "https://foreign.invalid/thread")) }
        await #expect(throws: (any Error).self) { try await api.thread(correlationId: "ask-a") }
        #expect(seen(host).count == 1 && seen("foreign.invalid").isEmpty)
    }
}
