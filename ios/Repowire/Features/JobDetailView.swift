import RepowireKit
import SwiftUI

struct RecurringJobDetail: View {
    @Environment(AppModel.self) private var model
    let job: RecurringJob
    @State private var current: RecurringJob?
    @State private var latest: JobStatus?
    @State private var result: JobResult?
    @State private var error: String?
    @State private var loading = true
    @State private var readGeneration = 0
    @State private var historyRefresh = 0

    private var shown: RecurringJob { current ?? job }

    var body: some View {
        List {
            Section {
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    Text(shown.title ?? "Recurring job").font(.title2.weight(.semibold)).textSelection(.enabled)
                    JobStatusLine(
                        label: scheduleState, symbol: shown.state == "cancelled" ? "slash.circle" : "calendar", tint: Theme.Palette.muted)
                    if shown.state == "active", let date = shown.nextDueAt.flatMap(jobDate) {
                        VStack(alignment: .leading, spacing: Theme.Space.xs) {
                            LabeledContent("Next run") { Text(date, format: .dateTime.month().day().hour().minute()) }
                            Text("Your local time.").font(.caption).foregroundStyle(Theme.Palette.muted)
                        }
                    }
                }
                .accessibilityElement(children: .contain)
            }
            Section("Latest recorded run") {
                if let id = shown.lastOccurrenceWorkId {
                    if let latest {
                        JobOutcome(status: latest, result: result, loading: loading)
                    }
                    NavigationLink("Open run details") { JobRunDetail(id: id, title: latest?.title ?? shown.title ?? "Run") }
                        .accessibilityIdentifier("jobs.latest")
                } else {
                    Text("No run recorded yet.").foregroundStyle(Theme.Palette.muted)
                }
            }
            JobRunHistoryView(calendarId: shown.id, refresh: historyRefresh).id(shown.id)
            let active = (model.jobGroups[.active] ?? []).filter { $0.calendarId == shown.id }
            if !active.isEmpty {
                Section {
                    ForEach(active) { run in
                        NavigationLink {
                            JobRunDetail(id: run.id, title: run.title ?? "Run")
                        } label: {
                            JobRow(job: run)
                        }
                    }
                } header: {
                    Text("Active runs")
                }
            }
            if let error { JobReadError(message: error, retry: load) }
            if loading { ProgressView("Reading job details") }
            if let prompt = shown.execution?.prompt?.body, !prompt.isEmpty {
                Section("Instructions") { MarkdownBody(prompt).textSelection(.enabled) }
            }
            Section {
                DisclosureGroup("About run history") {
                    Text(
                        "Each item is one run, including its attempts. Recorded runs include retained work only. Older records may have been removed. This is not a complete schedule ledger; an absent record does not mean a missed or failed run."
                    )
                    .font(.subheadline).foregroundStyle(Theme.Palette.muted)
                }
            }
            Section {
                DisclosureGroup("Technical details") {
                    if let cron = shown.cron {
                        LabeledContent("Cron (UTC)") { Text(cron).font(Theme.Typeface.mono(.footnote)).textSelection(.enabled) }
                    }
                    LabeledContent("Recurring ID") { Text(shown.id).font(Theme.Typeface.mono(.footnote)).textSelection(.enabled) }
                }
            }
        }
        .listStyle(.insetGrouped).pageBackground()
        .navigationTitle("Recurring job").navigationBarTitleDisplayMode(.inline)
        .task(id: model.jobsReadAt) { await load() }
        .refreshable {
            historyRefresh += 1
            await load()
        }
    }

    private var scheduleState: String {
        switch shown.state {
        case "active": "Schedule active"
        case "paused": "Schedule paused"
        case "cancelled": "Schedule cancelled"
        default: "Schedule status unavailable"
        }
    }

    private func load() async {
        readGeneration += 1
        let generation = readGeneration
        loading = true
        defer { if generation == readGeneration { loading = false } }
        do {
            let read = try await model.recurringJob(id: job.id)
            try Task.checkCancellation()
            guard generation == readGeneration else { return }
            current = read
            latest = nil
            result = nil
            error = nil
            if let id = read.lastOccurrenceWorkId {
                let run = try await model.jobStatus(id: id)
                try Task.checkCancellation()
                guard generation == readGeneration else { return }
                latest = run
                let report = try await model.jobResult(id: id)
                try Task.checkCancellation()
                guard generation == readGeneration else { return }
                result = report
            }
        } catch {
            if generation == readGeneration, !Task.isCancelled { self.error = error.localizedDescription }
        }
    }
}

