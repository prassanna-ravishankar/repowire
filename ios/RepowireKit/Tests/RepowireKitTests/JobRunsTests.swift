import Foundation
import Testing

@testable import RepowireKit

@Suite struct JobRunsTests {
    private func decode(_ json: String) throws -> JobRunsPage {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        return try decoder.decode(JobRunsPage.self, from: Data(json.utf8))
    }

    @Test func `wire order and identities survive equal titles and unknown time`() throws {
        let page = try decode(
            #"{"work":[{"work_id":"b","title":"Audit","timestamp_basis":"created","created_at":"invalid"},{"work_id":"a","title":"Audit","timestamp_basis":"scheduled","scheduled_due_at":"2026-12-04T10:00:00.123+01:00"}],"next_cursor":"opaque+/="}"#
        )
        #expect(page.work.map(\.id) == ["b", "a"])
        #expect(page.nextCursor == "opaque+/=")
        #expect(page.work[0].recordedDate == nil)
        #expect(page.work[1].recordedDate != nil)
    }

    @Test(arguments: ["2026-02-30T00:00:00Z", "2026-01-01T24:00:00Z", "9999-12-31T23:59:59-01:00", "0000-01-01T00:00:00+01:00", "bad"])
    func `invalid times remain unknown without substituting created time`(_ time: String) throws {
        let json = """
            {"work":[{"work_id":"a","timestamp_basis":"scheduled","scheduled_due_at":"\(time)","created_at":"2026-01-01T00:00:00Z"}],"next_cursor":null}
            """
        #expect(try decode(json).work[0].recordedDate == nil)
    }

    @Test(arguments: ["0000-01-01T00:00:00Z", "9999-12-31T23:59:59Z", "2024-02-29T12:30:00.123456789Z"])
    func `valid boundary and fractional dates remain available`(_ time: String) throws {
        let page = try decode(
            "{\"work\":[{\"work_id\":\"a\",\"timestamp_basis\":\"created\",\"created_at\":\"\(time)\"}],\"next_cursor\":null}")
        #expect(page.work[0].recordedDate != nil)
    }

    @Test func `malformed pages are read failures rather than empty history`() {
        for body in [#"{"work":[]}"#, #"{"work":[{"timestamp_basis":"created"}],"next_cursor":null}"#, #"{"work":[],"next_cursor":4}"#] {
            #expect(throws: (any Error).self) { try decode(body) }
        }
    }

    @Test func `fixture older page opens the exact retained run`() async throws {
        let mesh = FixtureMesh()
        let first = try await mesh.jobRuns(calendarId: "cal-audit", cursor: nil)
        #expect(first.work.count == 12)
        let older = try await mesh.jobRuns(calendarId: "cal-audit", cursor: #require(first.nextCursor))
        #expect(older.work.count == 2)
        #expect(older.nextCursor == nil)
        let unknown = try #require(older.work.last)
        #expect(unknown.recordedDate == nil)
        let status = try await mesh.jobStatus(id: unknown.id)
        #expect(status.jobId == unknown.id)
        let result = try await mesh.jobResult(id: unknown.id)
        #expect(result.summary == unknown.job.resultSummary)
        #expect(try await mesh.jobRuns(calendarId: "cal-first", cursor: nil).work.isEmpty)
    }

    @Test func `history preserves opaque cursor and explicit machine scope`() async throws {
        let api = StubProtocol.api("job-runs.test") { _ in
            (200, Data(#"{"work":[],"next_cursor":null}"#.utf8))
        }.on("desk")
        let page = try await api.jobRuns(calendarId: "cal-a", cursor: "opaque+/= ?")
        #expect(page.work.isEmpty)
        let request = try #require(StubProtocol.requests("job-runs.test").first)
        #expect(request.url?.path() == "/jobs/cal-a/runs")
        #expect(request.httpMethod == "GET")
        #expect(request.value(forHTTPHeaderField: "X-Repowire-Machine") == "desk")
        let query = URLComponents(url: try #require(request.url), resolvingAgainstBaseURL: false)?.queryItems
        #expect(query?.first(where: { $0.name == "cursor" })?.value == "opaque+/= ?")
        #expect(query?.first(where: { $0.name == "limit" })?.value == "12")
        await #expect(throws: MeshError.invalidURL) { try await api.jobRuns(calendarId: "../peers", cursor: nil) }
        #expect(StubProtocol.requests("job-runs.test").count == 1)
    }
}
