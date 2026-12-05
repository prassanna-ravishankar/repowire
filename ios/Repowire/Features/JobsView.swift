import RepowireKit
import SwiftUI

/// Home-machine work inside Agents; sessions remain distinct from schedules.
struct AgentWorkSections: View {
    @Environment(AppModel.self) private var model
    let query: String
    @AppStorage("agents.scheduleSort") private var sortRaw = RecurringJobSort.name.rawValue

    private var scheduled: [RecurringJob] {
        (RecurringJobSort(rawValue: sortRaw) ?? .name).sorted(
            model.scheduledJobs.filter { query.isEmpty || ($0.title ?? "").localizedCaseInsensitiveContains(query) })
    }

    var body: some View {
        if let error = model.jobsError {
            Section {
                Label("Couldn’t refresh scheduled work", systemImage: "exclamationmark.triangle")
                Text(error).font(.subheadline).foregroundStyle(Theme.Palette.muted)
                if let read = model.jobsReadAt { Text("Last read \(read.formatted(.relative(presentation: .numeric)))").font(.caption) }
                Button("Try again") { Task { await model.reloadJobs() } }.disabled(model.jobsLoading)
            }
        }
        Section {
            ForEach(scheduled) { job in RecurringJobRow(job: job) }
            if model.hasMoreJobs(.active) {
                JobsMoreButton(group: .active, title: "Load more schedules and work")
            } else if scheduled.isEmpty, model.jobsReadAt != nil, model.jobsError == nil {
                Text(query.isEmpty ? "No active schedules." : "No matching schedules in this list.").foregroundStyle(Theme.Palette.muted)
            }
            if model.jobsReadAt == nil, model.jobsError == nil { ProgressView("Reading scheduled work") }
        } header: {
            HStack {
                Text("Scheduled · Home machine")
                Spacer()
                Menu {
                    Picker("Sort schedules", selection: $sortRaw) {
                        Text("Name").tag(RecurringJobSort.name.rawValue)
                        Text("Latest run created").tag(RecurringJobSort.latestRunCreated.rawValue)
                    }
                } label: {
                    Label("Sort", systemImage: "arrow.up.arrow.down")
                }
                .accessibilityLabel("Sort schedules")
                .accessibilityValue(sortRaw == RecurringJobSort.latestRunCreated.rawValue ? "Latest run created" : "Name")
            }
        }
        let other = model.otherActiveWork.filter { query.isEmpty || ($0.title ?? "").localizedCaseInsensitiveContains(query) }
        if !other.isEmpty {
            Section("Other work in progress · Home machine") {
                ForEach(other) { job in
                    NavigationLink {
                        JobRunDetail(id: job.id, title: job.title ?? "Run")
                    } label: {
                        JobRow(job: job)
                    }
                    .listRowBackground(Theme.Palette.surface)
                    .accessibilityIdentifier("jobs.active.\(job.id)")
                }
            }
        }
    }
}

struct RecurringJobRow: View {
    @Environment(AppModel.self) private var model
    let job: RecurringJob
    private var uncertain: Bool { model.uncertainSchedules.contains(job.id) }

    var body: some View {
        NavigationLink {
            RecurringJobDetail(job: job)
        } label: {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                Text(job.title ?? "Scheduled work").font(.body.weight(.medium))
                let current = (model.jobGroups[.active] ?? []).filter { $0.calendarId == job.id }
                let currentStates = Set(current.compactMap(\.state))
                ForEach(currentStates.sorted(), id: \.self) { rawState in
                    let status = JobState(rawState)
                    Label("Current: \(status.label)", systemImage: status.symbol)
                        .font(.subheadline.weight(.medium)).foregroundStyle(status.tint)
                }
                Text(uncertain ? "Schedule state needs refresh" : state)
                    .font(.caption).foregroundStyle(Theme.Palette.muted)
                if !uncertain, job.state == "active", let date = job.nextDueAt.flatMap(jobDate) {
                    Text("Next \(date.formatted(.dateTime.month().day().hour().minute()))")
                        .font(.caption).foregroundStyle(Theme.Palette.muted)
                }
                let matches = model.jobs.filter { $0.id == job.lastOccurrenceWorkId && $0.calendarId == job.id }
                if let last = matches.first, Set(matches.compactMap(\.state)).count == 1,
                    !current.contains(where: { $0.id == last.id })
                {
                    let status = JobState(last.state)
                    Label("Last run: \(status.label)", systemImage: status.symbol)
                        .font(.caption).foregroundStyle(status.tint)
                }
            }
            .padding(.vertical, Theme.Space.xxs)
        }
        .listRowBackground(Theme.Palette.surface)
        .accessibilityIdentifier("jobs.recurring.\(job.id)")
    }

    private var state: String {
        switch job.state {
        case "active": "Schedule active"
        case "paused": "Schedule paused"
        case "cancelled": "Schedule cancelled"
        default: "Schedule status unavailable"
        }
    }
}

struct AgentsHistoryView: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        List {
            Section("Cancelled schedules · Home machine") {
                ForEach(model.cancelledJobs.sorted { ($0.title ?? $0.id) < ($1.title ?? $1.id) }) { job in RecurringJobRow(job: job) }
                if model.hasMoreJobs(.closed) { JobsMoreButton(group: .closed, title: "Load more history") }
                if model.cancelledJobs.isEmpty, !model.hasMoreJobs(.closed), model.jobsReadAt != nil, model.jobsError == nil {
                    Text("No cancelled schedules recorded.").foregroundStyle(Theme.Palette.muted)
                }
            }
            Section {
                NavigationLink("Past runs") { PastRunsView() }.accessibilityIdentifier("jobs.past")
                NavigationLink("Offline agents") { OfflineAgentsView() }.accessibilityIdentifier("agents.offline")
            }
            if let error = model.jobsError {
                Text(error).foregroundStyle(Theme.Palette.muted)
                Button("Retry history") { Task { await model.reloadJobs() } }
            }
        }
        .listStyle(.insetGrouped).pageBackground().navigationTitle("History")
        .refreshable { await model.refresh() }
    }
}

