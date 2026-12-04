import Foundation
import Testing

@testable import RepowireKit

@Suite struct JobsTests {
    private func decode<T: Decodable>(_ type: T.Type, _ json: String) throws -> T {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        return try decoder.decode(type, from: Data(json.utf8))
    }

    @Test func `recurring only pages keep distinct responsibilities with the same title`() throws {
        let page = try decode(
            JobsPage.self,
            #"{"work":[],"recurring":[{"calendar_id":"cal-a","title":"Audit","last_occurrence_work_id":"work-a"},{"calendar_id":"cal-b","title":"Audit"},{"title":"missing identity"}],"next_cursor":null}"#
        )
        #expect(page.work.isEmpty)
        #expect(page.recurring.map(\.id) == ["cal-a", "cal-b"])
        #expect(page.recurring[0].lastOccurrenceWorkId == "work-a")
        #expect(page.recurring[1].lastOccurrenceWorkId == nil)
    }

    @Test func `only an explicit calendar source relates a run to a responsibility`() throws {
        let page = try decode(
            JobsPage.self,
            #"{"work":[{"work_id":"work-a","title":"Audit","source_kind":"calendar","source_id":"cal-a","group":"closed","state":"failed"},{"work_id":"work-b","title":"Audit","source_kind":"ask","source_id":"cal-a"}]}"#
        )
        #expect(page.work[0].calendarId == "cal-a")
        #expect(page.work[1].calendarId == nil)
        #expect(JobGroup.closed.contains(page.work[0]))
        #expect(!JobGroup.attention.contains(page.work[0]))
        #expect(page.recurring.isEmpty)
        #expect(!page.paged)
    }

    @Test func `malformed work rows never acquire a random identity`() throws {
        let page = try decode(JobsPage.self, #"{"work":[{"title":"no id"},{"job_id":"","work_id":"work-a"}]}"#)
        #expect(page.work.map(\.id) == ["work-a"])
        #expect(page.work.map(\.id) == page.work.map(\.id))
    }

    @Test func `details keep real report attempts and progress without inventing intervals`() throws {
        let status = try decode(
            JobStatus.self,
            #"{"job_id":"work-a","runner":{"attempts":[{"attempt_id":"attempt-a","status":"failed","started_at":"2026-12-04T09:00:00Z"},{"attempt_id":"attempt-b","status":"running"}]},"progress_events":[{"at":"2026-12-04T09:01:00Z","note":"Read manifest"}]}"#
        )
        #expect(status.runner?.attempts?.count == 2)
        #expect(status.runner?.attempts?.first?.completedAt == nil)
        #expect(status.progressEvents?.first?.note == "Read manifest")
        let result = try decode(
            JobResult.self, #"{"state":"completed","summary":"Found a regression","artifacts":["unknown",{"filename":"report.md"}]}"#)
        #expect(result.summary == "Found a regression")
        #expect(result.artifacts?.count == 1)
        #expect(result.artifacts?.first?.filename == "report.md")
        let pending = try decode(JobResult.self, #"{"result_state":"not_ready","status":{"job_id":"work-a"}}"#)
        #expect(pending.resultState == "not_ready")
        #expect(pending.summary == nil)
    }

    @Test func `concurrent active occurrences retain identity separately from the latest pointer`() async throws {
        let page = try await FixtureMesh().jobs(group: .active, cursor: nil)
        let audit = try #require(page.recurring.first { $0.id == "cal-audit" })
        #expect(audit.lastOccurrenceWorkId == "job-1")
        #expect(Set(page.work.filter { $0.calendarId == audit.id }.map(\.id)) == ["job-1", "job-previous"])
    }

    @Test func `detail reads existing endpoints on the same explicit machine`() async throws {
        let api = StubProtocol.api("job-detail.test") { request in
            let body: String
            switch request.url?.path() {
            case "/jobs/cal-a/status": body = #"{"status":{"calendar_id":"cal-a","last_occurrence_work_id":"work-a"}}"#
            case "/jobs/work-a/status": body = #"{"status":{"work_id":"work-a","state":"completed"}}"#
            case "/jobs/work-a/result": body = #"{"result":{"state":"completed","summary":"Real report"}}"#
            default: return (404, Data())
            }
            return (200, Data(body.utf8))
        }.on("desk")
        let recurring = try await api.recurringJob(id: "cal-a")
        let status = try await api.jobStatus(id: #require(recurring.lastOccurrenceWorkId))
        let result = try await api.jobResult(id: #require(status.workId))
        #expect(result.summary == "Real report")
        let requests = StubProtocol.requests("job-detail.test")
        #expect(requests.map(\.httpMethod) == ["GET", "GET", "GET"])
        #expect(requests.allSatisfy { $0.value(forHTTPHeaderField: "X-Repowire-Machine") == "desk" })
        #expect(requests.map { $0.url?.path() } == ["/jobs/cal-a/status", "/jobs/work-a/status", "/jobs/work-a/result"])
        await #expect(throws: MeshError.invalidURL) { try await api.jobStatus(id: "../peers") }
        #expect(StubProtocol.requests("job-detail.test").count == 3)
    }
}
