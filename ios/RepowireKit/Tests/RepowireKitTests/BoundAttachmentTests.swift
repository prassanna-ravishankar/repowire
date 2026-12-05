import Foundation
import Testing

@testable import RepowireKit

private final class BoundAttachmentProtocol: URLProtocol, @unchecked Sendable {
    struct Reply {
        var status = 200
        var headers: [String: String]
        var data: Data
        var finish = true
        var redirect: URL?
    }
    nonisolated(unsafe) static var handlers: [String: (URLRequest) -> Reply] = [:]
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
        guard let handler, let url = request.url else {
            client?.urlProtocol(self, didFailWithError: URLError(.badURL))
            return
        }
        let reply = handler(request)
        guard let response = HTTPURLResponse(url: url, statusCode: reply.status, httpVersion: "HTTP/1.1", headerFields: reply.headers)
        else { return }
        if let redirect = reply.redirect {
            var next = request
            next.url = redirect
            client?.urlProtocol(self, wasRedirectedTo: next, redirectResponse: response)
            client?.urlProtocolDidFinishLoading(self)
            return
        }
        client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: reply.data)
        if reply.finish { client?.urlProtocolDidFinishLoading(self) }
    }
    override func stopLoading() {}
}

@Suite struct BoundAttachmentTests {
    let id = "5020c0fe-5501-45f0-bc35-f4be899a22ea"
    let store = "6d3c1dca-61d2-4d85-9846-b85a36fd7d41"
    func binding() throws -> LocalAttachmentBinding {
        try RelayAPI.decoder.decode(
            LocalAttachmentBinding.self, from: Data("{\"version\":1,\"store_id\":\"\(store)\",\"instance_id\":\"\(id)\"}".utf8))
    }
    func headers(_ size: String = "3") -> [String: String] {
        [
            "X-Repowire-Attachment-Binding-Version": "1", "X-Repowire-Attachment-Store": store, "X-Repowire-Attachment-Instance": id,
            "X-Repowire-Attachment-Size": size, "Content-Disposition": "attachment; filename=report.txt", "Cache-Control": "no-store",
        ]
    }
    private func fixture(_ handler: @escaping (URLRequest) -> BoundAttachmentProtocol.Reply) throws -> (RelayAPI, String) {
        let host = UUID().uuidString.lowercased() + ".invalid"
        BoundAttachmentProtocol.lock.lock()
        BoundAttachmentProtocol.handlers[host] = handler
        BoundAttachmentProtocol.lock.unlock()
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [BoundAttachmentProtocol.self]
        let url = try #require(URL(string: "https://\(host)"))
        return (RelayAPI(baseURL: url, key: "fixture-key", session: URLSession(configuration: config)), host)
    }
    func seen(_ host: String) -> [URLRequest] {
        BoundAttachmentProtocol.lock.lock()
        defer { BoundAttachmentProtocol.lock.unlock() }
        return BoundAttachmentProtocol.seen[host] ?? []
    }
    @Test func exactProofAndZeroByteExport() async throws {
        for payload in [Data("abc".utf8), Data()] {
            let (api, host) = try fixture { _ in .init(headers: headers(String(payload.count)), data: payload) }
            let file = try await api.boundAttachment(id: id, binding: binding())
            #expect(file.data == payload && file.filename == "report.txt")
            let request = try #require(seen(host).first)
            #expect(seen(host).count == 1 && request.value(forHTTPHeaderField: "X-API-Key") == "fixture-key")
            #expect(request.value(forHTTPHeaderField: "X-Repowire-Attachment-Instance") == id)
            #expect(request.cachePolicy == .reloadIgnoringLocalAndRemoteCacheData)
        }
    }
    @Test func old200AndInvalidProofNeverRetry() async throws {
        for size in ["-1", "01", "3.0", "3,3", "10485761", "999999999999999999999999", ""] {
            let (api, host) = try fixture { _ in .init(headers: headers(size), data: Data("abc".utf8)) }
            await #expect(throws: (any Error).self) { try await api.boundAttachment(id: id, binding: binding()) }
            #expect(seen(host).count == 1)
        }
        let (api, host) = try fixture { _ in .init(headers: [:], data: Data("old server bytes".utf8)) }
        await #expect(throws: BoundAttachmentError.unconfirmed) { try await api.boundAttachment(id: id, binding: binding()) }
        #expect(seen(host).count == 1)
    }
    @Test func wrongIdentityAndOptionalLengthRefused() async throws {
        for field in ["X-Repowire-Attachment-Binding-Version", "X-Repowire-Attachment-Store", "X-Repowire-Attachment-Instance"] {
            var proof = headers()
            proof[field] = "wrong"
            let (api, host) = try fixture { _ in .init(headers: proof, data: Data("abc".utf8)) }
            await #expect(throws: BoundAttachmentError.unconfirmed) { try await api.boundAttachment(id: id, binding: binding()) }
            #expect(seen(host).count == 1)
        }
        var proof = headers()
        proof["Content-Length"] = "4"
        let (api, _) = try fixture { _ in .init(headers: proof, data: Data("abc".utf8)) }
        await #expect(throws: BoundAttachmentError.sizeMismatch) { try await api.boundAttachment(id: id, binding: binding()) }
        #expect(RelayAPI.boundAttachmentSize("10485760") == AttachmentRef.maxBytes)
    }

