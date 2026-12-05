import Foundation

public struct ActivityBinding: Hashable, Sendable {
    public let durable: String
    public let runtime: String
}

public struct ActivityReadScope: Hashable, Sendable {
    public let generation: UInt64
    /// Explicit authenticated read target; nil is positively selected home.
    public let machine: String?
    public let peerId: String
    public let binding: ActivityBinding

    public init(generation: UInt64, machine: String?, peerId: String, binding: ActivityBinding) {
        self.generation = generation
        self.machine = machine
        self.peerId = peerId
        self.binding = binding
    }
}

public struct CommandActivityState: Codable, Hashable, Sendable {
    public var lifecycle: String
    public var outcome: String
    public var conflict: Bool

    /// Matches daemon proto.MergeCommandState. Ended is not succeeded.
    public func merging(_ next: Self) -> Self {
        if conflict || next.conflict {
            return Self(lifecycle: lifecycle == "ended" ? "ended" : next.lifecycle, outcome: "unknown", conflict: true)
        }
        if lifecycle == "ended", next.lifecycle != "ended" { return self }
        if lifecycle == "ended", next.lifecycle == "ended", outcome != next.outcome {
            return Self(lifecycle: "ended", outcome: "unknown", conflict: true)
        }
        return next
    }
}

public struct CommandObservation: Codable, Hashable, Sendable {
    public var type: String
    public var profile: String
    public var runtimeSessionId: String
    public var turnId: String
    public var itemId: String
    public var phase: String
    public var status: String
    public var command: String
    public var output: String?
    public var exitCode: Int?
    public var commandTruncated: Bool
    public var outputTruncated: Bool
}

/// Broad source envelope with a sealed, kind-selected observation payload.
/// A conflict marker deliberately has no observation.
public struct RuntimeActivity: Codable, Hashable, Sendable {
    public var version: Int
    public var family: String
    public var kind: String
    public var subjectId: String
    public var peerId: String
    public var sessionId: String
    public var repowireSessionId: String
    public var runtimeSessionId: String
    public var turnId: String
    public var observation: ActivityObservation?
    public var conflictPhase: String?
    public var state: CommandActivityState
    public var authority: String
    public var coverage: String
    public var freshness: String

    public var supported: Bool {
        guard version == 1, family == "tool", ["command", "mcp", "dynamic"].contains(kind), !subjectId.isEmpty, !peerId.isEmpty,
            !runtimeSessionId.isEmpty, !turnId.isEmpty, !repowireSessionId.isEmpty,
            sessionId == repowireSessionId, coverage == "partial", freshness == "last_observed",
            ["running", "ended", "unknown"].contains(state.lifecycle),
            ["unknown", "succeeded", "failed", "declined"].contains(state.outcome)
        else { return false }
        if kind != "command", ![runtimeSessionId, turnId].allSatisfy(ToolObservation.validNativeID) { return false }
        if state.conflict {
            return authority == "daemon_recorded" && observation == nil && state.lifecycle == "unknown" && state.outcome == "unknown"
                && conflictPhase.map { ["started", "completed"].contains($0) } == true
        }
        guard authority == "bridge_observed", conflictPhase == nil, let payload = observation else { return false }
        if case .metadata(let tool) = payload {
            return tool.supported(kind: kind) && tool.runtimeSessionId == runtimeSessionId && tool.turnId == turnId
                && state == tool.expectedState
        }
        guard kind == "command", case .command(let observation) = payload,
            observation.type == "activity_observation", observation.profile == "codex-command-0.172.0-v1",
            observation.runtimeSessionId == runtimeSessionId, observation.turnId == turnId,
            !observation.itemId.isEmpty, observation.command.utf8.count <= 4096,
            (observation.output?.utf8.count ?? 0) <= 16384
        else { return false }
        if observation.phase == "started" {
            return observation.status == "inProgress" && observation.output == nil && observation.exitCode == nil
                && state.lifecycle == "running" && state.outcome == "unknown"
        }
        guard observation.phase == "completed", ["completed", "failed", "declined"].contains(observation.status),
            state.lifecycle == "ended"
        else { return false }
        let expected: String
        if observation.status == "declined" {
            expected = "declined"
        } else if observation.status == "failed" || observation.exitCode.map({ $0 != 0 }) == true {
            expected = "failed"
        } else if observation.exitCode == 0 {
            expected = "succeeded"
        } else {
            expected = "unknown"
        }
        return state.outcome == expected
    }
}

