import Foundation

/// Candidate identity only. The authenticated origin must confirm it at read time.
public struct LocalAttachmentBinding: Codable, Hashable, Sendable {
    public let version: Int
    public let storeId: String
    public let instanceId: String

    public func matches(_ attachmentId: String?) -> Bool {
        version == 1 && Self.isUUID(storeId) && Self.isUUID(instanceId) && instanceId == attachmentId
    }
    static func isUUID(_ value: String) -> Bool {
        guard let uuid = UUID(uuidString: value), uuid.uuidString.lowercased() == value else { return false }
        return value[value.index(value.startIndex, offsetBy: 14)] == "4"
            && "89ab".contains(value[value.index(value.startIndex, offsetBy: 19)])
    }
    public init(from decoder: Decoder) throws {
        struct Wire: Decodable {
            let version: Int
            let storeId: String
            let instanceId: String
        }
        let wire = try? Wire(from: decoder)
        version = wire?.version ?? 0
        storeId = wire?.storeId ?? ""
        instanceId = wire?.instanceId ?? ""
    }
    var payload: [String: Any] { ["version": version, "store_id": storeId, "instance_id": instanceId] }
}