    @Test func authenticationAndOfflineErrorsUseExistingClassifier() async throws {
        let (unauthorized, _) = try fixture { _ in .init(status: 401, headers: [:], data: Data()) }
        await #expect(throws: MeshError.unauthorized) { try await unauthorized.boundAttachment(id: id, binding: binding()) }
        let (offline, _) = try fixture { _ in .init(status: 502, headers: [:], data: Data("No daemon".utf8)) }
        await #expect(throws: MeshError.noDaemon) { try await offline.boundAttachment(id: id, binding: binding()) }
    }

    @Test func truncatedAndExtraBytesRefused() async throws {
        for data in [Data("ab".utf8), Data("abcd".utf8)] {
            let (api, _) = try fixture { _ in .init(headers: headers(), data: data) }
            await #expect(throws: BoundAttachmentError.sizeMismatch) { try await api.boundAttachment(id: id, binding: binding()) }
        }
    }
    @Test func redirectCannotForwardCredentials() async throws {
        let foreign = UUID().uuidString.lowercased() + ".invalid"
        let target = try #require(URL(string: "https://\(foreign)/steal"))
        let (api, host) = try fixture { _ in
            .init(status: 302, headers: ["Location": target.absoluteString], data: Data(), redirect: target)
        }
        await #expect(throws: (any Error).self) { try await api.boundAttachment(id: id, binding: binding()) }
        #expect(seen(host).count == 1 && seen(foreign).isEmpty)
    }
    @Test func cancellationDoesNotReturnBytes() async throws {
        let (events, continuation) = AsyncStream.makeStream(of: Bool.self)
        let (api, _) = try fixture { _ in
            continuation.yield(true)
            return .init(headers: headers(), data: Data("a".utf8), finish: false)
        }
        let task = Task { try await api.boundAttachment(id: id, binding: binding()) }
        var iterator = events.makeAsyncIterator()
        _ = await iterator.next()
        task.cancel()
        switch await task.result {
        case .success: Issue.record("Cancelled download returned data")
        case .failure: break
        }
        continuation.finish()
    }
    @Test func descriptorAndPayloadCompatibility() throws {
        let good = try binding()
        #expect(good.matches(id) && !good.matches("other"))
        let malformed = try RelayAPI.decoder.decode(LocalAttachmentBinding.self, from: Data("true".utf8))
        #expect(!malformed.matches(id))
        let ref = AttachmentRef(id: id, path: nil, filename: "report.txt", size: 3, contentType: "text/plain", binding: good)
        #expect((ref.payload["binding"] as? [String: Any])?["instance_id"] as? String == id)
        let legacy = try RelayAPI.decoder.decode(AttachmentRef.self, from: Data(#"{"id":"old","filename":"old.txt"}"#.utf8))
        #expect(legacy.binding == nil)
    }
}