extension RuntimeActivity {
    private enum CodingKeys: String, CodingKey {
        case version, family, kind, subjectId, peerId, sessionId, repowireSessionId, runtimeSessionId, turnId
        case observation, conflictPhase, state, authority, coverage, freshness
    }
    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        version = try c.decode(Int.self, forKey: .version)
        family = try c.decode(String.self, forKey: .family)
        kind = try c.decode(String.self, forKey: .kind)
        subjectId = try c.decode(String.self, forKey: .subjectId)
        peerId = try c.decode(String.self, forKey: .peerId)
        sessionId = try c.decode(String.self, forKey: .sessionId)
        repowireSessionId = try c.decode(String.self, forKey: .repowireSessionId)
        runtimeSessionId = try c.decode(String.self, forKey: .runtimeSessionId)
        turnId = try c.decode(String.self, forKey: .turnId)
        conflictPhase = try c.decodeIfPresent(String.self, forKey: .conflictPhase)
        state = try c.decode(CommandActivityState.self, forKey: .state)
        authority = try c.decode(String.self, forKey: .authority)
        coverage = try c.decode(String.self, forKey: .coverage)
        freshness = try c.decode(String.self, forKey: .freshness)
        switch kind {
        case "command": observation = try c.decodeIfPresent(CommandObservation.self, forKey: .observation).map(ActivityObservation.command)
        case "mcp", "dynamic":
            if state.conflict, c.contains(.observation) {
                throw DecodingError.dataCorruptedError(
                    forKey: .observation, in: c, debugDescription: "Conflict marker must omit observation")
            }
            observation = try c.decodeIfPresent(ToolObservation.self, forKey: .observation).map(ActivityObservation.metadata)
        default:
            throw DecodingError.dataCorruptedError(forKey: .kind, in: c, debugDescription: "Unsupported activity kind")
        }
    }
}

/// Reuses the ordinary event decoder. Unknown/malformed typed data cannot
/// discard the ordinary cursor or surrounding GET/SSE events.
public struct ReceivedMeshEvent: Decodable {
    public var event: MeshEvent
    public init(from decoder: Decoder) throws {
        event = try MeshEvent(from: decoder)
        if event.type == "runtime_activity", let activity = try? RuntimeActivity(from: decoder), activity.supported {
            if let bytes = try? JSONEncoder().encode(activity),
                bytes.count + event.id.utf8.count + event.timestamp.utf8.count + 64 <= 24 * 1024
            {
                event.runtimeActivity = activity
            }
        }
    }
}

public struct CommandActivityRow: Identifiable, Hashable, Sendable {
    public struct Key: Hashable, Sendable {
        public let scope: ActivityReadScope
        public let subject: String
    }
    public let id: Key
    public var state: CommandActivityState
    public var observation: ActivityObservation?
    public var kind = "command"
    public var sourceInconsistent = false
    public var firstObserved: String
    public var lastObserved: String
    public var localConflict = false
    public var clippedUncertainty = false
    public var date: Date? { MeshEvent.parseDate(firstObserved) }
    public var viewId: String {
        let parts = [
            String(id.scope.generation), id.scope.machine.map { "remote:" + $0 } ?? "home", id.scope.peerId,
            id.scope.binding.durable, id.scope.binding.runtime, id.subject,
        ]
        return "activity:" + parts.map { "\($0.utf8.count):\($0)" }.joined()
    }
}

/// Bounded snapshot, not a durable history cache or server-expiry guarantee.
public struct ActivityWindow: Sendable {
    /// An opaque subject must not fuse two known native calls.
    private struct NativeIdentity {
        let kind: String
        let turn: String
        var item: String?
        var profile: String?
        init(_ value: RuntimeActivity) {
            kind = value.kind
            turn = value.turnId
            item = value.observation?.itemId
            profile = value.observation?.toolValue?.profile ?? value.observation?.commandValue?.profile
        }
        func agrees(with other: Self) -> Bool {
            kind == other.kind && turn == other.turn && (item == nil || other.item == nil || item == other.item)
                && (profile == nil || other.profile == nil || profile == other.profile)
        }
    }
    private struct Record: Sendable {
        var scope: ActivityReadScope
        var eventId: String
        var timestamp: String
        var activity: RuntimeActivity
        var bytes: Int
        var localConflict = false
        var sourceInconsistent = false
    }
    private var records: [Record] = []
    public private(set) var clipped = false
    public let byteLimit: Int
    public let observationLimit: Int
    public let subjectLimit: Int

    public init(byteLimit: Int = 512 * 1024, observationLimit: Int = 500, subjectLimit: Int = 256) {
        self.byteLimit = max(0, byteLimit)
        self.observationLimit = max(0, observationLimit)
        self.subjectLimit = max(0, subjectLimit)
    }

    public mutating func clear() {
        records = []
        clipped = false
    }
    public mutating func remove(scope: ActivityReadScope) {
        records.removeAll { $0.scope == scope }
        if records.isEmpty { clipped = false }
    }

