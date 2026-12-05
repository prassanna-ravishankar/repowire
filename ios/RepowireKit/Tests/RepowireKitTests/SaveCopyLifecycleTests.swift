import Foundation
import Testing

@testable import RepowireKit

@Suite struct SaveCopyLifecycleTests {
    private func key(
        epoch: UInt64 = 1, route: String = "authenticated-home", binding: Bool = true,
        item: String = "source-a", filename: String = "report.txt",
        store: String = "11111111-1111-4111-8111-111111111111"
    ) throws -> SaveCopyKey {
        var reference: [String: Any] = [
            "slot": 0, "attachment_id": "22222222-2222-4222-8222-222222222222",
            "filename": filename, "size": 2, "metadata_limited": false,
        ]
        if binding {
            reference["local_open_binding"] = [
                "version": 1, "store_id": store,
                "instance_id": "22222222-2222-4222-8222-222222222222",
            ]
        }
        let wire: [String: Any] = [
            "peer": "p-orch", "zoom": "direct",
            "attachment_projection": ["version": 1, "scope": "loaded_direct_items", "status": "complete"],
            "items": [
                [
                    "id": item, "source": "inbox", "kind": "message", "type": "message", "peer": "p-orch",
                    "from": ["name": "orchestrator"], "excerpt": "original", "created_at": "",
                    "attachment_evidence": ["status": "complete", "references": [reference]],
                ]
            ],
        ]
        let page = try RelayAPI.decoder.decode(ConversationPageWire.self, from: JSONSerialization.data(withJSONObject: wire)).page
        let index = AttachmentEvidenceIndex(scope: "accepted-window", projection: page.attachmentProjection, items: page.items)
        let row = try #require(index.rows.first)
        return SaveCopyKey(connectionGeneration: epoch, readTarget: route, row: row)
    }

    @Test func onlyOneCurrentCandidateMayBegin() throws {
        var state = SaveCopyLifecycle()
        let candidate = try key()
        let missing = try key(binding: false)
        let replacement = try key(epoch: 2)
        #expect({ state.begin(key: missing, current: missing) == nil }())
        #expect({ state.begin(key: candidate, current: replacement) == nil }())
        let request = try #require({ state.begin(key: candidate, current: candidate) }())
        #expect({ state.begin(key: candidate, current: candidate) == nil }())
        #expect(state.request == request)
    }

    @Test(arguments: [true, false])
    func lateNetworkAndWriterCompletionsCannotPublishStaleExport(staleAfterNetwork: Bool) throws {
        var state = SaveCopyLifecycle()
        let candidate = try key()
        let replacement = try key(epoch: 2, route: "replacement-home")
        let request = try #require({ state.begin(key: candidate, current: candidate) }())
        if staleAfterNetwork {
            #expect({ !state.receivedVerifiedBytes(request, current: replacement) }())
        } else {
            #expect({ state.receivedVerifiedBytes(request, current: candidate) }())
            #expect({ !state.preparedLease(request, current: replacement) }())
        }
        #expect(state.outcome == .invalidated)
        #expect(!state.wantsPresentation)
        #expect({ !state.claimRelease(request) }())
        state.didJoinOperation(request)
        #expect({ state.claimRelease(request) }())
        #expect({ state.completedRelease(request, current: nil) == .invalidated }())
    }

    @Test func liveExporterKeepsLeaseUntilJoinedWorkAndActualDismissal() throws {
        var state = SaveCopyLifecycle()
        let candidate = try key()
        let request = try #require({ state.begin(key: candidate, current: candidate) }())
        #expect({ state.receivedVerifiedBytes(request, current: candidate) }())
        #expect({ state.preparedLease(request, current: candidate) }())
        #expect({ state.handedToExporter(request, current: candidate) }())
        state.didJoinOperation(request)
        state.terminate(request, outcome: .invalidated)
        #expect(!state.wantsPresentation)
        #expect({ !state.claimRelease(request) }())
        state.didDismissExporter(request)
        #expect({ state.claimRelease(request) }())
        #expect({ !state.claimRelease(request) }())
        #expect({ state.completedRelease(request, current: nil) == .invalidated }())
        #expect({ state.completedRelease(request, current: nil) == nil }())
    }

