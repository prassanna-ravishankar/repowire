import Foundation

/// Captured by the caller within its authenticated account/config epoch. Machine
/// is the authoritative route, never Peer.machine's observed label. No new clock.
public struct RelationshipReadScope: Hashable, Sendable {
    public var connectionGeneration: UInt64
    public var ownerMachine: String
    public var peerID: String
    public var runtimeID: String?
    public var source: String?
    public var backend: String?

    public init(
        connectionGeneration: UInt64, ownerMachine: String, peerID: String,
        runtimeID: String?, source: String?, backend: String?
    ) {
        self.connectionGeneration = connectionGeneration
        self.ownerMachine = ownerMachine
        self.peerID = peerID
        self.runtimeID = runtimeID
        self.source = source
        self.backend = backend
    }
}

/// This value is created only after accepting an owner-local response under the
/// captured scope. It does not authenticate an arbitrary array of Peer values.
public struct RelationshipInventory: Sendable {
    public var scope: RelationshipReadScope
    public var peers: [Peer]
    public var complete: Bool

    public init(scope: RelationshipReadScope, peers: [Peer], complete: Bool) {
        self.scope = scope
        self.peers = peers
        self.complete = complete
    }
}

public struct NativeRelationships: Sendable {
    public enum Resolution: String, Sendable {
        case resolved, noneRecorded, unresolved, ambiguous, unsupported, unavailable, partial
    }
    public var scope: RelationshipReadScope
    public var parent: Peer?
    public var parentResolution: Resolution
    public var children: [Peer]
    public var childrenComplete: Bool
    public var omittedChildren: Int
    public var unresolvedChildren: Int
    public var anchorAvailable: Bool

    /// Read-only provenance relationships, never execution/control authority.
    /// No name/path/circle joins and no inferred native child from a Task call.
    public static func project(scope: RelationshipReadScope, inventory: RelationshipInventory) -> Self {
        var result = Self(
            scope: scope, parent: nil, parentResolution: .unavailable,
            children: [], childrenComplete: false, omittedChildren: 0, unresolvedChildren: 0, anchorAvailable: false)
        guard inventory.scope == scope else { return result }
        let anchors = inventory.peers.filter { $0.peerId == scope.peerID }
        guard anchors.count == 1, let anchor = anchors.first,
            anchor.metadata?.runtimeSessionId == scope.runtimeID,
            anchor.source == scope.source, anchor.backend == scope.backend
        else { return result }
        result.anchorAvailable = true
        guard anchor.source == "codex-app-server", anchor.backend == "codex" else {
            result.parentResolution = .unsupported
            return result
        }
        guard let runtime = nonempty(anchor.metadata?.runtimeSessionId) else {
            result.parentResolution = .unresolved
            return result
        }
        let sameSource = inventory.peers.filter { $0.source == anchor.source && $0.backend == anchor.backend }
        let groups = Dictionary(grouping: inventory.peers, by: \.peerId)
        func resolveParent(_ child: Peer) -> [Peer] {
            guard let id = nonempty(child.parentRuntimeId) else { return [] }
            return sameSource.filter { $0.metadata?.runtimeSessionId == id }
        }
        func verified(_ child: Peer, _ parent: Peer) -> Bool {
            child.peerId != parent.peerId && child.parentPeerId == parent.peerId && groups[parent.peerId]?.count == 1
                && groups[child.peerId]?.count == 1
        }
        // Follow only exact unique supplied relationships; cycles never become
        // a tree. The inventory bound also bounds this local inspection.
        func cyclic(_ child: Peer) -> Bool {
            var seen: Set<String> = [child.peerId]
            var current = child
            for _ in 0..<inventory.peers.count {
                let parents = resolveParent(current)
                guard parents.count == 1, let parent = parents.first,
                    current.parentPeerId == parent.peerId
                else { return false }
                if !seen.insert(parent.peerId).inserted { return true }
                current = parent
            }
            return true
        }
        if !inventory.complete {
            result.parentResolution = .partial
        } else if nonempty(anchor.parentRuntimeId) == nil {
            result.parentResolution = nonempty(anchor.parentPeerId) == nil ? .noneRecorded : .unresolved
        } else {
            let parents = resolveParent(anchor)
            if parents.count > 1 {
                result.parentResolution = .ambiguous
            } else if let parent = parents.first, verified(anchor, parent), !cyclic(anchor) {
                result.parent = parent
                result.parentResolution = .resolved
            } else {
                result.parentResolution = .unresolved
            }
        }
        // An incomplete inventory cannot prove uniqueness; retain no actionable
        // parent/child links from it, including an apparently empty result.
        guard inventory.complete else { return result }
        let children = sameSource.filter { child in
            child.parentRuntimeId == runtime && child.parentPeerId == anchor.peerId && resolveParent(child).count == 1
                && verified(child, anchor) && !cyclic(child)
        }.sorted { $0.peerId < $1.peerId }
        result.unresolvedChildren = sameSource.filter { $0.parentRuntimeId == runtime }.count - children.count
        result.children = Array(children.prefix(32))
        result.omittedChildren = max(0, children.count - result.children.count)
        result.childrenComplete = result.omittedChildren == 0 && result.unresolvedChildren == 0
        return result
    }
}

private func nonempty(_ value: String?) -> String? {
    guard let value, !value.isEmpty else { return nil }
    return value
}
