import Foundation

/// Decoded private text, not an execution result or a redaction guarantee.
/// Go's escaped 20/24 KiB envelope limits belong to daemon admission. The client
/// enforces semantic/UTF-8 bounds and its existing window counts stored bytes.
public struct ToolResultPreview: Codable, Hashable, Sendable {
    public struct Atom: Codable, Hashable, Sendable {
        public let entryIndex: Int
        public let text: String
        public let limited: Bool
        private enum CodingKeys: String, CodingKey, CaseIterable { case entryIndex, text, limited }
        public init(from decoder: Decoder) throws {
            try requireFields(decoder, CodingKeys.allCases.map(\.rawValue))
            let c = try decoder.container(keyedBy: CodingKeys.self)
            entryIndex = try c.decode(Int.self, forKey: .entryIndex)
            text = try c.decode(String.self, forKey: .text)
            limited = try c.decode(Bool.self, forKey: .limited)
        }
    }
    public let availability: String
    public let sourceIssue: String?
    public let entriesTotal: Int?
    public let entriesScanned: Int
    public let entriesUnscanned: Int?
    public let textSeenScanned: Int
    public let textOmittedScanned: Int
    public let unsupportedEntriesScanned: Int
    public let atoms: [Atom]
    public let scanLimited: Bool
    public let limited: Bool
    private enum CodingKeys: String, CodingKey, CaseIterable {
        case availability, sourceIssue, entriesTotal, entriesScanned, entriesUnscanned
        case textSeenScanned, textOmittedScanned, unsupportedEntriesScanned, atoms, scanLimited, limited
    }
    public init(from decoder: Decoder) throws {
        try requireFields(decoder, CodingKeys.allCases.map(\.rawValue))
        let c = try decoder.container(keyedBy: CodingKeys.self)
        availability = try c.decode(String.self, forKey: .availability)
        sourceIssue = try c.decodeIfPresent(String.self, forKey: .sourceIssue)
        entriesTotal = try c.decodeIfPresent(Int.self, forKey: .entriesTotal)
        entriesScanned = try c.decode(Int.self, forKey: .entriesScanned)
        entriesUnscanned = try c.decodeIfPresent(Int.self, forKey: .entriesUnscanned)
        textSeenScanned = try c.decode(Int.self, forKey: .textSeenScanned)
        textOmittedScanned = try c.decode(Int.self, forKey: .textOmittedScanned)
        unsupportedEntriesScanned = try c.decode(Int.self, forKey: .unsupportedEntriesScanned)
        atoms = try c.decode([Atom].self, forKey: .atoms)
        scanLimited = try c.decode(Bool.self, forKey: .scanLimited)
        limited = try c.decode(Bool.self, forKey: .limited)
    }
    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(availability, forKey: .availability)
        try c.encode(sourceIssue, forKey: .sourceIssue)
        try c.encode(entriesTotal, forKey: .entriesTotal)
        try c.encode(entriesScanned, forKey: .entriesScanned)
        try c.encode(entriesUnscanned, forKey: .entriesUnscanned)
        try c.encode(textSeenScanned, forKey: .textSeenScanned)
        try c.encode(textOmittedScanned, forKey: .textOmittedScanned)
        try c.encode(unsupportedEntriesScanned, forKey: .unsupportedEntriesScanned)
        try c.encode(atoms, forKey: .atoms)
        try c.encode(scanLimited, forKey: .scanLimited)
        try c.encode(limited, forKey: .limited)
    }
    func supported(phase: String, eligibleEnd: Bool) -> Bool {
        guard atoms.count <= 8 else { return false }
        if phase == "started" {
            guard availability == "not_captured_start" else { return false }
        } else if !eligibleEnd {
            guard availability == "omitted_outcome" else { return false }
        } else if !["available", "not_provided", "unavailable"].contains(availability) {
            return false
        }
        if availability == "available" {
            guard sourceIssue == nil, let total = entriesTotal, (0...8_388_608).contains(total),
                entriesScanned == min(total, 32), entriesUnscanned == total - entriesScanned,
                scanLimited == (total > entriesScanned), textSeenScanned >= atoms.count,
                textSeenScanned <= entriesScanned, textOmittedScanned == textSeenScanned - atoms.count,
                unsupportedEntriesScanned == entriesScanned - textSeenScanned
            else { return false }
            var prior = -1
            var bytes = 0
            for atom in atoms {
                guard atom.entryIndex > prior, atom.entryIndex >= 0, atom.entryIndex < entriesScanned,
                    atom.text.utf8.count <= 4096
                else { return false }
                prior = atom.entryIndex
                bytes += atom.text.utf8.count
            }
            guard bytes <= 16384 else { return false }
        } else {
            guard entriesTotal == nil, entriesUnscanned == nil, entriesScanned == 0, textSeenScanned == 0,
                textOmittedScanned == 0, unsupportedEntriesScanned == 0, atoms.isEmpty, !scanLimited
            else { return false }
            if availability == "unavailable" {
                guard sourceIssue == "missing" || sourceIssue == "malformed" else { return false }
            } else if sourceIssue != nil {
                return false
            }
        }
        let expected =
            availability == "unavailable" || availability == "omitted_outcome" || scanLimited
            || unsupportedEntriesScanned > 0 || textOmittedScanned > 0 || atoms.contains(where: \.limited)
        return limited == expected
    }
}

private struct PreviewField: CodingKey {
    let stringValue: String
    var intValue: Int? { nil }
    init?(stringValue: String) { self.stringValue = stringValue }
    init?(intValue: Int) { return nil }
}
private func requireFields(_ decoder: Decoder, _ expected: [String]) throws {
    let c = try decoder.container(keyedBy: PreviewField.self)
    guard Set(c.allKeys.map(\.stringValue)) == Set(expected) else {
        throw DecodingError.dataCorrupted(.init(codingPath: decoder.codingPath, debugDescription: "Unsupported result preview fields"))
    }
}
