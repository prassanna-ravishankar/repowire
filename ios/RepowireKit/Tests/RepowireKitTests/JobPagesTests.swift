import Foundation
import Testing

@testable import RepowireKit

@Suite struct JobPagesTests {
    private func calendar(_ id: String, _ state: String, _ updated: String? = nil) -> RecurringJob {
        RecurringJob(calendarId: id, title: "Same friendly title", state: state, updatedAt: updated)
    }
    private func page(_ calendars: [RecurringJob], cursor: String? = nil, work: [Job] = []) -> JobsPage {
        JobsPage(work: work, recurring: calendars, nextCursor: cursor, paged: true)
    }

    @Test func `a schedules-only later page is retained and does not consume another group's cursor`() throws {
        var pages = JobPages()
        let refresh = pages.beginRefresh()
        pages.receive(
            [
                .active: page([calendar("cal-a", "active")], cursor: "active-next"),
                .closed: page([calendar("cal-old", "cancelled")], cursor: "closed-next"),
            ], for: refresh)
        let active = try #require(pages.next(.active))
        let applied1 = pages.append(page([calendar("cal-b", "paused")]), for: active)
        #expect(applied1)
        #expect(Set(pages.calendars.scheduled.map(\.id)) == ["cal-a", "cal-b"])
        #expect(pages.next(.active) == nil)
        #expect(pages.next(.closed)?.cursor == "closed-next")
        #expect(pages.calendars.cancelled.map(\.id) == ["cal-old"])
    }

    @Test func `refresh racing an older load more cannot append stale calendars or consume a fresh cursor`() throws {
        var pages = JobPages()
        let first = pages.beginRefresh()
        pages.receive([.active: page([calendar("cal-a", "active")], cursor: "old-next")], for: first)
        let oldPage = try #require(pages.next(.active))
        let fresh = pages.beginRefresh()
        pages.receive([.active: page([calendar("cal-new", "active")], cursor: "fresh-next")], for: fresh)
        let applied2 = pages.append(page([calendar("cal-stale", "active")]), for: oldPage)
        #expect(!applied2)
        #expect(pages.calendars.rows.map(\.id) == ["cal-new"])
        #expect(pages.next(.active)?.cursor == "fresh-next")
        let applied3 = pages.receive([.active: page([])], for: first)
        #expect(!applied3)
    }

    @Test func `source replacement invalidates old requests even before another refresh`() throws {
        var pages = JobPages()
        let first = pages.beginRefresh()
        pages.receive([.active: page([], cursor: "next")], for: first)
        let old = try #require(pages.next(.active))
        pages = JobPages()
        let applied4 = pages.append(page([calendar("cal-wrong-machine", "active")]), for: old)
        #expect(!applied4)
        let applied5 = pages.receive([.active: page([calendar("cal-wrong-machine", "active")])], for: first)
        #expect(!applied5)
    }

    @Test func `active work with cancelled missing or unrelated parents remains visible`() {
        var calendars = CalendarPages()
        calendars.replace([.active: [calendar("cal-live", "active")], .closed: [calendar("cal-old", "cancelled")]])
        let runs = [
            Job(workId: "run-live", state: "running", sourceKind: "calendar", sourceId: "cal-live"),
            Job(workId: "run-old", state: "running", sourceKind: "calendar", sourceId: "cal-old"),
            Job(workId: "run-orphan", state: "queued", sourceKind: "calendar", sourceId: "cal-missing"),
            Job(workId: "run-unrelated", state: "running", sourceKind: "ask", sourceId: "cal-live"),
        ]
        #expect(calendars.otherActiveWork(runs).compactMap(\.workId) == ["run-old", "run-orphan", "run-unrelated"])
        #expect(calendars.rows.count == 2, "Identical titles never combine different calendars")
    }

    @Test func `a stale cross-group cancelled parent cannot override a newer active record`() {
        var calendars = CalendarPages()
        calendars.replace([
            .active: [calendar("cal-a", "active", "2026-12-05T09:00:00Z")],
            .closed: [calendar("cal-a", "cancelled", "2026-12-04T09:00:00Z")],
        ])
        #expect(calendars.rows.first?.state == "active")
        #expect(calendars.conflicts.isEmpty)
        #expect(calendars.cancelled.isEmpty)
    }

