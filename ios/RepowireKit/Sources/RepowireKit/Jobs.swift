import Foundation

/// A durable recurring responsibility, distinct from its individual work records.
public struct RecurringJob: Codable, Hashable, Sendable, Identifiable {
    public var calendarId: String
    public var title: String?
    public var state: String?
    public var cron: String?
    public var nextDueAt: String?
    public var lastOccurrenceWorkId: String?
    public var lastMaterializedAt: String?
    public var assignedPeerId: String?
    public var updatedAt: String?
    public var execution: JobExecution?

    public var id: String { calendarId }

    /// States of the loaded records explicitly linked to this calendar.
    /// A missing state remains an unknown item rather than disappearing.
    public func loadedRunStates(in work: [Job]) -> [String?] {
        Set(work.filter { $0.calendarId == id }.map(\.state)).sorted { first, second in
            guard let first else { return false }
            guard let second else { return true }
            return first < second
        }
    }
}

/// Uses the calendar's recorded occurrence creation time, never its edit time.
public enum RecurringJobSort: String, CaseIterable, Sendable {
    case name, latestRunCreated

    public func sorted(_ jobs: [RecurringJob]) -> [RecurringJob] {
        jobs.sorted { first, second in
            if self == .latestRunCreated {
                let a = first.lastOccurrenceWorkId.flatMap { $0.isEmpty ? nil : first.lastMaterializedAt.flatMap(MeshEvent.parseDate) }
                let b = second.lastOccurrenceWorkId.flatMap { $0.isEmpty ? nil : second.lastMaterializedAt.flatMap(MeshEvent.parseDate) }
                if a != b {
                    if let a, let b { return a > b }
                    return a != nil
                }
                return first.id < second.id
            }
            let order = (first.title ?? first.id).localizedStandardCompare(second.title ?? second.id)
            return order == .orderedSame ? first.id < second.id : order == .orderedAscending
        }
    }
}

public enum JobAttemptExecutor: Equatable, Sendable {
    case sharedWithRun
    case recordedPeerId(String)
    case unknown
}

extension JobStatus {
    /// Both references come from this same work record on its owning machine.
    /// No friendly names or current peer aliases participate in the comparison.
    public func executorForAttempt(at index: Int) -> JobAttemptExecutor {
        guard let attempts = runner?.attempts, attempts.indices.contains(index),
            let peerId = attempts[index].assignedPeerId, !peerId.isEmpty
        else { return .unknown }
        if let runPeerId = assignedPeerId, !runPeerId.isEmpty, runPeerId == peerId { return .sharedWithRun }
        return .recordedPeerId(peerId)
    }
}

/// Detail is read only for the selected work record, never for every list row.
public struct JobStatus: Decodable, Sendable {
    public var jobId: String?
    public var workId: String?
    public var title: String?
    public var state: String?
    public var sourceKind: String?
    public var sourceId: String?
    public var stateReason: String?
    public var phase: String?
    public var resultSummary: String?
    public var assignedPeerId: String?
    public var dueAt: String?
    public var createdAt: String?
    public var updatedAt: String?
    public var execution: JobExecution?
    public var runner: JobRunner?
    public var progressEvents: [JobProgressNote]?
}

public struct JobExecution: Codable, Hashable, Sendable {
    public var prompt: JobPrompt?
    public var processScope: String?
    public var continuity: String?
    public var target: JobExecutionTarget?
}

public struct JobExecutionTarget: Codable, Hashable, Sendable {
    public var assignedPeerId: String?
    public var backend: String?
    public var path: String?
}

public struct JobPrompt: Codable, Hashable, Sendable {
    public var body: String?
}

public struct JobRunner: Decodable, Sendable {
    public var attempts: [JobAttempt]?
}

public struct JobAttempt: Decodable, Sendable {
    public var attemptId: String?
    public var status: String?
    public var phase: String?
    public var startedAt: String?
    public var completedAt: String?
    public var assignedPeerId: String?
}

public struct JobProgressNote: Decodable, Sendable {
    public var at: String?
    public var note: String?
    public var state: String?
}

