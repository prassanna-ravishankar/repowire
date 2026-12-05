import Foundation
import Testing

@testable import RepowireKit

@Suite struct JobPresentationTests {
    private func decode<T: Decodable>(_ type: T.Type, _ text: String) throws -> T {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        return try decoder.decode(type, from: Data(text.utf8))
    }

    @Test func `existing calendar wire timestamp decodes and old daemon absence stays unknown`() throws {
        let recent = try decode(
            RecurringJob.self,
            #"{"calendar_id":"cal-a","last_occurrence_work_id":"work-a","last_materialized_at":"2026-12-05T11:00:00Z"}"#)
        let older = try decode(RecurringJob.self, #"{"calendar_id":"cal-old","updated_at":"2026-12-06T11:00:00Z"}"#)
        #expect(recent.lastMaterializedAt == "2026-12-05T11:00:00Z")
        #expect(older.lastMaterializedAt == nil)
        #expect(RecurringJobSort.latestRunCreated.sorted([older, recent]).map(\.id) == ["cal-a", "cal-old"])
    }

    @Test func `latest run creation uses absolute time with stable identity ties and unknown last`() throws {
        let jobs = try decode(
            [RecurringJob].self,
            #"[{"calendar_id":"z","last_occurrence_work_id":"wz","last_materialized_at":"2026-12-05T10:00:00Z"},{"calendar_id":"a","last_occurrence_work_id":"wa","last_materialized_at":"2026-12-05T12:00:00+02:00"},{"calendar_id":"new","last_occurrence_work_id":"wn","last_materialized_at":"2026-12-05T11:00:00Z"},{"calendar_id":"invalid","last_occurrence_work_id":"wi","last_materialized_at":"bad","updated_at":"2027-01-01T00:00:00Z"},{"calendar_id":"unpaired","last_materialized_at":"2028-01-01T00:00:00Z"}]"#
        )
        #expect(RecurringJobSort.latestRunCreated.sorted(jobs).map(\.id) == ["new", "a", "z", "invalid", "unpaired"])
    }

    @Test func `linked missing-state work remains visible and unrelated same-title work does not join`() throws {
        let calendar = RecurringJob(calendarId: "cal-a", title: "Same title")
        let work = try decode(
            [Job].self,
            #"[{"work_id":"unknown","title":"Same title","source_kind":"calendar","source_id":"cal-a"},{"work_id":"running","state":"running","source_kind":"calendar","source_id":"cal-a"},{"work_id":"other","state":"failed","title":"Same title","source_kind":"calendar","source_id":"cal-b"}]"#
        )
        #expect(calendar.loadedRunStates(in: work) == ["running", nil])
    }

    @Test func `name sort remains stable when unrelated calendars have the same friendly title`() {
        let jobs = [RecurringJob(calendarId: "z", title: "Same"), RecurringJob(calendarId: "a", title: "Same")]
        #expect(RecurringJobSort.name.sorted(jobs).map(\.id) == ["a", "z"])
    }

    @Test func `only the same canonical run executor suppresses an attempt reference`() throws {
        let status = try decode(
            JobStatus.self,
            #"{"work_id":"work-a","assigned_peer_id":"peer-a","runner":{"attempts":[{"attempt_id":"1","assigned_peer_id":"peer-a"},{"attempt_id":"2","assigned_peer_id":"peer-b"},{"attempt_id":"3","assigned_peer_id":"peer-b"},{"attempt_id":"4"}]}}"#
        )
        #expect(status.executorForAttempt(at: 0) == .sharedWithRun)
        #expect(status.executorForAttempt(at: 1) == .recordedPeerId("peer-b"))
        #expect(status.executorForAttempt(at: 2) == .recordedPeerId("peer-b"))
        #expect(status.executorForAttempt(at: 3) == .unknown)
        let unknownRun = try decode(
            JobStatus.self, #"{"work_id":"other","runner":{"attempts":[{"assigned_peer_id":"peer-a"}]}}"#)
        #expect(unknownRun.executorForAttempt(at: 0) == .recordedPeerId("peer-a"))
    }
}
