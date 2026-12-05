import Foundation

/// A sealed payload, encoded as the existing flat `observation` object.
public enum ActivityObservation: Encodable, Hashable, Sendable {
    case command(CommandObservation)
    case metadata(ToolObservation)

    public var phase: String {
        switch self {
        case .command(let value): value.phase
        case .metadata(let value): value.phase
        }
    }
    var itemId: String {
        switch self {
        case .command(let value): value.itemId
        case .metadata(let value): value.itemId
        }
    }
    public var commandValue: CommandObservation? {
        if case .command(let value) = self { value } else { nil }
    }
    public var toolValue: ToolObservation? {
        if case .metadata(let value) = self { value } else { nil }
    }
    public func encode(to encoder: Encoder) throws {
        switch self {
        case .command(let value): try value.encode(to: encoder)
        case .metadata(let value): try value.encode(to: encoder)
        }
    }
}

/// Canonical metadata only: no input, result/error text, media or arbitrary JSON.
public struct ToolObservation: Codable, Hashable, Sendable {
    public let type: String
    public let profile: String
    public let runtimeSessionId: String
    public let turnId: String
    public let itemId: String
    public let phase: String
    public let status: String
    public let server: String?
    public let namespace: String?
    public let tool: String
    public let labelsLimited: Bool
    public let success: Bool?
    public let errorPresent: Bool?
    public let sourceInconsistent: Bool
    public let inputOmitted: Bool
    public let resultTextOmitted: Bool
    public let errorTextOmitted: Bool

    private enum CodingKeys: String, CodingKey, CaseIterable {
        case type, profile, runtimeSessionId, turnId, itemId, phase, status, server, namespace, tool
        case labelsLimited, success, errorPresent, sourceInconsistent, inputOmitted, resultTextOmitted, errorTextOmitted
    }
    private struct Field: CodingKey {
        let stringValue: String
        var intValue: Int? { nil }
        init?(stringValue: String) { self.stringValue = stringValue }
        init?(intValue: Int) { return nil }
    }

    public init(from decoder: Decoder) throws {
        let fields = try decoder.container(keyedBy: Field.self)
        guard Set(fields.allKeys.map(\.stringValue)) == Set(CodingKeys.allCases.map(\.rawValue)) else {
            throw DecodingError.dataCorrupted(.init(codingPath: decoder.codingPath, debugDescription: "Unsupported tool field set"))
        }
        let c = try decoder.container(keyedBy: CodingKeys.self)
        type = try c.decode(String.self, forKey: .type)
        profile = try c.decode(String.self, forKey: .profile)
        runtimeSessionId = try c.decode(String.self, forKey: .runtimeSessionId)
        turnId = try c.decode(String.self, forKey: .turnId)
        itemId = try c.decode(String.self, forKey: .itemId)
        phase = try c.decode(String.self, forKey: .phase)
        status = try c.decode(String.self, forKey: .status)
        server = try c.decodeIfPresent(String.self, forKey: .server)
        namespace = try c.decodeIfPresent(String.self, forKey: .namespace)
        tool = try c.decode(String.self, forKey: .tool)
        labelsLimited = try c.decode(Bool.self, forKey: .labelsLimited)
        success = try c.decodeIfPresent(Bool.self, forKey: .success)
        errorPresent = try c.decodeIfPresent(Bool.self, forKey: .errorPresent)
        sourceInconsistent = try c.decode(Bool.self, forKey: .sourceInconsistent)
        inputOmitted = try c.decode(Bool.self, forKey: .inputOmitted)
        resultTextOmitted = try c.decode(Bool.self, forKey: .resultTextOmitted)
        errorTextOmitted = try c.decode(Bool.self, forKey: .errorTextOmitted)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(type, forKey: .type)
        try c.encode(profile, forKey: .profile)
        try c.encode(runtimeSessionId, forKey: .runtimeSessionId)
        try c.encode(turnId, forKey: .turnId)
        try c.encode(itemId, forKey: .itemId)
        try c.encode(phase, forKey: .phase)
        try c.encode(status, forKey: .status)
        try c.encode(server, forKey: .server)
        try c.encode(namespace, forKey: .namespace)
        try c.encode(tool, forKey: .tool)
        try c.encode(labelsLimited, forKey: .labelsLimited)
        try c.encode(success, forKey: .success)
        try c.encode(errorPresent, forKey: .errorPresent)
        try c.encode(sourceInconsistent, forKey: .sourceInconsistent)
        try c.encode(inputOmitted, forKey: .inputOmitted)
        try c.encode(resultTextOmitted, forKey: .resultTextOmitted)
        try c.encode(errorTextOmitted, forKey: .errorTextOmitted)
    }

    public func supported(kind: String) -> Bool {
        guard type == "activity_observation", inputOmitted, resultTextOmitted, errorTextOmitted,
            [runtimeSessionId, turnId, itemId].allSatisfy(Self.validNativeID),
            !tool.isEmpty, Self.validLabel(tool), server.map(Self.validLabel) ?? true, namespace.map(Self.validLabel) ?? true
        else { return false }
        switch kind {
        case "mcp":
            guard profile == "codex-mcp-v1", server?.isEmpty == false, namespace == nil, success == nil else { return false }
        case "dynamic":
            guard profile == "codex-dynamic-v1", server == nil, errorPresent == nil else { return false }
        default: return false
        }
        guard sourceInconsistent == expectedSourceInconsistent else { return false }
        return phase == "started" && status == "inProgress"
            || phase == "completed" && ["completed", "failed"].contains(status)
    }

    public var expectedState: CommandActivityState {
        var value = CommandActivityState(lifecycle: phase == "completed" ? "ended" : "running", outcome: "unknown", conflict: false)
        if phase == "completed", !sourceInconsistent {
            if status == "failed" {
                value.outcome = "failed"
            } else if profile == "codex-dynamic-v1", success == true {
                value.outcome = "succeeded"
            }
        }
        return value
    }
    private var expectedSourceInconsistent: Bool {
        if phase == "started" { return success != nil || errorPresent == true }
        if profile == "codex-mcp-v1" { return status == "completed" && errorPresent == true }
        return success.map { status == "completed" && !$0 || status == "failed" && $0 } ?? false
    }
    static func validNativeID(_ value: String) -> Bool {
        !value.isEmpty && value.utf8.count <= 128 && !value.contains(where: { "\r\n\0".contains($0) })
    }
    private static func validLabel(_ value: String) -> Bool {
        value.utf8.count <= 128 && value.unicodeScalars.allSatisfy { $0.value >= 32 && $0.value != 127 }
    }
}
