import Foundation

/// A peer's pane as the daemon read it (#665): the visible screen, rows and
/// columns as the terminal has them, SGR colour kept (TerminalScreen reads it).
public struct PaneCapture: Decodable, Equatable, Sendable {
    public let paneId: String
    public let cols: Int
    public let rows: Int
    public let capturedAt: String
    public let text: String
    /// How many values the daemon hid before the screen left the machine;
    /// nil from a daemon before redaction.
    public let redacted: Int?

    public init(paneId: String, cols: Int, rows: Int, capturedAt: String, text: String, redacted: Int?) {
        self.paneId = paneId
        self.cols = cols
        self.rows = rows
        self.capturedAt = capturedAt
        self.text = text
        self.redacted = redacted
    }

    public var capturedDate: Date? { MeshEvent.parseDate(capturedAt) }
    public var screen: TerminalScreen { TerminalScreen(text: text, cols: cols, rows: rows) }
}

/// A pane view the daemon refused or ended: its code (`missing_pane`,
/// `agent_not_in_pane`, `too_large`, `too_many_viewers`, ...) and a hint
/// for a person.
public struct PaneRefusal: Error, Decodable, Equatable, Sendable {
    public let error: String
    public let hint: String

    public init(error: String, hint: String) {
        self.error = error
        self.hint = hint
    }
}

/// A pane stream's frame: a screen, or the refusal that ends it.
enum PaneFrame {
    case screen(PaneCapture)
    case refused(PaneRefusal)

    init?(_ payload: String) {
        let data = Data(payload.utf8)
        if let refusal = try? RelayAPI.decoder.decode(PaneRefusal.self, from: data) {
            self = .refused(refusal)
        } else if let capture = try? RelayAPI.decoder.decode(PaneCapture.self, from: data) {
            self = .screen(capture)
        } else {
            return nil
        }
    }
}

extension RelayAPI {
    /// A pane is read with nothing kept: no cache, cookie or credential
    /// store, since a screen can show secrets (#665). The key goes in the
    /// request's own headers, as every request's does.
    func paneSession() -> URLSession {
        let config = session.configuration
        config.urlCache = nil
        config.requestCachePolicy = .reloadIgnoringLocalAndRemoteCacheData
        config.httpCookieStorage = nil
        config.urlCredentialStorage = nil
        return URLSession(configuration: config)
    }

    /// A refused view answers `{error, hint}`; anything else (a bad key, a
    /// machine offline) is the relay's or tunnel's, read as for any request.
    static func checkPane(_ response: URLResponse, data: Data) throws {
        if let http = response as? HTTPURLResponse, http.statusCode >= 400,
            let refusal = try? decoder.decode(PaneRefusal.self, from: data), !refusal.hint.isEmpty
        {
            throw refusal
        }
        try check(response, data: data)
    }

    public func pane(peerId: String, machine: String?) async throws -> PaneCapture {
        guard Self.isPathSegment(peerId) else { throw MeshError.invalidURL }
        let client = on(machine)
        let session = paneSession()
        defer { session.finishTasksAndInvalidate() }
        let (data, response) = try await session.data(for: client.request("peers/\(peerId)/pane"))
        try Self.checkPane(response, data: data)
        return try Self.decoder.decode(PaneCapture.self, from: data)
    }

    public func paneStream(peerId: String, machine: String?) -> AsyncThrowingStream<PaneCapture, Error> {
        AsyncThrowingStream { continuation in
            let session = paneSession()
            let task = Task {
                do {
                    guard Self.isPathSegment(peerId) else { throw MeshError.invalidURL }
                    let client = on(machine)
                    var request = try client.request("peers/\(peerId)/pane/stream")
                    request.setValue("text/event-stream", forHTTPHeaderField: "Accept")
                    request.timeoutInterval = .infinity
                    let (bytes, response) = try await session.bytes(for: request)
                    if let http = response as? HTTPURLResponse, http.statusCode >= 400 {
                        var data = Data()
                        for try await byte in bytes.prefix(4096) { data.append(byte) }
                        try Self.checkPane(response, data: data)
                    }
                    try Self.check(response, data: Data())
                    for try await line in bytes.lines {
                        switch ServerSentEvents.payload(line).flatMap(PaneFrame.init) {
                        case .screen(let capture): continuation.yield(capture)
                        case .refused(let refusal): throw refusal
                        case nil: continue
                        }
                    }
                    continuation.finish()
                } catch {
                    continuation.finish(throwing: error)
                }
            }
            continuation.onTermination = { _ in
                task.cancel()
                session.invalidateAndCancel()
            }
        }
    }
}
