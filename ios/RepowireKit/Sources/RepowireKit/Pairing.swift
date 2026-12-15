import Foundation

/// A one-time pairing code (#1143): `repowire advanced relay pair` shows it, as text
/// and as a QR of `repowire-pair:v1?relay=<base>&code=<XXXXX-XXXXX>`. Ten
/// Crockford base32 symbols; case, dashes and spaces don't matter, and O, I
/// and L read as 0, 1 and 1, as the relay reads them.
public struct PairingCode: Equatable, Sendable {
    /// The ten symbols, normalised.
    public let symbols: String
    /// The relay the code came from, when a scanned QR names it.
    public let relay: URL?

    static let alphabet = Set("0123456789ABCDEFGHJKMNPQRSTVWXYZ")

    /// A typed code, or a scanned payload. Nil for anything else.
    public init?(_ raw: String) {
        let text = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        if text.lowercased().hasPrefix("repowire-pair:") {
            guard let components = URLComponents(string: text), components.scheme == "repowire-pair", components.path == "v1",
                let code = components.queryItems?.first(where: { $0.name == "code" })?.value,
                let relay = components.queryItems?.first(where: { $0.name == "relay" })?.value.flatMap(Credentials.normalizedRelayURL),
                let symbols = Self.normalised(code)
            else { return nil }
            self.symbols = symbols
            self.relay = relay
        } else {
            guard let symbols = Self.normalised(text) else { return nil }
            self.symbols = symbols
            self.relay = nil
        }
    }

    /// As the Mac shows it: `XXXXX-XXXXX`.
    public var display: String { "\(symbols.prefix(5))-\(symbols.suffix(5))" }

    static func normalised(_ raw: String) -> String? {
        var out = ""
        for character in raw.uppercased() where character != "-" && !character.isWhitespace {
            switch character {
            case "O": out.append("0")
            case "I", "L": out.append("1")
            default:
                guard alphabet.contains(character) else { return nil }
                out.append(character)
            }
        }
        return out.count == 10 ? out : nil
    }
}

/// A claimed code, waiting for the owner's approval. The secret lives in
/// memory only: whoever holds it collects the key.
public struct PairingClaim: Sendable {
    public let relay: URL
    let secret: String
    public let expiresAt: Date?
}

/// What a collect answered.
public enum PairingProgress: Equatable, Sendable {
    /// Still waiting for the owner's approval on the computer.
    case waiting
    /// Approved: a key minted for this device, given once.
    case collected(key: String, keyId: String)
}

/// Why a pairing ended without a key, in words for the person pairing.
public enum PairingFailure: Error, Equatable, LocalizedError {
    case invalidCode
    case tooManyTries
    case cannotPair(String)
    case ended(String)

    public var errorDescription: String? {
        switch self {
        case .invalidCode: "That code isn't valid or has expired."
        case .tooManyTries: "Too many tries. Wait a minute, then try again."
        case .cannotPair(let detail): detail.isEmpty ? "This relay can't pair devices." : "This relay can't pair devices: \(detail)"
        case .ended(let state):
            switch state {
            case "denied": "Pairing was declined on your computer."
            case "expired": "The code expired. Run `repowire advanced relay pair` again for a new one."
            case "cancelled": "Pairing was cancelled on your computer."
            case "collected": "This pairing was already used."
            default: "That pairing has ended. Start again with a new code."
            }
        }
    }
}

/// Pairs this device with a code: claim it, then wait for the owner to
/// approve it on the computer and collect the key minted for this device.
public protocol Pairing: Sendable {
    func claim(_ code: PairingCode, relay: URL, deviceName: String) async throws -> PairingClaim
    /// Answers within about a minute: still waiting, or the key.
    func collect(_ claim: PairingClaim) async throws -> PairingProgress
}

/// The relay's pairing routes (`/api/v1/pair/claim`, `/api/v1/pair/collect`).
/// No key: the claim secret is the credential.
public struct RelayPairing: Pairing {
    let session: URLSession

    public init(session: URLSession = .shared) {
        self.session = session
    }

