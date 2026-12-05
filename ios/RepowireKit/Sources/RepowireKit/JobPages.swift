import Foundation

/// The home machine's independent job-group cursors and calendar pages.
/// Refresh and source replacement invalidate older page requests atomically.
public struct JobPages: Sendable {
    public struct PageRequest: Sendable {
        fileprivate let generation: UUID
        public let group: JobGroup
        public let cursor: String
    }

    public private(set) var work: [JobGroup: [Job]] = [:]
    public private(set) var calendars = CalendarPages()
    private var cursors: [JobGroup: String] = [:]
    private var generation = UUID()

    public init() {}

    /// One retained terminal record per exact work ID, across the daemon's
    /// recent-failure and closed pages. Unknown timestamps sort last.
    public var pastRuns: [Job] {
        var records: [String: Job] = [:]
        for group in [JobGroup.attention, .closed] {
            for row in work[group] ?? [] {
                if let previous = records[row.id] {
                    let oldDate = previous.updatedAt.flatMap(MeshEvent.parseDate)
                    let newDate = row.updatedAt.flatMap(MeshEvent.parseDate)
                    if let newDate, newDate > (oldDate ?? .distantPast) { records[row.id] = row }
                } else {
                    records[row.id] = row
                }
            }
        }
        return records.values.sorted {
            let first = $0.updatedAt.flatMap(MeshEvent.parseDate)
            let second = $1.updatedAt.flatMap(MeshEvent.parseDate)
            if first != second { return (first ?? .distantPast) > (second ?? .distantPast) }
            return $0.id > $1.id
        }
    }

    public mutating func beginRefresh() -> UUID {
        generation = UUID()
        return generation
    }

    public func isCurrent(_ request: UUID) -> Bool { generation == request }

    @discardableResult
    public mutating func receive(_ pages: [JobGroup: JobsPage], for request: UUID) -> Bool {
        guard isCurrent(request) else { return false }
        work = pages.mapValues(\.work)
        calendars.replace(pages.mapValues(\.recurring))
        cursors = pages.compactMapValues(\.nextCursor)
        return true
    }

    public func next(_ group: JobGroup) -> PageRequest? {
        cursors[group].map { PageRequest(generation: generation, group: group, cursor: $0) }
    }

    @discardableResult
    public mutating func append(_ page: JobsPage, for request: PageRequest) -> Bool {
        guard request.generation == generation, cursors[request.group] == request.cursor else { return false }
        var seen = Set((work[request.group] ?? []).map(\.id))
        work[request.group, default: []] += page.work.filter { seen.insert($0.id).inserted }
        calendars.append(page.recurring, to: request.group)
        cursors[request.group] = page.nextCursor
        return true
    }
}