struct JobRunDetail: View {
    @Environment(AppModel.self) private var model
    let id: String
    let title: String
    @State private var status: JobStatus?
    @State private var result: JobResult?
    @State private var error: String?
    @State private var loading = true
    @State private var readGeneration = 0

    var body: some View {
        List {
            Section {
                Text(status?.title ?? title).font(.title2.weight(.semibold)).textSelection(.enabled)
                if let status { JobOutcome(status: status, result: result, loading: loading) }
            }
            if let error { JobReadError(message: error, retry: load) }
            if loading { ProgressView("Reading run details") }
            if let status {
                if let notes = status.progressEvents, !notes.isEmpty {
                    Section("Recorded progress") {
                        ForEach(Array(notes.enumerated()), id: \.offset) { _, note in
                            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                                if let text = note.note { Text(text).textSelection(.enabled) }
                                if let date = note.at.flatMap(jobDate) {
                                    Text(date, format: .dateTime.month().day().hour().minute())
                                        .font(.caption).foregroundStyle(Theme.Palette.muted)
                                }
                            }
                        }
                    }
                }
                if let attempts = status.runner?.attempts, !attempts.isEmpty {
                    Section("Recorded attempts") {
                        ForEach(Array(attempts.enumerated()), id: \.offset) { index, attempt in
                            DisclosureGroup("Attempt \(index + 1) · \(JobState(attempt.status).label)") {
                                if let date = attempt.startedAt.flatMap(jobDate) {
                                    LabeledContent("Acquired") { Text(date, format: .dateTime.month().day().hour().minute()) }
                                }
                                if let date = attempt.completedAt.flatMap(jobDate) {
                                    LabeledContent("Finished") { Text(date, format: .dateTime.month().day().hour().minute()) }
                                }
                                if let agent = attempt.assignedPeerId { agentRow(agent) }
                                if let attemptId = attempt.attemptId {
                                    Text(attemptId).font(Theme.Typeface.mono(.footnote)).textSelection(.enabled)
                                }
                            }
                        }
                    }
                }
                if let artifacts = result?.artifacts, !artifacts.isEmpty {
                    Section("Recorded outputs") {
                        ForEach(Array(artifacts.enumerated()), id: \.offset) { _, artifact in
                            if let name = artifact.title ?? artifact.filename ?? artifact.path {
                                Text(name).textSelection(.enabled)
                            }
                        }
                    }
                }
                Section("Context") {
                    if status.sourceKind == "calendar", let parent = status.sourceId,
                        let template = model.recurringJobs.first(where: { $0.id == parent })
                    {
                        NavigationLink {
                            RecurringJobDetail(job: template)
                        } label: {
                            LabeledContent("Recurring job", value: template.title ?? "Recurring job")
                        }
                    }
                    if let agent = status.assignedPeerId { agentRow(agent) }
                    if let date = status.dueAt.flatMap(jobDate) {
                        LabeledContent("Scheduled for") { Text(date, format: .dateTime.month().day().hour().minute()) }
                    }
                    if let date = status.updatedAt.flatMap(jobDate) {
                        LabeledContent("Last updated") { Text(date, format: .dateTime.month().day().hour().minute()) }
                    }
                }
                if let prompt = status.execution?.prompt?.body, !prompt.isEmpty {
                    Section { DisclosureGroup("Instructions") { MarkdownBody(prompt).textSelection(.enabled) } }
                }
                Section {
                    DisclosureGroup("Technical details") {
                        LabeledContent("Run ID") { Text(id).font(Theme.Typeface.mono(.footnote)).textSelection(.enabled) }
                        if let reason = status.stateReason { Text(reason).font(Theme.Typeface.mono(.footnote)).textSelection(.enabled) }
                        if let phase = status.phase { LabeledContent("Phase", value: phase) }
                    }
                }
            }
        }
        .listStyle(.insetGrouped).pageBackground()
        .navigationTitle("Run details").navigationBarTitleDisplayMode(.inline)
        .task(id: model.jobsReadAt) { await load() }
        .refreshable { await load() }
    }

    @ViewBuilder private func agentRow(_ id: String) -> some View {
        if let peer = model.peer(id: id) {
            NavigationLink(value: ConversationLink(peerId: peer.peerId)) { LabeledContent("Agent", value: model.name(peer)) }
        } else {
            LabeledContent("Recorded agent") { Text(id).font(Theme.Typeface.mono(.footnote)).textSelection(.enabled) }
        }
    }

    private func load() async {
        readGeneration += 1
        let generation = readGeneration
        loading = true
        defer { if generation == readGeneration { loading = false } }
        do {
            let read = try await model.jobStatus(id: id)
            try Task.checkCancellation()
            guard generation == readGeneration else { return }
            status = read
            result = nil
            error = nil
            let report = try await model.jobResult(id: id)
            try Task.checkCancellation()
            guard generation == readGeneration else { return }
            result = report
        } catch {
            if generation == readGeneration, !Task.isCancelled { self.error = error.localizedDescription }
        }
    }
}

