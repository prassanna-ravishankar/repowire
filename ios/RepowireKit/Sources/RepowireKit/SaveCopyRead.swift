import Foundation

/// Current authenticated connection fencing, not producer/item ownership.
public struct SaveCopyHomeTarget: Hashable, Sendable {
    public let connection: UInt64
    public let route: String
    public let home: String

    public static func resolve(connection: UInt64, route: String?, machines: [Machine], homeOffline: Bool) -> Self? {
        let homes = machines.filter(\.isHome)
        guard !homeOffline, let route, !route.isEmpty, homes.count == 1, !homes[0].id.isEmpty else { return nil }
        return Self(connection: connection, route: route, home: homes[0].id)
    }

    public func key(for row: AttachmentEvidenceRow) -> SaveCopyKey {
        SaveCopyKey(connectionGeneration: connection, readTarget: home, row: row)
    }
}

public enum SaveCopyReadError: Error, LocalizedError, Sendable {
    case homeUnavailable, scopeChanged
    public var errorDescription: String? {
        switch self {
        case .homeUnavailable: "Save a copy is unavailable until this home connection is confirmed."
        case .scopeChanged: "This source or connection changed. Open Files again."
        }
    }
}

/// The actual facade acceptance seam, including fresh registry and download
/// suspension boundaries. Its caller supplies current accepted-source evidence.
public enum SaveCopyHomeRead {
    @MainActor public static func perform(
        key: SaveCopyKey, target: SaveCopyHomeTarget,
        currentKey: @MainActor () -> SaveCopyKey?, currentTarget: @MainActor () -> SaveCopyHomeTarget?,
        registry: @MainActor () async throws -> [Machine], download: @MainActor () async throws -> BoundAttachmentFile
    ) async throws -> BoundAttachmentFile {
        func requireCurrent() throws {
            try Task.checkCancellation()
            guard key.hasCandidateBinding, key.connectionGeneration == target.connection, key.readTarget == target.home,
                currentKey() == key, currentTarget() == target
            else { throw SaveCopyReadError.scopeChanged }
        }
        try requireCurrent()
        do {
            let machines = try await registry()
            try requireCurrent()
            guard resolve(machines, target: target) else { throw SaveCopyReadError.homeUnavailable }
            let file = try await download()
            try requireCurrent()
            return file
        } catch {
            try requireCurrent()
            throw error
        }
    }

    private static func resolve(_ machines: [Machine], target: SaveCopyHomeTarget) -> Bool {
        SaveCopyHomeTarget.resolve(
            connection: target.connection, route: target.route, machines: machines, homeOffline: false) == target
    }
}

extension MeshService {
    public var boundAttachmentHomeRoute: String? { nil }
    public func boundAttachment(id: String, binding: LocalAttachmentBinding) async throws -> BoundAttachmentFile {
        throw BoundAttachmentError.unavailable
    }
}

extension RelayAPI {
    /// Nil configured machine is the authenticated relay's home route. Explicit
    /// machine routes remain unsupported for this first native export slice.
    public var boundAttachmentHomeRoute: String? {
        guard machine == nil else { return nil }
        return baseURL.absoluteString
    }
}
