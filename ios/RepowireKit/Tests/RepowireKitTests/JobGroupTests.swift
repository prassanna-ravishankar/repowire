import Foundation
import Testing

@testable import RepowireKit

/// A job's list view: the daemon's own call when it sends one, else its state.
@Suite struct JobGroupTests {
    func job(_ state: String, group: String? = nil) -> Job {
        Job(jobId: "j", state: state, updatedAt: "2026-11-01T00:00:00Z", group: group)
    }

    @Test func theDaemonsGroupDecides() {
        // A failure the daemon moved out of attention (older than a week).
        let old = job("failed", group: "closed")
        #expect(JobGroup.closed.contains(old) && !JobGroup.attention.contains(old))
    }

    @Test func anOlderDaemonsRowsGroupByState() {
        #expect(JobGroup.attention.contains(job("failed")))
        #expect(JobGroup.active.contains(job("running")))
        #expect(JobGroup.closed.contains(job("completed")))
    }

    @Test func aGroupThisAppDoesNotKnowFallsBackToState() {
        #expect(JobGroup.active.contains(job("scheduled", group: "recurring")))
    }

    @Test func theFieldDecodes() throws {
        let json = #"{"job_id":"j","state":"failed","group":"closed"}"#
        let decoded = try RelayAPI.decoder.decode(Job.self, from: Data(json.utf8))
        #expect(decoded.group == "closed")
    }
}
