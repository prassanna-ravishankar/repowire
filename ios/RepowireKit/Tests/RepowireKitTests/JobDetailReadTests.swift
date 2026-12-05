import Foundation
import Testing

@testable import RepowireKit

@Suite struct JobDetailReadTests {
    @Test func `cancelled history read can reopen while late completion cannot replace refreshed history`() {
        var history = JobDetailRead<[String]>()
        let collapsed = history.begin(key: "calendar-a|0")
        history.fail(CancellationError(), for: collapsed)
        #expect(!history.loading)
        #expect(history.failure == nil)
        let reopened = history.begin(key: "calendar-a|0")
        history.receive(["retained-run"], for: reopened)
        let refreshed = history.begin(key: "calendar-a|1")
        history.receive(["late-collapsed-run"], for: collapsed)
        history.receive(["late-reopened-run"], for: reopened)
        #expect(history.value == nil)
        #expect(history.loading)
        history.receive([], for: refreshed)
        #expect(history.value == [])
        #expect(!history.loading)
        #expect(history.failure == nil)
    }

    private func decode<T: Decodable>(_ type: T.Type, _ json: String) throws -> T {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        return try decoder.decode(type, from: Data(json.utf8))
    }

    @Test func `report failure preserves independently read run status and last good report`() throws {
        var status = JobDetailRead<JobStatus>()
        var report = JobDetailRead<JobResult>()
        status.receive(try decode(JobStatus.self, #"{"work_id":"work-a","state":"completed"}"#), for: status.begin(key: "work-a"))
        report.receive(
            try decode(JobResult.self, #"{"state":"completed","summary":"Actual recorded output"}"#), for: report.begin(key: "work-a"))
        report.fail(MeshError.server(status: 503, message: "temporary read failure"), for: report.begin(key: "work-a"))
        #expect(status.value?.state == "completed")
        #expect(status.failure == nil)
        #expect(report.value?.summary == "Actual recorded output")
        #expect(report.failure != nil)
    }

    @Test func `missing latest is distinct from a successful empty history response`() async throws {
        let api = StubProtocol.api("detail-read-states.test") { request in
            if request.url?.path() == "/jobs/work-retained-pointer/status" {
                return (404, Data(#"{"error":"not found"}"#.utf8))
            }
            return (200, Data(#"{"work":[],"next_cursor":null}"#.utf8))
        }
        var latest = JobDetailRead<JobStatus>()
        let request = latest.begin(key: "work-retained-pointer")
        do { latest.receive(try await api.jobStatus(id: "work-retained-pointer"), for: request) } catch { latest.fail(error, for: request) }
        var history = JobDetailRead<JobRunsPage>()
        let page = try await api.jobRuns(calendarId: "cal-a", cursor: nil)
        history.receive(page, for: history.begin(key: "cal-a"))
        #expect(latest.failure == .missing)
        #expect(latest.value == nil)
        #expect(history.failure == nil)
        #expect(history.value?.work.isEmpty == true)
    }

    @Test func `history 404 never becomes a successful empty read`() {
        var history = JobDetailRead<JobRunsPage>()
        history.fail(MeshError.server(status: 404, message: "unsupported or absent"), for: history.begin(key: "cal-a"))
        #expect(history.failure == .missing)
        #expect(history.value == nil)
        #expect(!history.loading)
    }

    @Test func `report not ready replaces an older report without inventing a read error`() throws {
        var report = JobDetailRead<JobResult>()
        report.receive(try decode(JobResult.self, #"{"state":"completed","summary":"Earlier report"}"#), for: report.begin(key: "work-a"))
        report.receive(
            try decode(JobResult.self, #"{"result_state":"not_ready","status":{"work_id":"work-a","state":"running"}}"#),
            for: report.begin(key: "work-a"))
        #expect(report.failure == nil)
        #expect(report.value?.resultState == "not_ready")
        #expect(report.value?.summary == nil)
    }

    @Test func `a changed latest identity rejects late prior success or failure`() throws {
        var latest = JobDetailRead<JobStatus>()
        let old = latest.begin(key: "work-old")
        let current = latest.begin(key: "work-new")
        latest.receive(try decode(JobStatus.self, #"{"work_id":"work-new","state":"running"}"#), for: current)
        latest.fail(MeshError.server(status: 404, message: "old run removed"), for: old)
        latest.receive(try decode(JobStatus.self, #"{"work_id":"work-old","state":"failed"}"#), for: old)
        #expect(latest.value?.workId == "work-new")
        #expect(latest.failure == nil)
        #expect(!latest.loading)
    }

    @Test func `refresh supersedes an older read of the same identity and clear invalidates all requests`() throws {
        var latest = JobDetailRead<JobStatus>()
        let old = latest.begin(key: "work-a")
        let refreshed = latest.begin(key: "work-a")
        latest.fail(MeshError.server(status: 404, message: "old read"), for: old)
        #expect(latest.loading)
        latest.receive(try decode(JobStatus.self, #"{"work_id":"work-a","state":"completed"}"#), for: refreshed)
        latest.clear()
        latest.receive(try decode(JobStatus.self, #"{"work_id":"work-a","state":"running"}"#), for: refreshed)
        #expect(latest.value == nil)
        #expect(latest.key == nil)
        #expect(latest.failure == nil)
        #expect(!latest.loading)
    }

    @Test func `machine offline is unavailable rather than a deleted run and cancellation is quiet`() throws {
        var latest = JobDetailRead<JobStatus>()
        latest.receive(try decode(JobStatus.self, #"{"work_id":"work-a","state":"running"}"#), for: latest.begin(key: "work-a"))
        latest.fail(MeshError.machineOffline("studio"), for: latest.begin(key: "work-a"))
        #expect(latest.failure != .missing)
        #expect(latest.value?.state == "running")
        latest.fail(CancellationError(), for: latest.begin(key: "work-a"))
        #expect(latest.failure == nil)
        #expect(latest.value?.state == "running")
        #expect(!latest.loading)
    }
    @Test func `template refresh invalidates an older status task even before the new latest pointer is known`() throws {
        var latest = JobDetailRead<JobStatus>()
        let completed = try decode(JobStatus.self, #"{"work_id":"work-a","state":"completed"}"#)
        latest.receive(completed, for: latest.begin(key: "work-a"))
        let inFlight = latest.begin(key: "work-a")
        latest.cancelRead()
        latest.fail(MeshError.server(status: 404, message: "late old read"), for: inFlight)
        #expect(latest.value?.state == "completed")
        #expect(latest.failure == nil)
        #expect(!latest.loading)
    }

    @Test func `report retry succeeds while the independent template read remains unavailable`() async throws {
        let api = StubProtocol.api("independent-report-retry.test") { request in
            if request.url?.path() == "/jobs/work-a/result" {
                return (200, Data(#"{"result":{"state":"completed","summary":"Recorded report recovered"}}"#.utf8))
            }
            return (503, Data(#"{"error":"template unavailable"}"#.utf8))
        }
        var template = JobDetailRead<RecurringJob>()
        let templateRequest = template.begin(key: "cal-a")
        do { template.receive(try await api.recurringJob(id: "cal-a"), for: templateRequest) } catch {
            template.fail(error, for: templateRequest)
        }
        var report = JobDetailRead<JobResult>()
        report.fail(MeshError.server(status: 503, message: "report unavailable"), for: report.begin(key: "work-a"))
        let retry = report.begin(key: "work-a")
        report.receive(try await api.jobResult(id: "work-a"), for: retry)
        #expect(template.failure != nil)
        #expect(report.failure == nil)
        #expect(report.value?.summary == "Recorded report recovered")
    }

    @Test func `native detail fixtures preserve canonical latest and retained-history truth`() async throws {
        let completed = FixtureMesh(jobDetailFixture: .report)
        let template = try await completed.recurringJob(id: "cal-audit")
        let page = try await completed.jobRuns(calendarId: "cal-audit", cursor: nil)
        #expect(template.lastOccurrenceWorkId == page.work.first?.id)
        let report = try await completed.jobResult(id: #require(template.lastOccurrenceWorkId))
        #expect(report.summary?.hasSuffix("Final fixture paragraph: all recorded detail remains available.") == true)
        let missing = FixtureMesh(jobDetailFixture: .latestMissing)
        #expect(try await missing.jobRuns(calendarId: "cal-audit", cursor: nil).work.isEmpty)
        #expect(try await missing.jobs(group: .active, cursor: nil).work.allSatisfy { $0.calendarId != "cal-audit" })
        await #expect(throws: MeshError.self) { try await missing.jobStatus(id: "removed-fixture-work") }
        let defaults = try await FixtureMesh().recurringJob(id: "cal-audit")
        #expect(defaults.lastOccurrenceWorkId == "job-1")
    }

    @Test func `native report retry fixture rejects unrelated rereads but permits result-only recovery`() async throws {
        let service = FixtureMesh(jobDetailFixture: .reportRetry)
        _ = try await service.recurringJob(id: "cal-audit")
        _ = try await service.jobStatus(id: "history-audit-0")
        await #expect(throws: MeshError.self) { try await service.jobResult(id: "history-audit-0") }
        await #expect(throws: MeshError.self) { try await service.recurringJob(id: "cal-audit") }
        await #expect(throws: MeshError.self) { try await service.jobStatus(id: "history-audit-0") }
        let recovered = try await service.jobResult(id: "history-audit-0")
        #expect(recovered.state == "completed")
        #expect(recovered.summary?.hasSuffix("Result-only retry recovered.") == true)
        let historyUnavailable = FixtureMesh(jobDetailFixture: .historyMissing)
        await #expect(throws: MeshError.self) { try await historyUnavailable.jobRuns(calendarId: "cal-audit", cursor: nil) }
        #expect(try await historyUnavailable.jobResult(id: "job-1").resultState == "not_ready")
    }

}
