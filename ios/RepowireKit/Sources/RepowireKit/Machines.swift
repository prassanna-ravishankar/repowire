import Foundation

/// A machine the owner's relay knows (rfcs/machines.md): where agents run.
/// Its `id` is the address part of `name@machine`, and the only name.
public struct Machine: Codable, Hashable, Sendable, Identifiable {
    public var id: String
    /// `daemon`, later also `managed`.
    public var kind: String?
    /// The backends it can spawn.
    public var backends: [String]?
    /// Flags, as on `/conversations` (only true ones present): `spawn`,
    /// `inbox`, `push`, `schedules`, `conversation`, `remote`. Empty from a
    /// daemon that never says hello.
    public var capabilities: [String: Bool]?
    public var version: String?
    public var schema: Int?
    /// The owner's home machine: its inbox is the human's.
    public var home: Bool?
    public var connectedAt: String?

    public init(
        id: String, kind: String? = "daemon", backends: [String]? = nil, capabilities: [String: Bool]? = nil, version: String? = nil,
        schema: Int? = nil, home: Bool? = nil, connectedAt: String? = nil
    ) {
        self.id = id
        self.kind = kind
        self.backends = backends
        self.capabilities = capabilities
        self.version = version
        self.schema = schema
        self.home = home
        self.connectedAt = connectedAt
    }

    public var isHome: Bool { home == true }
    public var canSpawn: Bool { capabilities?["spawn"] == true }
}

/// The relay's machine list: `GET /api/v1/machines`, else, from a relay that
/// predates the registry, its daemons as bare machines.
struct MachinesWire: Decodable {
    var machines: Lossy<Machine>
    /// Home, named even while it is offline.
    var homeId: String?
}

struct HomeOfflineWire: Decodable {
    var error: String?
    var homeId: String?
    var homeSeenAt: String?
    /// The online machines' ids.
    var machines: [String]?
}

struct LegacyDaemon: Decodable {
    var daemonId: String
    var connectedAt: String?
}

/// What a machine lets you spawn (`GET /spawn/config`): its backends (each a
/// command line), each backend's profiles, and the paths it allows.
public struct SpawnConfig: Decodable, Hashable, Sendable {
    public var enabled: Bool?
    public var commands: [String: String]?
    public var profiles: [String: [String: SpawnProfile]]?
    public var allowedPaths: [String]?
    /// The circle a spawn goes to unless you name one: the daemon's rule,
    /// which the field starts from.
    public var defaultCircle: String?

    public init(
        enabled: Bool? = true, commands: [String: String]? = nil, profiles: [String: [String: SpawnProfile]]? = nil,
        allowedPaths: [String]? = nil, defaultCircle: String? = nil
    ) {
        self.enabled = enabled
        self.commands = commands
        self.profiles = profiles
        self.allowedPaths = allowedPaths
        self.defaultCircle = defaultCircle
    }

    public var backends: [String] { (commands ?? [:]).keys.sorted() }
    public func profiles(_ backend: String) -> [String] { (profiles?[backend] ?? [:]).keys.sorted() }
}

public struct SpawnProfile: Decodable, Hashable, Sendable {
    public var description: String?
    public init(description: String? = nil) { self.description = description }
}

/// A spawn to ask a machine for.
public struct SpawnRequest: Sendable, Equatable {
    public var path: String
    public var backend: String
    public var profile: String?
    public var circle: String?

    public init(path: String, backend: String, profile: String? = nil, circle: String? = nil) {
        self.path = path
        self.backend = backend
        self.profile = profile
        self.circle = circle
    }
}

/// The owner's home machine is offline: the relay names the online ones
/// (503 `home_offline`) and never falls back to another machine itself.
public struct HomeOffline: LocalizedError, Hashable, Sendable {
    public var machines: [Machine]
    public var homeId: String?
    /// When home was last connected (RFC 3339).
    public var homeSeenAt: String?

    public init(machines: [Machine], homeId: String? = nil, homeSeenAt: String? = nil) {
        self.machines = machines
        self.homeId = homeId
        self.homeSeenAt = homeSeenAt
    }

    public var homeSeenDate: Date? { homeSeenAt.flatMap(MeshEvent.parseDate) }

    /// The one sentence every human surface uses (web, CLI, app), from
    /// `home_id` and `home_seen_at`, never the daemon's detail prose.
    public var errorDescription: String? {
        let home = homeId.map { "Your home machine, \($0)," } ?? "Your home machine"
        var seen = ""
        if let date = homeSeenDate {
            let formatter = RelativeDateTimeFormatter()
            formatter.dateTimeStyle = .numeric
            formatter.unitsStyle = .abbreviated
            seen = " (last seen \(formatter.localizedString(for: min(date, .now), relativeTo: .now)))"
        }
        return "\(home) is offline\(seen). Your inbox and messages wait there until it is back."
    }
}

/// How home's records (inbox, asks, conversations, events) name an agent on
/// another machine, as the daemon's `proto.RemotePeerID` does:
/// `remote:<machine>:<peer_id>`. That machine's own reads and events use the
/// bare peer id.
public enum RemotePeerID {
    static let prefix = "remote:"

    public static func make(machine: String, peerId: String) -> String { "\(prefix)\(machine):\(peerId)" }

    /// The machine and the bare peer id, when `id` is a remote one.
    public static func parse(_ id: String) -> (machine: String, peerId: String)? {
        guard id.hasPrefix(prefix) else { return nil }
        let rest = id.dropFirst(prefix.count)
        guard let colon = rest.firstIndex(of: ":") else { return nil }
        let machine = String(rest[..<colon])
        let peerId = String(rest[rest.index(after: colon)...])
        return machine.isEmpty || peerId.isEmpty ? nil : (machine, peerId)
    }
}
