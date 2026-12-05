import Foundation

/// Server-recorded envelope only. A historical ID is not a live/addressable
/// participant; missing IDs and private/unknown parties never become actions.
public struct RecordedWireParty: Decodable, Hashable, Sendable {
    public var peerId: String?
    public var displayName: String?
    public var known: Bool?
    public var `private`: Bool?

    public var canonicalPeerID: String? {
        guard let peerId, !peerId.isEmpty else { return nil }
        return peerId
    }
}

public struct RecordedWireStage: Decodable, Hashable, Sendable {
    public var seq: Int
    public var stage: String
    public var peer: RecordedWireParty
    public var closeReason: String?
}

/// Captured inside the caller's existing authenticated account/config epoch.
/// Exact machine/source item/peer/correlation IDs, never display-name joins.
public struct MeshHandlingScope: Hashable, Sendable {
    public var connectionGeneration: UInt64
    public var ownerMachine: String
    public var sourcePeerID: String
    public var sourceItemID: String
    public var correlationID: String

    public init(connectionGeneration: UInt64, ownerMachine: String, sourcePeerID: String, sourceItemID: String, correlationID: String) {
        self.connectionGeneration = connectionGeneration
        self.ownerMachine = ownerMachine
        self.sourcePeerID = sourcePeerID
        self.sourceItemID = sourceItemID
        self.correlationID = correlationID
    }
}

public struct MeshHandling: Sendable {
    public var scope: MeshHandlingScope
    public var asker: RecordedWireParty?
    public var recordedHandler: RecordedWireParty?
    public var priorHandlers: [RecordedWireParty]
    public var protected: Bool?
    public var protectedBy: String?
    public var state: String
    public var open: Bool
    public var stages: [RecordedWireStage]
    public var omittedStages: Int
    public var stagesLimited: Bool

    /// Consumes the server reducer's snapshot as-is: do not replay delegation
    /// events or append older failed/undone hops. Caller replaces only after
    /// accepting the same captured read scope. No current-execution/responder
    /// claim follows from recorded handler, terminal stage or open=true.
    public static func project(_ thread: AskThread, responseScope: MeshHandlingScope, currentScope: MeshHandlingScope) -> Self? {
        guard responseScope == currentScope, !currentScope.sourcePeerID.isEmpty,
            !currentScope.ownerMachine.isEmpty, !currentScope.sourceItemID.isEmpty,
            !currentScope.correlationID.isEmpty, thread.id == currentScope.correlationID,
            thread.kind == "ask"
        else { return nil }
        let stages = thread.stages ?? []
        // Keep source order, never sort into a fabricated chronology. Invalid
        // ordering remains partial; no actions or lifecycle inference depend on it.
        var previous: Int?
        var invalid = false
        for stage in stages {
            if stage.seq < 0 || previous.map({ stage.seq <= $0 }) == true { invalid = true }
            previous = stage.seq
        }
        return Self(
            scope: currentScope, asker: thread.from, recordedHandler: thread.holder,
            priorHandlers: thread.via ?? [], protected: thread.protected, protectedBy: thread.protectedBy,
            state: thread.state, open: thread.open, stages: Array(stages.prefix(256)),
            omittedStages: max(0, stages.count - 256), stagesLimited: thread.stages == nil || stages.count > 256 || invalid)
    }
}
