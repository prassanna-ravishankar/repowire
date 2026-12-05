import Foundation

/// Metadata only: neither copied origin labels nor attachment IDs grant file access.
public struct AttachmentProjection: Codable, Hashable, Sendable {
    public let version: Int
    public let scope: String
    public let status: String
    public var isSupported: Bool {
        version == 1 && scope == "loaded_direct_items" && ["complete", "limited"].contains(status)
    }
    /// Aggregate only the pages actually loaded in the current accepted scope.
    /// Mixed unsupported/limited pages stay limited until a full window replace.
    public static func mergingLoaded(_ previous: Self?, _ next: Self?) -> Self? {
        let a = previous?.isSupported == true ? previous : nil
        let b = next?.isSupported == true ? next : nil
        guard a != nil || b != nil else { return nil }
        return Self(status: a?.status == "complete" && b?.status == "complete" ? "complete" : "limited")
    }
    private init(status: String) {
        version = 1
        scope = "loaded_direct_items"
        self.status = status
    }
    public init(from decoder: Decoder) throws {
        struct Wire: Decodable {
            let version: Int
            let scope: String
            let status: String
        }
        let wire = try? Wire(from: decoder)
        version = wire?.version ?? 0
        scope = wire?.scope ?? ""
        status = wire?.status ?? "unsupported"
    }
}

public struct AttachmentEvidenceReference: Codable, Hashable, Sendable {
    public let slot: Int
    public let localOpenBinding: LocalAttachmentBinding?
    public let attachmentId: String?
    public let filename: String?
    public let contentType: String?
    public let size: Int64?
    public let metadataLimited: Bool
    public let storageOrigin: StorageOrigin

    public struct StorageOrigin: Codable, Hashable, Sendable { public let state: String }
    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let value = try c.decode(Int.self, forKey: .slot)
        guard value >= 0, value <= 9_007_199_254_740_991 else {
            throw DecodingError.dataCorruptedError(forKey: .slot, in: c, debugDescription: "Invalid attachment slot")
        }
        slot = value
        let id = try? c.decode(String.self, forKey: .attachmentId)
        attachmentId = id.flatMap { !$0.isEmpty && $0.utf8.count <= 128 ? $0 : nil }
        let name = try? c.decode(String.self, forKey: .filename)
        filename = name.flatMap { $0.utf8.count <= 256 ? $0 : nil }
        let type = try? c.decode(String.self, forKey: .contentType)
        contentType = type.flatMap { $0.utf8.count <= 128 ? $0 : nil }
        let bytes = try? c.decode(Int64.self, forKey: .size)
        size = bytes.flatMap { $0 >= 0 && $0 <= 9_007_199_254_740_991 ? $0 : nil }
        let candidate = try? c.decode(LocalAttachmentBinding.self, forKey: .localOpenBinding)
        localOpenBinding = candidate.flatMap { $0.matches(id) ? $0 : nil }
        metadataLimited =
            (c.contains(.localOpenBinding) && localOpenBinding == nil) || (try? c.decode(Bool.self, forKey: .metadataLimited)) != false
            || (c.contains(.attachmentId) && attachmentId == nil)
            || (c.contains(.filename) && filename == nil)
            || (c.contains(.contentType) && contentType == nil)
            || (c.contains(.size) && size == nil)
        // This contract intentionally has no verified origin or open capability.
        storageOrigin = StorageOrigin(state: "unknown")
        guard attachmentId != nil || filename != nil || contentType != nil || size != nil else {
            throw DecodingError.dataCorruptedError(forKey: .slot, in: c, debugDescription: "Empty attachment metadata")
        }
    }
    private enum CodingKeys: String, CodingKey {
        case slot, attachmentId, filename, contentType, size, metadataLimited, storageOrigin, localOpenBinding
    }
}

private struct EvidenceReferences: Decodable {
    let elements: [AttachmentEvidenceReference]
    let limited: Bool
    init(from decoder: Decoder) throws {
        var c = try decoder.unkeyedContainer()
        var rows: [AttachmentEvidenceReference] = []
        var loss = (c.count ?? 11) > 10
        var examined = 0
        var slots = Set<Int>()
        while !c.isAtEnd && examined < 10 {
            let child = try c.superDecoder()
            examined += 1
            if let row = try? AttachmentEvidenceReference(from: child), slots.insert(row.slot).inserted {
                rows.append(row)
            } else {
                loss = true
            }
        }
        elements = rows
        limited = loss
    }
}

/// A malformed optional evidence field never discards its conversation message.
public struct AttachmentEvidence: Codable, Hashable, Sendable {
    public let status: String
    public let references: [AttachmentEvidenceReference]
    public let omittedCount: Int?
    public init(from decoder: Decoder) throws {
        struct Wire: Decodable {
            let status: String
            let references: EvidenceReferences
            let omittedCount: Int?
        }
        guard let wire = try? Wire(from: decoder), ["complete", "limited", "unavailable"].contains(wire.status) else {
            status = "unavailable"
            references = []
            omittedCount = nil
            return
        }
        references = wire.status == "unavailable" ? [] : Array(wire.references.elements.prefix(10))
        omittedCount = wire.omittedCount.flatMap { $0 >= 0 && $0 <= 9_007_199_254_740_991 ? $0 : nil }
        status =
            wire.status == "unavailable"
            ? "unavailable"
            : (wire.status == "limited" || (wire.omittedCount != nil && omittedCount == nil)
                || (omittedCount ?? 0) > 0 || references.contains(where: \.metadataLimited)
                || wire.references.limited
                ? "limited" : "complete")
    }
}

/// Source occurrence identity is scoped to this snapshot, not a durable artifact ID.
public struct AttachmentEvidenceRow: Identifiable, Sendable {
    public struct ID: Hashable, Sendable {
        public let scope: String
        public let source: String
        public let peer: String
        public let machine: String?
        public let item: String
        public let slot: Int
    }
    public let id: ID
    public let item: ConversationItem
    public let reference: AttachmentEvidenceReference
}

public struct AttachmentEvidenceIndex: Sendable {
    public let supported: Bool
    public let limited: Bool
    public let rows: [AttachmentEvidenceRow]

    /// Caller supplies the canonical connection/account generation plus view key.
    /// Recompute from current accepted items; never merge slots across snapshots.
    public init(scope: String, projection: AttachmentProjection?, items: [ConversationItem]) {
        supported = projection?.isSupported == true
        guard supported else {
            limited = false
            rows = []
            return
        }
        limited =
            projection?.status == "limited"
            || items.contains {
                $0.attachmentEvidence?.status != "complete"
            }
        rows = items.flatMap { item in
            (item.attachmentEvidence?.references ?? []).map { ref in
                AttachmentEvidenceRow(
                    id: .init(
                        scope: scope, source: item.source, peer: item.peer, machine: item.remote?.machine, item: item.id, slot: ref.slot),
                    item: item, reference: ref)
            }
        }
    }
}