    public func claim(_ code: PairingCode, relay: URL, deviceName: String) async throws -> PairingClaim {
        struct Wire: Decodable {
            var claimSecret: String
            var expiresAt: String?
        }
        let (status, data) = try await post(relay, "api/v1/pair/claim", ["code": code.symbols, "device_name": deviceName])
        switch status {
        case 200..<300:
            let wire = try RelayAPI.decoder.decode(Wire.self, from: data)
            return PairingClaim(relay: relay, secret: wire.claimSecret, expiresAt: wire.expiresAt.flatMap(MeshEvent.parseDate))
        case 404: throw PairingFailure.invalidCode
        case 429: throw PairingFailure.tooManyTries
        case 503: throw PairingFailure.cannotPair(RelayAPI.errorSentence(data) ?? "")
        default: throw MeshError.server(status: status, message: RelayAPI.errorSentence(data) ?? "")
        }
    }

    public func collect(_ claim: PairingClaim) async throws -> PairingProgress {
        struct Wire: Decodable {
            var state: String
            var apiKey: String?
            var keyId: String?
        }
        let (status, data) = try await post(claim.relay, "api/v1/pair/collect", ["claim_secret": claim.secret, "wait": 55])
        switch status {
        case 200..<300:
            let wire = try RelayAPI.decoder.decode(Wire.self, from: data)
            if wire.state == "collected", let key = wire.apiKey, let keyId = wire.keyId { return .collected(key: key, keyId: keyId) }
            return .waiting
        case 404: throw PairingFailure.invalidCode
        case 410: throw PairingFailure.ended((try? RelayAPI.decoder.decode(Wire.self, from: data))?.state ?? "")
        case 503: throw PairingFailure.cannotPair(RelayAPI.errorSentence(data) ?? "")
        default: throw MeshError.server(status: status, message: RelayAPI.errorSentence(data) ?? "")
        }
    }

    private func post(_ relay: URL, _ path: String, _ body: [String: Any]) async throws -> (Int, Data) {
        var request = URLRequest(url: relay.appending(path: path))
        request.httpMethod = "POST"
        // A long poll: the relay holds a collect up to 55 s.
        request.timeoutInterval = 75
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        request.setValue("application/json", forHTTPHeaderField: "Accept")
        request.httpShouldHandleCookies = false
        request.httpBody = try JSONSerialization.data(withJSONObject: body)
        let (data, response) = try await session.data(for: request)
        return ((response as? HTTPURLResponse)?.statusCode ?? 0, data)
    }
}

extension RelayAPI {
    /// Signs this device out: revokes its own paired key on the relay, which
    /// also unbinds the push tokens it verified.
    public func revokeDevice(keyId: String) async throws {
        _ = try await data(for: request("api/v1/devices/\(keyId)", method: "DELETE"))
    }
}

/// Pairing in fixtures and UI tests: `ABCDE-12345` is approved,
/// `DENYD-00000` is declined, any other code is unknown.
public struct FixturePairing: Pairing {
    /// With a cue, the computer answers on it, so a UI test sees the waiting
    /// screen for as long as it looks (#1383); without one, after a moment.
    let cue: FixtureCue?

    public init(cue: FixtureCue? = nil) { self.cue = cue }

    public func claim(_ code: PairingCode, relay: URL, deviceName: String) async throws -> PairingClaim {
        try await Task.sleep(for: .milliseconds(300))
        guard ["ABCDE12345", "DENYD00000"].contains(code.symbols) else { throw PairingFailure.invalidCode }
        return PairingClaim(relay: relay, secret: "pc_\(code.symbols)", expiresAt: .now.addingTimeInterval(300))
    }

    public func collect(_ claim: PairingClaim) async throws -> PairingProgress {
        if let cue {
            await cue.wait()
            try Task.checkCancellation()
        } else {
            try await Task.sleep(for: .milliseconds(1500))
        }
        if claim.secret == "pc_DENYD00000" { throw PairingFailure.ended("denied") }
        return .collected(key: "rw_paired_demo", keyId: "dk_demo")
    }
}

/// A UI test's cue to the fixtures (the debug probe's tap, #1352): a fixture
/// state a test must see is held until it, not ended on a clock a slow
/// runner's first look can miss. A cue that comes before anything waits is
/// kept for the next wait.
public actor FixtureCue {
    private var kept = 0
    private var waiting: [CheckedContinuation<Void, Never>] = []

    public init() {}

    public func fire() {
        if waiting.isEmpty { kept += 1 } else { waiting.removeFirst().resume() }
    }

    public func wait() async {
        if kept > 0 {
            kept -= 1
            return
        }
        await withCheckedContinuation { waiting.append($0) }
    }
}