    public mutating func ingest(_ event: MeshEvent, scope: ActivityReadScope) {
        guard let activity = event.runtimeActivity, activity.supported,
            activity.peerId == scope.peerId, activity.repowireSessionId == scope.binding.durable,
            activity.runtimeSessionId == scope.binding.runtime
        else { return }
        if let index = records.firstIndex(where: { $0.scope == scope && $0.eventId == event.id }) {
            // Bounded LOCAL evidence, never a fabricated daemon envelope/event.
            if records[index].activity != activity { records[index].localConflict = true }
            if NativeIdentity(records[index].activity).agrees(with: NativeIdentity(activity)) {
                records[index].sourceInconsistent =
                    records[index].sourceInconsistent || activity.observation?.toolValue?.sourceInconsistent == true
            }
            return
        }
        guard let encoded = try? JSONEncoder().encode(activity) else { return }
        let bytes =
            encoded.count + event.id.utf8.count + event.timestamp.utf8.count
            + scope.peerId.utf8.count + (scope.machine?.utf8.count ?? 0)
        records.append(
            Record(
                scope: scope, eventId: event.id, timestamp: event.timestamp, activity: activity, bytes: bytes,
                sourceInconsistent: activity.observation?.toolValue?.sourceInconsistent == true))
        while records.count > observationLimit || records.reduce(0, { $0 + $1.bytes }) > byteLimit
            || Set(records.map { CommandActivityRow.Key(scope: $0.scope, subject: $0.activity.subjectId) }).count > subjectLimit
        {
            guard let oldest = records.first else { break }
            let key = CommandActivityRow.Key(scope: oldest.scope, subject: oldest.activity.subjectId)
            records.removeAll { CommandActivityRow.Key(scope: $0.scope, subject: $0.activity.subjectId) == key }
            clipped = true
        }
    }

    public func rows(for scope: ActivityReadScope) -> [CommandActivityRow] {
        var rows: [CommandActivityRow] = []
        var positions: [String: Int] = [:]
        var identities: [String: NativeIdentity] = [:]
        for record in records where record.scope == scope {
            let value = record.activity
            let state =
                record.localConflict
                ? value.state.merging(.init(lifecycle: "unknown", outcome: "unknown", conflict: true)) : value.state
            if let index = positions[value.subjectId] {
                let incoming = NativeIdentity(value)
                if let known = identities[value.subjectId], !known.agrees(with: incoming) {
                    rows[index].localConflict = true
                    rows[index].state.outcome = "unknown"
                    rows[index].state.conflict = true
                    continue  // Preserve the first native call's lifecycle and preview; do not associate another call.
                }
                if identities[value.subjectId]?.item == nil, let item = incoming.item { identities[value.subjectId]?.item = item }
                if identities[value.subjectId]?.profile == nil, let profile = incoming.profile {
                    identities[value.subjectId]?.profile = profile
                }
                rows[index].state = rows[index].state.merging(state)
                rows[index].localConflict = rows[index].localConflict || record.localConflict
                // Prefer the retained completion preview, without reopening on a late start.
                if rows[index].kind == value.kind, let observation = value.observation,
                    rows[index].observation == nil || observation.phase == "completed"
                {
                    rows[index].observation = observation
                }
                if let next = MeshEvent.parseDate(record.timestamp),
                    MeshEvent.parseDate(rows[index].lastObserved).map({ next > $0 }) ?? true
                {
                    rows[index].lastObserved = record.timestamp
                }
            } else {
                positions[value.subjectId] = rows.count
                identities[value.subjectId] = NativeIdentity(value)
                rows.append(
                    CommandActivityRow(
                        id: .init(scope: scope, subject: value.subjectId), state: state,
                        observation: value.observation, kind: value.kind, firstObserved: record.timestamp, lastObserved: record.timestamp))
            }
            if let index = positions[value.subjectId] {
                rows[index].localConflict = rows[index].localConflict || record.localConflict
                rows[index].sourceInconsistent = rows[index].sourceInconsistent || record.sourceInconsistent
            }
        }
        // Derived uncertainty does not fabricate a journal conflict while merging later facts.
        for index in rows.indices where rows[index].sourceInconsistent { rows[index].state.outcome = "unknown" }
        if clipped {
            // Evicted evidence may have contained a conflict for a subject that
            // later reappears. Do not resurrect clean success from that prefix.
            for index in rows.indices {
                rows[index].state.outcome = "unknown"
                rows[index].clippedUncertainty = true
            }
        }
        return rows
    }
}

public enum ActivityReadChanged: Error { case connection }

/// Production read fence, also exercised with deterministic held completions.
public enum ActivityReadGuard {
    @MainActor public static func requireCurrent(generation: UInt64, currentGeneration: UInt64) throws {
        guard generation == currentGeneration else { throw ActivityReadChanged.connection }
    }

    @MainActor public static func read<Value: Sendable>(
        generation: UInt64, currentGeneration: () -> UInt64, operation: @MainActor () async throws -> Value
    ) async throws -> Value {
        guard generation == currentGeneration() else { throw ActivityReadChanged.connection }
        do {
            let value = try await operation()
            guard generation == currentGeneration() else { throw ActivityReadChanged.connection }
            return value
        } catch {
            guard generation == currentGeneration() else { throw ActivityReadChanged.connection }
            throw error
        }
    }
}

/// Cursor accounting precedes preview admission. Typed traffic does not enter
/// the legacy transcript/read-mark/reconciliation path.
public struct ActivityEventBatch: Sendable {
    public let cursor: String?
    public let legacy: [MeshEvent]
    public let typed: [MeshEvent]
    public init(_ events: [MeshEvent]) {
        cursor = events.last?.id
        legacy = events.filter { $0.type != "runtime_activity" }
        typed = events.filter { $0.type == "runtime_activity" }
    }
}