public struct JobResult: Decodable, Sendable {
    public var resultState: String?
    public var state: String?
    public var summary: String?
    public var completedAt: String?
    public var error: JobFailure?
    // Artifact formats are producer-owned. Keep unknown entries out of the UI.
    public var artifacts: [JobArtifact]?

    enum CodingKeys: String, CodingKey { case resultState, state, summary, completedAt, error, artifacts }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        resultState = try c.decodeIfPresent(String.self, forKey: .resultState)
        state = try c.decodeIfPresent(String.self, forKey: .state)
        summary = try c.decodeIfPresent(String.self, forKey: .summary)
        completedAt = try c.decodeIfPresent(String.self, forKey: .completedAt)
        error = try c.decodeIfPresent(JobFailure.self, forKey: .error)
        artifacts = try c.decodeIfPresent(Lossy<JobArtifact>.self, forKey: .artifacts)?.elements.filter {
            $0.filename != nil || $0.path != nil || $0.title != nil
        }
    }
}

public struct JobFailure: Decodable, Sendable {
    public var code: String?
    public var message: String?
}

public struct JobArtifact: Decodable, Sendable {
    public var filename: String?
    public var path: String?
    public var title: String?
}

/// One retained work record in daemon order. Attempts never acquire another row.
public struct RecordedJobRun: Decodable, Sendable, Identifiable {
    public var job: Job
    public var scheduledDueAt: String?
    public var timestampBasis: String
    public var id: String { job.id }

    public init(job: Job, scheduledDueAt: String?, timestampBasis: String) {
        self.job = job
        self.scheduledDueAt = scheduledDueAt
        self.timestampBasis = timestampBasis
    }

    private enum CodingKeys: String, CodingKey { case scheduledDueAt, timestampBasis }

    public init(from decoder: Decoder) throws {
        job = try Job(from: decoder)
        let c = try decoder.container(keyedBy: CodingKeys.self)
        scheduledDueAt = try c.decodeIfPresent(String.self, forKey: .scheduledDueAt)
        timestampBasis = try c.decode(String.self, forKey: .timestampBasis)
    }

    /// Basis names the source, not its validity. Never substitute now or the epoch.
    public var recordedDate: Date? {
        let raw: String?
        switch timestampBasis {
        case "scheduled": raw = scheduledDueAt
        case "created": raw = job.createdAt
        default: raw = nil
        }
        guard let raw,
            raw.range(
                of: #"^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$"#,
                options: .regularExpression) != nil
        else { return nil }
        let day = raw.prefix(10).split(separator: "-").compactMap { Int($0) }
        let clock = raw.dropFirst(11).prefix(8).split(separator: ":").compactMap { Int($0) }
        guard day.count == 3, clock.count == 3 else { return nil }
        let year = day[0]
        let leap = year.isMultiple(of: 4) && (!year.isMultiple(of: 100) || year.isMultiple(of: 400))
        let days = [31, leap ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31]
        guard (1...12).contains(day[1]), (1...days[day[1] - 1]).contains(day[2]),
            (0...23).contains(clock[0]), (0...59).contains(clock[1]), (0...59).contains(clock[2]),
            let date = MeshEvent.parseDate(raw)
        else { return nil }
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = .gmt
        let components = calendar.dateComponents([.era, .year], from: date)
        guard let parsedYear = components.year else { return nil }
        let utcYear = components.era == 0 ? 1 - parsedYear : parsedYear
        return (0...9999).contains(utcYear) ? date : nil
    }
}

public struct JobRunsPage: Decodable, Sendable {
    public var work: [RecordedJobRun]
    public var nextCursor: String?

    public init(work: [RecordedJobRun], nextCursor: String?) {
        self.work = work
        self.nextCursor = nextCursor
    }

    private enum CodingKeys: String, CodingKey { case work, nextCursor }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        work = try c.decode([RecordedJobRun].self, forKey: .work)
        guard c.contains(.nextCursor) else {
            throw DecodingError.keyNotFound(
                CodingKeys.nextCursor, .init(codingPath: decoder.codingPath, debugDescription: "Missing run history cursor"))
        }
        nextCursor = try c.decodeIfPresent(String.self, forKey: .nextCursor)
    }
}
