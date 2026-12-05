import Foundation

public struct BoundAttachmentFile: Sendable {
    public let data: Data
    public let filename: String
}
public enum BoundAttachmentError: Error, LocalizedError, Equatable, Sendable {
    case unavailable, unconfirmed, sizeMismatch, unsupportedConnection
    public var errorDescription: String? {
        switch self {
        case .unavailable: "This bound upload is unavailable."
        case .unconfirmed: "The file server did not confirm this exact upload."
        case .sizeMismatch: "The file response does not match its verified size."
        case .unsupportedConnection: "The current file connection cannot preserve its security policy."
        }
    }
}

/// Immutable delegate denies redirects before credentials can reach another URL.
private final class BoundAttachmentRedirects: NSObject, URLSessionTaskDelegate, Sendable {
    func urlSession(
        _ session: URLSession, task: URLSessionTask, willPerformHTTPRedirection response: HTTPURLResponse,
        newRequest request: URLRequest, completionHandler: @escaping @Sendable (URLRequest?) -> Void
    ) {
        completionHandler(nil)
    }
}

extension RelayAPI {
    /// Returns bounded memory only. Native UI owns explicit OS export/temp lifetime
    /// and must discard results when its canonical connection/view epoch changes.
    public func boundAttachment(id: String, binding: LocalAttachmentBinding) async throws -> BoundAttachmentFile {
        let secure =
            baseURL.scheme?.lowercased() == "https"
            || (baseURL.scheme?.lowercased() == "http"
                && ["localhost", "127.0.0.1", "::1", "[::1]"].contains(baseURL.host?.lowercased() ?? ""))
        guard binding.matches(id), secure,
            baseURL.user == nil, baseURL.password == nil, baseURL.query == nil, baseURL.fragment == nil,
            session.delegate == nil
        else { throw BoundAttachmentError.unsupportedConnection }
        var req = try request("attachments/\(id)")
        req.timeoutInterval = 60
        req.cachePolicy = .reloadIgnoringLocalAndRemoteCacheData
        req.setValue("1", forHTTPHeaderField: "X-Repowire-Attachment-Binding-Version")
        req.setValue(binding.storeId, forHTTPHeaderField: "X-Repowire-Attachment-Store")
        req.setValue(binding.instanceId, forHTTPHeaderField: "X-Repowire-Attachment-Instance")
        // Keep the injected session's transport configuration (including test
        // protocols), but do not cache or retain credential/cookie state.
        let config = session.configuration
        config.urlCache = nil
        config.urlCredentialStorage = nil
        config.httpCookieStorage = nil
        config.timeoutIntervalForResource = 60
        let client = URLSession(configuration: config)
        defer { client.invalidateAndCancel() }
        let preparedRequest = req
        return try await withThrowingTaskGroup(of: BoundAttachmentFile.self) { group in
            group.addTask { try await Self.readBoundAttachment(client: client, request: preparedRequest, binding: binding) }
            group.addTask {
                try await Task.sleep(for: .seconds(60))
                throw URLError(.timedOut)
            }
            defer { group.cancelAll() }
            guard let file = try await group.next() else { throw BoundAttachmentError.unavailable }
            return file
        }
    }

    private static func readBoundAttachment(client: URLSession, request: URLRequest, binding: LocalAttachmentBinding) async throws
        -> BoundAttachmentFile
    {
        let (bytes, raw) = try await client.bytes(for: request, delegate: BoundAttachmentRedirects())
        defer { bytes.task.cancel() }
        return try await withTaskCancellationHandler {
            guard let response = raw as? HTTPURLResponse, response.url == request.url else { throw BoundAttachmentError.unconfirmed }
            if response.statusCode >= 400 {
                // Only a bounded error envelope is read for the existing
                // authentication/home-offline classifier, never exported.
                var errorData = Data()
                for try await byte in bytes.prefix(4096) { errorData.append(byte) }
                try Self.check(response, data: errorData)
                throw BoundAttachmentError.unavailable
            }
            guard response.statusCode == 200,
                response.value(forHTTPHeaderField: "X-Repowire-Attachment-Binding-Version") == "1",
                response.value(forHTTPHeaderField: "X-Repowire-Attachment-Store") == binding.storeId,
                response.value(forHTTPHeaderField: "X-Repowire-Attachment-Instance") == binding.instanceId,
                let size = boundAttachmentSize(response.value(forHTTPHeaderField: "X-Repowire-Attachment-Size"))
            else { throw BoundAttachmentError.unconfirmed }
            if let contentLength = response.value(forHTTPHeaderField: "Content-Length"), boundAttachmentSize(contentLength) != size {
                throw BoundAttachmentError.sizeMismatch
            }
            var data = Data()
            data.reserveCapacity(size)
            for try await byte in bytes {
                if data.count & 0xffff == 0 { try Task.checkCancellation() }
                guard data.count < size && data.count < AttachmentRef.maxBytes else { throw BoundAttachmentError.sizeMismatch }
                data.append(byte)
            }
            try Task.checkCancellation()
            guard data.count == size else { throw BoundAttachmentError.sizeMismatch }
            return BoundAttachmentFile(data: data, filename: boundAttachmentFilename(response.suggestedFilename ?? "attachment.bin"))
        } onCancel: {
            bytes.task.cancel()
        }
    }

    static func boundAttachmentSize(_ value: String?) -> Int? {
        guard let value, !value.isEmpty, value == "0" || value.first != "0",
            value.utf8.allSatisfy({ $0 >= 48 && $0 <= 57 }), let size = Int(value), size <= AttachmentRef.maxBytes
        else { return nil }
        return size
    }
    static func boundAttachmentFilename(_ value: String) -> String {
        let cleaned = String(
            value.unicodeScalars.map { scalar -> Character in
                if CharacterSet.controlCharacters.contains(scalar) || "/\\:".unicodeScalars.contains(scalar) { return "_" }
                return Character(scalar)
            }
        ).trimmingCharacters(in: .whitespacesAndNewlines)
        return cleaned.isEmpty || cleaned == "." || cleaned == ".." ? "attachment.bin" : String(cleaned.prefix(128))
    }
}
