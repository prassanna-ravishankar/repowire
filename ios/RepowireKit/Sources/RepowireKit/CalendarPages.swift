import Foundation

/// Calendar records from one owning machine's independent job-group pages.
/// IDs, not titles or assigned workers, define recurring responsibilities.
public struct CalendarPages: Sendable {
    private var groups: [JobGroup: [String: RecurringJob]] = [:]
    private var groupConflicts: [JobGroup: Set<String>] = [:]

    public init() {}

    public mutating func replace(_ pages: [JobGroup: [RecurringJob]]) {
        groups = [:]
        groupConflicts = [:]
        for group in JobGroup.allCases { append(pages[group] ?? [], to: group) }
    }

    public mutating func append(_ rows: [RecurringJob], to group: JobGroup) {
        for row in rows {
            if let previous = groups[group]?[row.id] {
                let merged = Self.merge(previous, row)
                groups[group, default: [:]][row.id] = merged.row
                if merged.conflict { groupConflicts[group, default: []].insert(row.id) }
            } else {
                groups[group, default: [:]][row.id] = row
            }
        }
    }

    public var rows: [RecurringJob] { snapshot.rows }
    public var conflicts: Set<String> { snapshot.conflicts }

    private var snapshot: (rows: [RecurringJob], conflicts: Set<String>) {
        var merged: [String: RecurringJob] = [:]
        var conflicts = Set(groupConflicts.values.flatMap { $0 })
        for group in JobGroup.allCases {
            for row in (groups[group] ?? [:]).values.sorted(by: { $0.id < $1.id }) {
                if let previous = merged[row.id] {
                    let next = Self.merge(previous, row)
                    merged[row.id] = next.row
                    if next.conflict { conflicts.insert(row.id) }
                } else {
                    merged[row.id] = row
                }
            }
        }
        return (merged.values.sorted { $0.id < $1.id }, conflicts)
    }

    private static func merge(_ first: RecurringJob, _ second: RecurringJob) -> (row: RecurringJob, conflict: Bool) {
        let firstDate = first.updatedAt.flatMap(MeshEvent.parseDate)
        let secondDate = second.updatedAt.flatMap(MeshEvent.parseDate)
        if let firstDate, let secondDate, firstDate != secondDate {
            return (firstDate > secondDate ? first : second, false)
        }
        // Equal/unknown timestamps cannot order contradictory states. Keep the
        // underlying record deterministic, and expose uncertainty to the view.
        return (first, first.state != second.state)
    }

    public var scheduled: [RecurringJob] {
        let uncertain = conflicts
        return rows.filter { $0.state != "cancelled" || uncertain.contains($0.id) }
    }

    public var cancelled: [RecurringJob] {
        let uncertain = conflicts
        return rows.filter { $0.state == "cancelled" && !uncertain.contains($0.id) }
    }

    public func otherActiveWork(_ work: [Job]) -> [Job] {
        let visibleParents = Set(scheduled.map(\.id))
        return work.filter { job in
            guard let parent = job.calendarId else { return true }
            // A cancelled or unreadable parent never hides current work.
            return !visibleParents.contains(parent)
        }
    }
}
