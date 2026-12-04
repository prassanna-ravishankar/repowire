import Foundation

/// A durable recurring responsibility, distinct from its individual work records.
public struct RecurringJob: Codable, Hashable, Sendable, Identifiable {
    public var calendarId: String
    public var title: String?
    public var state: String?
    public var cron: String?
    public var nextDueAt: String?
    public var lastOccurrenceWorkId: String?
    public var assignedPeerId: String?
    public var updatedAt: String?
    public var execution: JobExecution?

    public var id: String { calendarId }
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