/// Keep the scaling text as its own accessible node instead of a combined
/// Label row whose fixed accessibility bounds can clip at larger text sizes.
private struct JobStatusLine: View {
    let label: String
    let symbol: String
    let tint: Color

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
            Image(systemName: symbol).foregroundStyle(tint).accessibilityHidden(true)
            Text(label).foregroundStyle(tint).fixedSize(horizontal: false, vertical: true)
        }
        .accessibilityElement(children: .contain)
    }
}

private struct JobOutcome: View {
    let status: JobStatus
    let result: JobResult?
    let loading: Bool

    var body: some View {
        let rawState = result?.state ?? status.state
        let state = JobState(rawState)
        JobStatusLine(label: state.label, symbol: state.symbol, tint: state.tint)
        if let summary = result?.summary ?? status.resultSummary, !summary.isEmpty {
            MarkdownBody(summary).textSelection(.enabled)
            Text(rawState == "completed" ? "Agent’s final report" : "Recorded report").font(.caption).foregroundStyle(
                Theme.Palette.muted)
        } else if result == nil {
            Text(loading ? "Reading report" : "Report unavailable").foregroundStyle(Theme.Palette.muted)
        } else if rawState == "failed" || rawState == "unavailable" {
            Text(status.stateReason == "executor_died" ? "The runner ended before completion was recorded." : "This run did not complete.")
            Text("No final report recorded.").font(.subheadline).foregroundStyle(Theme.Palette.muted)
        } else if ["completed", "cancelled", "expired"].contains(rawState ?? "") {
            Text("No final report recorded.").foregroundStyle(Theme.Palette.muted)
        } else {
            Text("No final report yet.").foregroundStyle(Theme.Palette.muted)
        }
        if let message = result?.error?.message { Text(message).textSelection(.enabled) }
    }
}

private struct JobReadError: View {
    let message: String
    let retry: () async -> Void

    var body: some View {
        Section {
            Label("Couldn’t read all details", systemImage: "exclamationmark.triangle").foregroundStyle(Theme.Palette.warning)
            Text(message).font(.subheadline).foregroundStyle(Theme.Palette.muted)
            Button("Try again") { Task { await retry() } }
        }
    }
}
