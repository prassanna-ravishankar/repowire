import Foundation
import Testing

@testable import RepowireKit

@Suite struct RelationshipsTests {
    func peer(_ id: String, runtime: String, parent: String? = nil, parentPeer: String? = nil) -> Peer {
        var p = Peer(peerId: id, name: "same-name", status: .offline)
        p.source = "codex-app-server"
        p.backend = "codex"
        p.metadata = PeerRuntimeMetadata(runtimeSessionId: runtime)
        p.parentRuntimeId = parent
        p.parentPeerId = parentPeer
        return p
    }
    func scope(_ p: Peer, epoch: UInt64 = 1, machine: String = "owner") -> RelationshipReadScope {
        .init(
            connectionGeneration: epoch, ownerMachine: machine, peerID: p.peerId,
            runtimeID: p.metadata?.runtimeSessionId, source: p.source, backend: p.backend)
    }
    func project(_ selected: Peer, _ peers: [Peer], complete: Bool = true) -> NativeRelationships {
        let s = scope(selected)
        return .project(scope: s, inventory: .init(scope: s, peers: peers, complete: complete))
    }
    @Test func exactSourceRelationshipsPreserveOfflineNonaddressableChild() {
        let parent = peer("p", runtime: "rp")
        var child = peer("c", runtime: "rc", parent: "rp", parentPeer: "p")
        child.addressable = false
        let read = project(child, [parent, child])
        #expect(read.parent?.peerId == "p")
        #expect(read.parentResolution == .resolved)
        let children = project(parent, [child, parent])
        #expect(children.children.map(\.peerId) == ["c"])
        #expect(children.children.first?.addressable == false)
        #expect(children.childrenComplete)
    }
    @Test func sameAcceptedAnchorAndScopeAreRequired() {
        let p = peer("p", runtime: "rp")
        let changed = peer("p", runtime: "replacement")
        #expect(!project(p, [changed]).anchorAvailable)
        #expect(!project(p, []).anchorAvailable)
        #expect(!project(p, [p, p]).anchorAvailable)
        let s = scope(p)
        for other in [scope(p, epoch: 2), scope(p, machine: "elsewhere")] {
            let read = NativeRelationships.project(scope: s, inventory: .init(scope: other, peers: [p], complete: true))
            #expect(!read.anchorAvailable)
        }
    }
    @Test func incompleteInventoryCannotProveUniqueOrEmpty() {
        let p = peer("p", runtime: "rp")
        let c = peer("c", runtime: "rc", parent: "rp", parentPeer: "p")
        let read = project(c, [p, c], complete: false)
        #expect(read.parent == nil)
        #expect(read.parentResolution == .partial)
        #expect(!project(p, [p], complete: false).childrenComplete)
    }
    @Test func sourceAndExactSuppliedIDsAreNotNameJoins() {
        let p = peer("p", runtime: "rp")
        var other = peer("other", runtime: "rp")
        other.source = "hook"
        let c = peer("c", runtime: "rc", parent: "rp", parentPeer: "p")
        #expect(project(c, [p, c, other]).parent?.peerId == "p")
        var wrong = c
        wrong.parentPeerId = "other"
        #expect(project(wrong, [p, wrong, other]).parentResolution == .unresolved)
        #expect(!project(p, [p, wrong]).childrenComplete)
        let duplicate = peer("duplicate", runtime: "rp")
        #expect(project(c, [p, c, duplicate]).parentResolution == .ambiguous)
        #expect(project(p, [p, c, duplicate]).children.isEmpty)
    }
    @Test func cyclesAndLegacyTaskTextDoNotBecomeRelationships() {
        let a = peer("a", runtime: "ra", parent: "rb", parentPeer: "b")
        let b = peer("b", runtime: "rb", parent: "ra", parentPeer: "a")
        #expect(project(a, [a, b]).parentResolution == .unresolved)
        #expect(project(a, [a, b]).children.isEmpty)
        var hook = peer("hook", runtime: "rh")
        hook.source = "hook"
        hook.description = "Task child a"
        #expect(project(hook, [hook, a]).parentResolution == .unsupported)
    }
    @Test func childCapIsExplicitAndStableByCanonicalID() {
        let p = peer("p", runtime: "rp")
        let children = (0..<35).map { peer("c\($0)", runtime: "r\($0)", parent: "rp", parentPeer: "p") }
        let read = project(p, [p] + children.reversed())
        #expect(read.children.count == 32)
        #expect(read.omittedChildren == 3)
        #expect(!read.childrenComplete)
        #expect(read.children.map(\.peerId) == read.children.map(\.peerId).sorted())
    }
    @Test func canonicalPeerDecoderRetainsOptionalProvenanceAndOldDefaults() throws {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        let old = try decoder.decode(Peer.self, from: Data(#"{"peer_id":"old","name":"old","status":"online"}"#.utf8))
        #expect(old.source == nil && old.metadata == nil && old.parentPeerId == nil)
        let current = try decoder.decode(
            Peer.self,
            from: Data(
                #"{"peer_id":"c","name":"c","status":"offline","source":"codex-app-server","parent_peer_id":"p","ephemeral":true,"addressable_reason":"native denied","metadata":{"runtime_session_id":"rc","unrelated":"ignored"}}"#
                    .utf8))
        #expect(current.metadata?.runtimeSessionId == "rc")
        #expect(current.parentPeerId == "p" && current.ephemeral == true)
        #expect(current.addressableReason == "native denied")
    }
}
