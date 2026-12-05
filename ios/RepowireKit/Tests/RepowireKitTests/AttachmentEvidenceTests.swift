import Foundation
import Testing

@testable import RepowireKit

@Suite struct AttachmentEvidenceTests {
    let decoder = RelayAPI.decoder
    let projection = #"{"version":1,"scope":"loaded_direct_items","status":"complete"}"#
    let reference =
        #"{"slot":2,"attachment_id":"id","filename":"report.pdf","size":0,"metadata_limited":false,"storage_origin":{"state":"verified","path":"/private"}}"#

    func page(_ evidence: String, capability: String? = nil) throws -> ConversationPage {
        let cap = capability.map { ",\"attachment_projection\":\($0)" } ?? ""
        let json = """
            {"peer":"p","zoom":"direct"\(cap),"items":[{"id":"i","source":"inbox","kind":"message","type":"message","peer":"p","from":{"name":"human","role":"human"},"excerpt":"kept","created_at":"","attachment_evidence":\(evidence)}]}
            """
        return try decoder.decode(ConversationPageWire.self, from: Data(json.utf8)).page
    }

    @Test func mixedPageCapabilityNeverBecomesCompleteUntilWindowReplacement() throws {
        let known = try decoder.decode(AttachmentProjection.self, from: Data(projection.utf8))
        let future = try decoder.decode(
            AttachmentProjection.self, from: Data(#"{"version":2,"scope":"loaded_direct_items","status":"complete"}"#.utf8))
        #expect(AttachmentProjection.mergingLoaded(nil, future) == nil)
        #expect(AttachmentProjection.mergingLoaded(known, known)?.status == "complete")
        let mixed = AttachmentProjection.mergingLoaded(known, future)
        #expect(mixed?.isSupported == true && mixed?.status == "limited")
        #expect(AttachmentProjection.mergingLoaded(mixed, known)?.status == "limited")
        #expect(known.status == "complete")
    }

    @Test func invalidOmittedCountCannotAdvertiseComplete() throws {
        for count in ["-1", "9007199254740992"] {
            let p = try page("{\"status\":\"complete\",\"references\":[],\"omitted_count\":\(count)}", capability: projection)
            #expect(p.items.count == 1 && p.items.first?.excerpt == "kept")
            #expect(p.items.first?.attachmentEvidence?.status == "limited")
            #expect(p.items.first?.attachmentEvidence?.omittedCount == nil)
        }
        for evidence in [#"{"status":"complete","references":[]}"#, #"{"status":"complete","references":[],"omitted_count":0}"#] {
            let p = try page(evidence, capability: projection)
            #expect(p.items.first?.attachmentEvidence?.status == "complete")
        }
    }

    @Test func malformedOptionalEvidenceDoesNotLoseMessage() throws {
        for evidence in ["true", "42", #"{"status":"future","references":[]}"#, #"{"status":"complete","references":true}"#] {
            let p = try page(evidence, capability: projection)
            #expect(p.items.count == 1)
            #expect(p.items.first?.excerpt == "kept")
            #expect(p.items.first?.attachmentEvidence?.status == "unavailable")
        }
    }
    @Test func unsupportedVersusEmptyAndPartial() throws {
        let empty = #"{"status":"complete","references":[]}"#
        let old = try page(empty)
        #expect(!AttachmentEvidenceIndex(scope: "a", projection: old.attachmentProjection, items: old.items).supported)
        let future = try page(empty, capability: #"{"version":2,"scope":"loaded_direct_items","status":"complete"}"#)
        #expect(future.attachmentProjection?.isSupported == false)
        let p = try page(empty, capability: projection)
        let index = AttachmentEvidenceIndex(scope: "a", projection: p.attachmentProjection, items: p.items)
        #expect(index.supported && !index.limited && index.rows.isEmpty)
        let partial = try page("{\"status\":\"complete\",\"references\":[true,\(reference)]}", capability: projection)
        #expect(partial.items.first?.attachmentEvidence?.status == "limited")
        #expect(partial.items.first?.attachmentEvidence?.references.first?.slot == 2)
    }
    @Test func copiedOriginNeverGrantsOpenAndIdentityIsNotTruncated() throws {
        let raw = reference.replacingOccurrences(of: "\"id\"", with: "\"\(String(repeating: "x", count: 129))\"")
        let p = try page("{\"status\":\"complete\",\"references\":[\(raw)]}", capability: projection)
        let r = try #require(p.items.first?.attachmentEvidence?.references.first)
        #expect(r.attachmentId == nil && r.metadataLimited)
        #expect(r.storageOrigin.state == "unknown" && r.size == 0)
        let other = try page("{\"status\":\"complete\",\"references\":[\(reference)]}", capability: projection)
        let a = AttachmentEvidenceIndex(scope: "account1", projection: other.attachmentProjection, items: other.items)
        let b = AttachmentEvidenceIndex(scope: "account2", projection: other.attachmentProjection, items: other.items)
        #expect(a.rows.first?.id != b.rows.first?.id)
        #expect(a.rows.first?.item.isFromHuman == true)
        let cleared = try page(#"{"status":"complete","references":[]}"#, capability: projection)
        #expect(AttachmentEvidenceIndex(scope: "account1", projection: cleared.attachmentProjection, items: cleared.items).rows.isEmpty)
    }
}
