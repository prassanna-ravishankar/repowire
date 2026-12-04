import RepowireKit
import SwiftUI

/// Home's durable responsibilities and work records. Runs retain their own IDs.
struct JobsView: View {
    @Environment(AppModel.self) private var model

    private var recurring: [RecurringJob] {
        model.recurringJobs.sorted {
            if ($0.state == "cancelled") != ($1.state == "cancelled") { return $0.state != "cancelled" }
            return ($0.title ?? $0.id).localizedStandardCompare($1.title ?? $1.id) == .orderedAscending
        }
    }

    private var active: [Job] {
        let templates = Set(recurring.map(\.id))
        return (model.jobGroups[.active] ?? []).filter { job in
            // An occurrence whose template is unavailable remains visible.
            guard let parent = job.calendarId else { return true }
            return !templates.contains(parent)
        }
    }

    var body: some View {
        List {
            Section {
                Text("Recurring responsibilities and delegated work on your home machine.")
                    .font(.subheadline)
                    .foregroundStyle(Theme.Palette.muted)
            }
            if let error = model.jobsError {
                Section {
                    Label("Couldn’t refresh jobs", systemImage: "exclamationmark.triangle")
                    Text(error).font(.subheadline).foregroundStyle(Theme.Palette.muted)
                    if let read = model.jobsReadAt { Text("Last read \(read.formatted(.relative(presentation: .numeric)))").font(.caption) }
                    Button("Try again") { Task { await model.reloadJobs() } }.disabled(model.jobsLoading)
                }
            }
            if !(model.jobGroups[.attention] ?? []).isEmpty {
                Section("Needs a look") {
                    ForEach(model.jobGroups[.attention] ?? []) { job in workRow(job) }
                    more(.attention)
                }
            }
            if !recurring.isEmpty {
                Section("Recurring") {
                    ForEach(recurring) { job in
                        NavigationLink {
                            RecurringJobDetail(job: job)
                        } label: {
                            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                                Text(job.title ?? "Recurring job").font(.body.weight(.medium))
                                Text(
                                    job.state == "cancelled"
                                        ? "Schedule cancelled" : job.state == "paused" ? "Schedule paused" : "Schedule active"
                                )
                                .font(.subheadline).foregroundStyle(Theme.Palette.muted)
                                if job.state == "active", let date = job.nextDueAt.flatMap(jobDate) {
                                    Text("Next \(date.formatted(.dateTime.month().day().hour().minute()))")
                                        .font(.caption).foregroundStyle(Theme.Palette.muted)
                                }
                                if let last = model.jobs.first(where: { $0.id == job.lastOccurrenceWorkId }) {
                                    Text("Latest recorded run: \(JobState(last.state).label)")
                                        .font(.caption).foregroundStyle(Theme.Palette.muted)
                                } else {
                                    Text(job.lastOccurrenceWorkId == nil ? "No run recorded yet" : "Open for the latest recorded run")
                                        .font(.caption).foregroundStyle(Theme.Palette.muted)
                                }
                            }
                            .padding(.vertical, Theme.Space.xxs)
                        }
                        .listRowBackground(Theme.Palette.surface)
                        .accessibilityIdentifier("jobs.recurring.\(job.id)")
                    }
                }
            }
            if !active.isEmpty || model.hasMoreJobs(.active) {
                Section("Other active work") {
                    ForEach(active) { job in workRow(job) }
                    more(.active)
                }
            }
            Section {
                NavigationLink("Past runs") { PastRunsView() }
                    .accessibilityIdentifier("jobs.past")
                    .listRowBackground(Theme.Palette.surface)
            } footer: {
                Text(
                    "Completed, cancelled and expired runs, and older failures. Recorded completion means the agent returned a final report."
                )
            }
            if model.jobsReadAt != nil, model.jobs.isEmpty, recurring.isEmpty, model.jobsError == nil {
                Section {
                    CalmEmpty(
                        title: "No jobs yet", line: "Recurring and delegated work will appear here when you or an agent schedules it.")
                }
            }
        }
        .listStyle(.insetGrouped)
        .pageBackground()
        .overlay {
            if model.jobsReadAt == nil, model.jobsError == nil { ProgressView("Reading jobs") }
        }
        .refreshable { await model.reloadJobs() }
        .navigationTitle("Jobs")
    }

    private func workRow(_ job: Job) -> some View {
        NavigationLink {
            JobRunDetail(id: job.id, title: job.title ?? "Run")
        } label: {
            JobRow(job: job)
        }
        .listRowBackground(Theme.Palette.surface)
    }

    @ViewBuilder private func more(_ group: JobGroup) -> some View {
        if model.hasMoreJobs(group) {
            JobsMoreButton(group: group)
        }
    }
}

private struct JobsMoreButton: View {
    @Environment(AppModel.self) private var model
    let group: JobGroup
    @State private var loading = false

    var body: some View {
        Button(loading ? "Loading" : "Show more") {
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
    var body: some View {
        List {
            ForEach(model.jobGroups[.closed] ?? []) { job in
                NavigationLink {
                    JobRunDetail(id: job.id, title: job.title ?? "Run")
                } label: {
                    JobRow(job: job)
                }
                .listRowBackground(Theme.Palette.surface)
            }
            if model.hasMoreJobs(.closed) { JobsMoreButton(group: .closed) }
            if let error = model.jobsError { Text(error).foregroundStyle(Theme.Palette.danger) }
            if model.jobsReadAt != nil, model.jobsError == nil, (model.jobGroups[.closed] ?? []).isEmpty {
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