private struct OfflineAgentsView: View {
    @Environment(AppModel.self) private var model
    var body: some View {
        List {
            ForEach(model.listedPeers.filter { $0.status == .offline }) { peer in
                NavigationLink(value: ConversationLink(peerId: peer.peerId)) { PeerRow(peer: peer) }
                    .listRowBackground(Theme.Palette.surface)
                    .accessibilityIdentifier("peer.\(peer.name)")
            }
        }
        .listStyle(.insetGrouped).pageBackground().navigationTitle("Offline agents")
    }
}

private struct JobsMoreButton: View {
    @Environment(AppModel.self) private var model
    let group: JobGroup
    var title = "Show more"
    @State private var loading = false

    var body: some View {
        Button(loading ? "Loading" : title) {
            loading = true
            Task {
                await model.loadMoreJobs(group)
                loading = false
            }
        }
        .disabled(loading)
        .listRowBackground(Theme.Palette.surface)
        .accessibilityIdentifier("jobs.more.\(group.rawValue)")
    }
}

private struct PastRunsView: View {
    @Environment(AppModel.self) private var model
    private var runs: [Job] { model.pastRuns }
    var body: some View {
        List {
            ForEach(runs) { job in
                NavigationLink {
                    JobRunDetail(id: job.id, title: job.title ?? "Run")
                } label: {
                    JobRow(job: job)
                }
                .listRowBackground(Theme.Palette.surface)
                .accessibilityIdentifier("jobs.run.\(job.id)")
            }
            if model.hasMoreJobs(.attention) { JobsMoreButton(group: .attention, title: "Load more failed runs") }
            if model.hasMoreJobs(.closed) { JobsMoreButton(group: .closed, title: "Load more past runs") }
            if let error = model.jobsError { Text(error).foregroundStyle(Theme.Palette.danger) }
            if model.jobsReadAt != nil, model.jobsError == nil, runs.isEmpty, !model.hasMoreJobs(.attention), !model.hasMoreJobs(.closed) {
                Text("No past runs recorded.").foregroundStyle(Theme.Palette.muted)
            }
        }
        .listStyle(.insetGrouped).pageBackground()
        .navigationTitle("Past runs")
        .overlay { if model.jobsReadAt == nil, model.jobsError == nil { ProgressView("Reading past runs") } }
        .refreshable { await model.reloadJobs() }
    }
}

/// A job's state in words and a symbol, never color alone.
struct JobState {
    let label: String
    let symbol: String
    let tint: Color

    init(_ raw: String?) {
        switch raw {
        case "running": (label, symbol, tint) = ("Running", "play.circle.fill", Theme.Palette.accent)
        case "queued", "pending", "scheduled": (label, symbol, tint) = ("Waiting to start", "clock", Theme.Palette.muted)
        case "dispatching": (label, symbol, tint) = ("Starting", "arrow.up.forward.circle", Theme.Palette.accent)
        case "delivered": (label, symbol, tint) = ("Waiting for the agent", "clock", Theme.Palette.muted)
        case "awaiting_input": (label, symbol, tint) = ("Waiting for input", "questionmark.circle", Theme.Palette.warning)
        case "blocked": (label, symbol, tint) = ("Blocked", "exclamationmark.circle", Theme.Palette.warning)
        case "paused": (label, symbol, tint) = ("Paused", "pause.circle", Theme.Palette.warning)
        case "completed": (label, symbol, tint) = ("Completed", "checkmark.circle.fill", Theme.Palette.success)
        case "failed": (label, symbol, tint) = ("Failed", "xmark.octagon.fill", Theme.Palette.danger)
        case "cancelled": (label, symbol, tint) = ("Cancelled", "slash.circle", Theme.Palette.muted)
        case "expired": (label, symbol, tint) = ("Expired", "hourglass", Theme.Palette.muted)
        case "unavailable": (label, symbol, tint) = ("Runner unavailable", "exclamationmark.triangle", Theme.Palette.warning)
        default: (label, symbol, tint) = ("Status unavailable", "circle.dashed", Theme.Palette.muted)
        }
    }
}

struct JobRow: View {
    @Environment(AppModel.self) private var model
    let job: Job

    var body: some View {
        let state = JobState(job.state)
        HStack(alignment: .top, spacing: Theme.Space.m) {
            Image(systemName: state.symbol).foregroundStyle(state.tint).accessibilityHidden(true)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(job.title ?? "Untitled work").font(.body.weight(.medium)).lineLimit(2)
                if let summary = job.resultSummary {
                    Text(markdown: summary).font(.subheadline).foregroundStyle(Theme.Palette.muted).lineLimit(2)
                }
                Text(
                    [state.label, job.updated.map { $0.formatted(.relative(presentation: .numeric, unitsStyle: .abbreviated)) }]
                        .compactMap { $0 }.joined(separator: " · ")
                )
                .font(.caption).foregroundStyle(Theme.Palette.muted)
            }
        }
        .padding(.vertical, Theme.Space.xxs)
        .accessibilityElement(children: .combine)
    }
}

func jobDate(_ value: String) -> Date? { MeshEvent(id: "", type: "", timestamp: value).date }

extension Job {
    var updated: Date? { updatedAt.flatMap(jobDate) }
}
