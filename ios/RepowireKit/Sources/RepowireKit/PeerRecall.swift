import Foundation

/// References stay within one owning machine and canonical wire peer ID.
public enum RecallMachine: Hashable, Sendable {
    case home
    case remote(String)

    public var header: String? {
        if case .remote(let id) = self { return id }
        return nil
    }
}

public struct RecallItem: Codable, Hashable, Sendable, Identifiable {
    public var id: String
    public var kind: String
    public var source: String
    public var timestamp: String?
    public var sessionId: String?
    public var turnId: String?
    public var role: String?
    public var text: String
    public var toolCalls: [TranscriptTurn.ToolCall]?
    public var eventIds: [String]?
    public var provenance: Provenance?
    public var date: Date? { timestamp.flatMap(MeshEvent.parseDate) }
}

public struct RecallMatch: Codable, Hashable, Sendable, Identifiable {
    public struct Match: Codable, Hashable, Sendable { public var snippet: String }
    public var item: RecallItem
    public var match: Match
    public var id: String { item.id }
}

public struct RecallBinding: Hashable, Sendable {
    public let repowire: String
    public let runtime: String
    public let backend: String
}

public struct PeerRecallPage: Codable, Sendable {
    public var peerId: String
    public var query: String?
    public var historyStatus: String?
    public var historyBackend: String?
    public var historyMessage: String?
    public var repowireSessionId: String?
    public var runtimeSessionId: String?
    public var sessionId: String?
    public var bindingStatus: String?
    public var degraded: Bool?
    public var degradationMessage: String?
    public var items: [RecallItem]?
    public var results: [RecallMatch]?

    /// Only an unrequested initial response can establish a binding. A requested
    /// session echoed by the daemon is not confirmation of ownership.
    public var confirmedBinding: RecallBinding? {
        guard sessionId == nil, bindingStatus == "active",
            let repowire = repowireSessionId, !repowire.isEmpty,
            let runtime = runtimeSessionId, !runtime.isEmpty,
            let backend = historyBackend, !backend.isEmpty
        else { return nil }
        return RecallBinding(repowire: repowire, runtime: runtime, backend: backend)
    }

    public func validate(peerId expected: String, binding: RecallBinding?, query expectedQuery: String? = nil) throws {
        guard peerId == expected else { throw RecallFailure.scopeChanged }
        if let query, query != expectedQuery { throw RecallFailure.scopeChanged }
        if let binding {
            guard bindingStatus == "active", repowireSessionId == binding.repowire, runtimeSessionId == binding.runtime,
                historyBackend == binding.backend, sessionId == nil || sessionId == binding.runtime
            else { throw RecallFailure.scopeChanged }
        }
        for records in [items, results?.map(\.item)].compactMap({ $0 }) {
            guard records.allSatisfy({ !$0.id.isEmpty }), Set(records.map(\.id)).count == records.count else {
                throw RecallFailure.ambiguousItems
            }
        }
    }

    public var availabilityNote: String? {
        guard historyStatus == "available", degraded != true else {
            return degradationMessage?.isEmpty == false ? degradationMessage : historyMessage ?? "Full history availability is unknown."
        }
        return nil
    }

    /// The selected result and neighboring context must represent the same
    /// captured payload, not merely a reused/delta item ID.
    public func capturedContext(for selected: RecallItem) -> [RecallItem]? {
        guard let items, let index = items.firstIndex(where: { $0.id == selected.id }), items[index] == selected else { return nil }
        return Array(items[max(0, index - 1)...min(items.count - 1, index + 1)])
    }
}

public enum RecallFailure: LocalizedError, Equatable {
    case scopeChanged
    case ambiguousItems
    case unavailable

    public var errorDescription: String? {
        switch self {
        case .scopeChanged: "This agent's history scope changed. Close Search history and reopen it to refresh the scope."
        case .ambiguousItems: "The history response contains ambiguous item identities."
        case .unavailable: "Search history is unavailable on this connection."
        }
    }
}

/// A recall read belongs to the authenticated connection that started it, even
/// if a replacement account happens to expose identical machine/peer IDs.
public enum RecallConnectionRead {
    @MainActor public static func perform(
        generation: UInt64, currentGeneration: () -> UInt64,
        operation: @MainActor () async throws -> PeerRecallPage
    ) async throws -> PeerRecallPage {
        guard currentGeneration() == generation else { throw RecallFailure.scopeChanged }
        do {
            let page = try await operation()
            guard currentGeneration() == generation else { throw RecallFailure.scopeChanged }
            return page
        } catch {
            guard currentGeneration() == generation else { throw RecallFailure.scopeChanged }
            throw error
        }
    }
}
