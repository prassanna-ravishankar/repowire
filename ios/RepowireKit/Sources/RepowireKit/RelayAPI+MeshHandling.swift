import Foundation

public enum MeshHandlingReadError: Error, Equatable, Sendable {
    case tooLarge, unsupportedConnection, invalidCorrelation
}

/// The request carries owner credentials. Deny all redirects before forwarding
/// them; this is independent of attachment download proof/transport ownership.
private final class MeshHandlingRedirects: NSObject, URLSessionTaskDelegate, Sendable {
    func urlSession(
        _ session: URLSession, task: URLSessionTask, willPerformHTTPRedirection response: HTTPURLResponse,
        newRequest request: URLRequest, completionHandler: @escaping @Sendable (URLRequest?) -> Void
    ) {
        completionHandler(nil)
    }
}

extension RelayAPI {
    public func thread(correlationId: String, machine: String?) async throws -> AskThread {
        try await on(machine).boundedAskThread(correlationId: correlationId)
    }

    func boundedAskThread(correlationId: String) async throws -> AskThread {
        // One exact path component. Reject path/query/fragment syntax rather
        // than normalize or invent aliases for source-owned correlation IDs.
        guard !correlationId.isEmpty, correlationId.utf8.count <= 1024,
            !correlationId.unicodeScalars.contains(where: { CharacterSet.controlCharacters.contains($0) }),
            !correlationId.contains(where: { "/\\?#%".contains($0) }), correlationId != ".", correlationId != ".."
        else { throw MeshHandlingReadError.invalidCorrelation }
        let secure =
            baseURL.scheme?.lowercased() == "https"
            || (baseURL.scheme?.lowercased() == "http"
                && ["localhost", "127.0.0.1", "::1", "[::1]"].contains(baseURL.host?.lowercased() ?? ""))
        guard secure, baseURL.user == nil, baseURL.password == nil, baseURL.query == nil, baseURL.fragment == nil, session.delegate == nil
        else { throw MeshHandlingReadError.unsupportedConnection }
        var req = try request("wire/threads/\(correlationId)")
        req.timeoutInterval = 30
        req.cachePolicy = .reloadIgnoringLocalAndRemoteCacheData
        let config = session.configuration
        config.urlCache = nil
        config.urlCredentialStorage = nil
        config.httpCookieStorage = nil
        config.timeoutIntervalForResource = 30
        let client = URLSession(configuration: config)
        defer { client.invalidateAndCancel() }
        let prepared = req
        return try await withThrowingTaskGroup(of: AskThread.self) { group in
            group.addTask { try await Self.readBoundedAskThread(client: client, request: prepared) }
            group.addTask {
                try await Task.sleep(for: .seconds(30))
                throw URLError(.timedOut)
            }
            defer { group.cancelAll() }
            guard let result = try await group.next() else { throw URLError(.badServerResponse) }
            return result
        }
    }

    private static func readBoundedAskThread(client: URLSession, request: URLRequest) async throws -> AskThread {
        let (bytes, raw) = try await client.bytes(for: request, delegate: MeshHandlingRedirects())
        defer { bytes.task.cancel() }
        return try await withTaskCancellationHandler {
            guard let response = raw as? HTTPURLResponse, response.url == request.url else { throw URLError(.badServerResponse) }
            if response.statusCode >= 400 {
                var data = Data()
                for try await byte in bytes.prefix(4096) { data.append(byte) }
                try Self.check(response, data: data)
                throw URLError(.badServerResponse)
            }
            guard response.statusCode == 200 else { throw URLError(.badServerResponse) }
            let limit = 512 * 1024
            if response.expectedContentLength > Int64(limit) { throw MeshHandlingReadError.tooLarge }
            var data = Data()
            for try await byte in bytes {
                if data.count & 0x3fff == 0 { try Task.checkCancellation() }
                guard data.count < limit else { throw MeshHandlingReadError.tooLarge }
                data.append(byte)
            }
            try Task.checkCancellation()
            return try Self.decoder.decode(AskThread.self, from: data)
        } onCancel: {
            bytes.task.cancel()
        }
    }
}