    @Test func `unknown or tied contradictory parent timestamps stay visible as uncertain`() {
        var calendars = CalendarPages()
        calendars.replace([.active: [calendar("cal-a", "active")], .closed: [calendar("cal-a", "cancelled")]])
        #expect(calendars.conflicts == ["cal-a"])
        #expect(calendars.scheduled.map(\.id) == ["cal-a"])
        #expect(calendars.cancelled.isEmpty)
    }

    @Test func `one page's repeated work IDs and concurrent repeated cursor completion do not duplicate runs`() throws {
        var pages = JobPages()
        let refresh = pages.beginRefresh()
        pages.receive([.active: page([], cursor: "next", work: [Job(workId: "run-a", state: "running")])], for: refresh)
        let next = try #require(pages.next(.active))
        let result = page([], work: [Job(workId: "run-a"), Job(workId: "run-b"), Job(workId: "run-b")])
        let applied6 = pages.append(result, for: next)
        #expect(applied6)
        let applied7 = pages.append(result, for: next)
        #expect(!applied7)
        #expect(pages.work[.active]?.compactMap(\.workId) == ["run-a", "run-b"])
    }
    @Test func `existing wire execution policies remain optional advanced facts`() throws {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        let status = try decoder.decode(
            JobStatus.self,
            from: Data(
                #"{"work_id":"work-a","execution":{"process_scope":"per_fire","continuity":"resume","target":{"assigned_peer_id":"peer-a","backend":"codex","path":"/fixture"}}}"#
                    .utf8))
        #expect(status.execution?.processScope == "per_fire")
        #expect(status.execution?.continuity == "resume")
        #expect(status.execution?.target?.assignedPeerId == "peer-a")
        let old = try decoder.decode(
            JobStatus.self, from: Data(#"{"work_id":"work-a","execution":{"prompt":{"body":"Keep this actual prompt"}}}"#.utf8))
        #expect(old.execution?.target == nil)
        #expect(old.execution?.continuity == nil)
    }

    @Test func `Agents fixtures provide a schedules-only later page and preserve current work under cancelled parents`() async throws {
        let service = FixtureMesh(agentsHomeFixture: .pages)
        let first = try await service.jobs(group: .active, cursor: nil)
        let closed = try await service.jobs(group: .closed, cursor: nil)
        let later = try await service.jobs(group: .active, cursor: #require(first.nextCursor))
        #expect(later.work.isEmpty)
        #expect(later.recurring.map(\.id) == ["cal-later"])
        var pages = JobPages()
        let request = pages.beginRefresh()
        pages.receive([.active: first, .closed: closed], for: request)
        #expect(pages.calendars.otherActiveWork(first.work).contains { $0.id == "cancelled-parent-active" })
        #expect(pages.calendars.cancelled.map(\.id) == ["cal-cancelled"])
        let unavailable = FixtureMesh(agentsHomeFixture: .jobsUnavailable)
        await #expect(throws: MeshError.self) { try await unavailable.jobs(group: .active, cursor: nil) }
        #expect(try await unavailable.everyPeer()?.peers.isEmpty == false)
    }

    @Test func `History keeps distinct failed runs and chooses the newer exact-ID record in real time order`() {
        var pages = JobPages()
        let refresh = pages.beginRefresh()
        pages.receive(
            [
                .attention: page(
                    [],
                    work: [
                        Job(workId: "same-run", title: "Same title", state: "failed", updatedAt: "2026-12-05T09:00:00Z"),
                        Job(workId: "other-run", title: "Same title", state: "failed", updatedAt: "2026-12-05T12:00:00+01:00"),
                    ]),
                .closed: page(
                    [],
                    work: [
                        Job(workId: "same-run", title: "Same title", state: "completed", updatedAt: "2026-12-05T10:30:00Z"),
                        Job(workId: "unknown-time", state: "expired"),
                    ]),
            ], for: refresh)
        #expect(pages.pastRuns.map(\.id) == ["other-run", "same-run", "unknown-time"])
        #expect(pages.pastRuns.first { $0.id == "same-run" }?.state == "completed")
    }

}