    @Test(arguments: [true, false])
    func delegateAndDismissalOrderingReleasesOnceWithoutDuplicateSaved(dismissFirst: Bool) throws {
        var state = SaveCopyLifecycle()
        let candidate = try key()
        let request = try #require({ state.begin(key: candidate, current: candidate) }())
        #expect({ state.receivedVerifiedBytes(request, current: candidate) }())
        #expect({ state.preparedLease(request, current: candidate) }())
        #expect({ state.handedToExporter(request, current: candidate) }())
        state.didJoinOperation(request)
        if dismissFirst { state.didDismissExporter(request) }
        #expect({ !state.claimRelease(request) }())
        state.terminate(request, outcome: .saved)
        if !dismissFirst {
            #expect({ !state.claimRelease(request) }())
            state.didDismissExporter(request)
        }
        #expect({ state.claimRelease(request) }())
        #expect({ state.completedRelease(request, current: candidate) == .saved }())
        #expect({ state.completedRelease(request, current: candidate) == nil }())
    }

    @Test func replacementSuppressesPendingSavedAndOldTokensCannotAffectNewRequest() throws {
        var state = SaveCopyLifecycle()
        let candidate = try key()
        let replacement = try key(epoch: 2)
        let old = try #require({ state.begin(key: candidate, current: candidate) }())
        #expect({ state.receivedVerifiedBytes(old, current: candidate) }())
        #expect({ state.preparedLease(old, current: candidate) }())
        #expect({ state.handedToExporter(old, current: candidate) }())
        state.didJoinOperation(old)
        state.terminate(old, outcome: .saved)
        state.didDismissExporter(old)
        #expect({ state.claimRelease(old) }())
        #expect({ state.completedRelease(old, current: replacement) == .invalidated }())
        let next = try #require({ state.begin(key: candidate, current: candidate) }())
        #expect(next.id != old.id)
        #expect({ !state.terminate(old, outcome: .cancelled) }())
        #expect(state.request == next)
    }
    @Test func readyButNeverHandedOffLeaseCanReleaseWithoutInventedDismissal() throws {
        var state = SaveCopyLifecycle()
        let candidate = try key()
        let request = try #require({ state.begin(key: candidate, current: candidate) }())
        #expect({ state.receivedVerifiedBytes(request, current: candidate) }())
        #expect({ state.preparedLease(request, current: candidate) }())
        #expect(state.wantsPresentation)
        state.terminate(request, outcome: .cancelled)
        #expect({ !state.claimRelease(request) }())
        state.didJoinOperation(request)
        #expect(!state.exporterPresented)
        #expect({ state.claimRelease(request) }())
        #expect({ state.completedRelease(request, current: candidate) == .cancelled }())
    }

    @Test func scopeChangeBetweenPreparationAndHandoffCannotPublish() throws {
        var state = SaveCopyLifecycle()
        let candidate = try key()
        let replacement = try key(epoch: 2)
        let request = try #require({ state.begin(key: candidate, current: candidate) }())
        #expect({ state.receivedVerifiedBytes(request, current: candidate) }())
        #expect({ state.preparedLease(request, current: candidate) }())
        #expect({ !state.handedToExporter(request, current: replacement) }())
        #expect(!state.exporterPresented && !state.wantsPresentation)
        #expect({ !state.terminate(request, outcome: .saved) }())
        state.didJoinOperation(request)
        #expect({ state.claimRelease(request) }())
        #expect({ state.completedRelease(request, current: replacement) == .invalidated }())
    }

    enum Replacement: CaseIterable { case item, filename, store }

    @Test(arguments: Replacement.allCases)
    func replacementOfExactSourceOrImmutableReferenceRejectsLateBytes(part: Replacement) throws {
        let candidate = try key()
        let replacement: SaveCopyKey =
            switch part {
            case .item: try key(item: "other-source")
            case .filename: try key(filename: "replaced.txt")
            case .store: try key(store: "33333333-3333-4333-8333-333333333333")
            }
        var state = SaveCopyLifecycle()
        let request = try #require({ state.begin(key: candidate, current: candidate) }())
        #expect({ !state.receivedVerifiedBytes(request, current: replacement) }())
        #expect(state.outcome == .invalidated && !state.wantsPresentation)
    }
}
