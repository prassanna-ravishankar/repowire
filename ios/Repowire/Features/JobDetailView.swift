import RepowireKit
import SwiftUI

struct RecurringJobDetail: View {
    @Environment(AppModel.self) private var model
    let job: RecurringJob
    @State private var template = JobDetailRead<RecurringJob>()
    @State private var latest = JobDetailRead<JobStatus>()
    @State private var report = JobDetailRead<JobResult>()
    @State private var readGeneration = 0
    @State private var historyRefresh = 0

    private var shown: RecurringJob { template.value ?? job }

    var body: some View {
        List {
            Section {
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    Text(shown.title ?? "Recurring job").font(.title2.weight(.semibold)).textSelection(.enabled)
                    JobStatusLine(
                        label: template.failure == .missing ? "Schedule no longer available" : scheduleState,
                        symbol: shown.state == "cancelled" ? "slash.circle" : "calendar", tint: Theme.Palette.muted)
                    if template.failure != .missing, shown.state == "active", let date = shown.nextDueAt.flatMap(jobDate) {
                        VStack(alignment: .leading, spacing: Theme.Space.xs) {
                            LabeledContent("Next run") { Text(date, format: .dateTime.month().day().hour().minute()) }
                            Text("Your local time.").font(.caption).foregroundStyle(Theme.Palette.muted)
                        }
                    }
                }
                .accessibilityElement(children: .contain)
            }
            Section("Latest recorded run") {
                if template.failure == .missing {
                    Text("This schedule is no longer available. Retained runs can still be found in History.")
                        .foregroundStyle(Theme.Palette.muted)
                } else if let id = shown.lastOccurrenceWorkId {
                    if latest.key == id, let status = latest.value {
                        JobOutcome(status: status, result: report.key == id ? report.value : nil, loading: report.loading)
                    }
                    if latest.key == id, latest.failure == .missing {
                        Text("The latest run is no longer available.").foregroundStyle(Theme.Palette.muted)
                    } else {
                        NavigationLink("Open run details") { JobRunDetail(id: id, title: latest.value?.title ?? shown.title ?? "Run") }
                            .accessibilityIdentifier("jobs.latest")
                    }
                } else if template.value != nil {
                    Text("No run recorded yet.").foregroundStyle(Theme.Palette.muted)
                } else {
                    Text(template.loading || template.key == nil ? "Reading latest run" : "Latest run information unavailable.")
                        .foregroundStyle(Theme.Palette.muted)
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
            if let failure = template.failure {
                JobReadError(title: "Couldn’t refresh the schedule", identifier: "schedule", failure: failure, retry: load)
            }
            if let failure = latest.failure {
                JobReadError(title: "Couldn’t read the latest run", identifier: "latest", failure: failure, retry: loadLatest)
            }
            if let failure = report.failure {
                JobReadError(title: "Couldn’t read the report", identifier: "report", failure: failure, retry: loadReport)
            }
            if template.key == nil || template.loading || latest.loading || report.loading { ProgressView("Reading job details") }
            if let prompt = shown.execution?.prompt?.body, !prompt.isEmpty {
                Section {
                    DisclosureGroup {
                        MarkdownBody(prompt).textSelection(.enabled)
                    } label: {
                        Text("Instructions").accessibilityIdentifier("jobs.instructions.expand")
                    }
                }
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
                    if let execution = shown.execution { JobExecutionDetails(execution: execution) }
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
        latest.cancelRead()
        report.cancelRead()
        let templateRequest = template.begin(key: job.id)
        do {
            let read = try await model.recurringJob(id: job.id)
            try Task.checkCancellation()
            guard generation == readGeneration else { return }
            template.receive(read, for: templateRequest)
        } catch {
            template.fail(error, for: templateRequest)
            if template.isCurrent(templateRequest), template.failure == .missing {
                latest.clear()
                report.clear()
            }
            return
        }
        let id = template.value?.lastOccurrenceWorkId
        if latest.key != id {
            latest.clear()
            report.clear()
        }
        guard id != nil else { return }
        await loadLatest()
    }

    private func loadLatest() async {
        guard template.failure != .missing, let id = shown.lastOccurrenceWorkId else { return }
        report.cancelRead()
        let statusRequest = latest.begin(key: id)
        do {
            let status = try await model.jobStatus(id: id)
            try Task.checkCancellation()
            guard latest.isCurrent(statusRequest) else { return }
            if latest.value?.state != status.state { report.clear() }
            latest.receive(status, for: statusRequest)
        } catch {
            latest.fail(error, for: statusRequest)
            if latest.isCurrent(statusRequest), latest.failure == .missing { report.clear() }
            return
        }
        await loadReport()
    }

    private func loadReport() async {
        guard let id = shown.lastOccurrenceWorkId, latest.key == id, latest.value != nil else { return }
        let reportRequest = report.begin(key: id)
        do {
            let result = try await model.jobResult(id: id)
            try Task.checkCancellation()
            report.receive(result, for: reportRequest)
        } catch {
            report.fail(error, for: reportRequest)
        }
    }
}

struct JobRunDetail: View {
    @Environment(AppModel.self) private var model
    let id: String
    let title: String
    @State private var run = JobDetailRead<JobStatus>()
    @State private var report = JobDetailRead<JobResult>()
    private var status: JobStatus? { run.value }
    private var result: JobResult? { report.value }
    @State private var readGeneration = 0

    var body: some View {
        List {
            Section {
                Text(status?.title ?? title).font(.title2.weight(.semibold)).textSelection(.enabled)
                if let status { JobOutcome(status: status, result: result, loading: report.loading) }
                if run.failure == .missing { Text("This run is no longer available.").foregroundStyle(Theme.Palette.muted) }
            }
            if let failure = run.failure { JobReadError(title: "Couldn’t read this run", identifier: "run", failure: failure, retry: load) }
            if let failure = report.failure {
                JobReadError(title: "Couldn’t read the report", identifier: "report", failure: failure, retry: loadReport)
            }
            if run.key == nil || run.loading || report.loading { ProgressView("Reading run details") }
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
                            DisclosureGroup {
                                if let date = attempt.startedAt.flatMap(jobDate) {
                                    LabeledContent("Acquired") { Text(date, format: .dateTime.month().day().hour().minute()) }
                                }
                                if let date = attempt.completedAt.flatMap(jobDate) {
                                    LabeledContent("Finished") { Text(date, format: .dateTime.month().day().hour().minute()) }
                                }
                                switch status.executorForAttempt(at: index) {
                                case .sharedWithRun:
                                    Text("Uses the run executor in Run context.").font(.caption).foregroundStyle(Theme.Palette.muted)
                                        .accessibilityIdentifier(attempt.attemptId.map { "jobs.attempt.\($0).executor" } ?? "")
                                case .recordedPeerId(let agent):
                                    agentRow(agent, valueID: attempt.attemptId.map { "jobs.attempt.\($0).executor" })
                                case .unknown:
                                    LabeledContent("Agent") {
                                        Text("Not recorded").accessibilityIdentifier(
                                            attempt.attemptId.map { "jobs.attempt.\($0).executor" } ?? "")
                                    }
                                }
                            } label: {
                                Text("Attempt \(index + 1) · \(JobState(attempt.status).label)")
                                    .accessibilityIdentifier(attempt.attemptId.map { "jobs.attempt.\($0).header" } ?? "")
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
                Section("Run context") {
                    if status.sourceKind == "calendar", let parent = status.sourceId,
                        let template = model.recurringJobs.first(where: { $0.id == parent })
                    {
                        NavigationLink {
                            RecurringJobDetail(job: template)
                        } label: {
                            LabeledContent("Recurring job", value: template.title ?? "Recurring job")
                        }
                    }
                    if let agent = status.assignedPeerId, !agent.isEmpty {
                        agentRow(agent)
                    } else {
                        LabeledContent("Agent", value: "Not recorded")
                    }
                    if let date = status.dueAt.flatMap(jobDate) {
                        LabeledContent("Scheduled for") { Text(date, format: .dateTime.month().day().hour().minute()) }
                    }
                    if let date = status.updatedAt.flatMap(jobDate) {
                        LabeledContent("Last updated") { Text(date, format: .dateTime.month().day().hour().minute()) }
                    }
                }
                if let prompt = status.execution?.prompt?.body, !prompt.isEmpty {
                    Section {
                        DisclosureGroup {
                            MarkdownBody(prompt).textSelection(.enabled)
                        } label: {
                            Text("Instructions").accessibilityIdentifier("jobs.instructions.expand")
                        }
                    }
                }
                Section {
                    DisclosureGroup("Technical details") {
                        if let execution = status.execution { JobExecutionDetails(execution: execution) }
                        LabeledContent("Run ID") {
                            Text(id).font(Theme.Typeface.mono(.footnote)).textSelection(.enabled)
                        }
                        if let agent = status.assignedPeerId {
                            LabeledContent("Run executor ID") { Text(agent).font(Theme.Typeface.mono(.footnote)).textSelection(.enabled) }
                        }
                        if let attempts = status.runner?.attempts {
                            ForEach(Array(attempts.enumerated()), id: \.offset) { index, attempt in
                                if attempt.attemptId != nil || attempt.assignedPeerId != nil {
                                    DisclosureGroup {
                                        if let attemptId = attempt.attemptId {
                                            LabeledContent("Attempt ID") {
                                                Text(attemptId).font(Theme.Typeface.mono(.footnote)).textSelection(.enabled)
                                                    .accessibilityIdentifier("jobs.technical.\(attemptId).id")
                                            }
                                        }
                                        if let agent = attempt.assignedPeerId {
                                            LabeledContent("Recorded executor ID") {
                                                Text(agent).font(Theme.Typeface.mono(.footnote)).textSelection(.enabled)
                                            }
                                        }
                                    } label: {
                                        Text("Attempt \(index + 1) · \(JobState(attempt.status).label)")
                                            .accessibilityIdentifier(attempt.attemptId.map { "jobs.technical.\($0).header" } ?? "")
                                    }
                                }
                            }
                        }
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

    @ViewBuilder private func agentRow(_ id: String, valueID: String? = nil) -> some View {
        if let peer = model.peer(id: id) {
            NavigationLink(value: ConversationLink(peerId: peer.peerId)) {
                LabeledContent("Agent") {
                    Text(model.name(peer)).accessibilityIdentifier(valueID ?? "")
                }
            }
        } else {
            LabeledContent("Recorded agent") {
                Text(id).font(Theme.Typeface.mono(.footnote)).textSelection(.enabled).accessibilityIdentifier(valueID ?? "")
            }
        }
    }

    private func load() async {
        readGeneration += 1
        let generation = readGeneration
        report.cancelRead()
        let request = run.begin(key: id)
        do {
            let status = try await model.jobStatus(id: id)
            try Task.checkCancellation()
            guard generation == readGeneration else { return }
            if run.value?.state != status.state { report.clear() }
            run.receive(status, for: request)
        } catch {
            run.fail(error, for: request)
            if run.isCurrent(request), run.failure == .missing { report.clear() }
            return
        }
        await loadReport()
    }

    private func loadReport() async {
        guard run.value != nil, run.failure != .missing else { return }
        let reportRequest = report.begin(key: id)
        do {
            let result = try await model.jobResult(id: id)
            try Task.checkCancellation()
            report.receive(result, for: reportRequest)
        } catch {
            report.fail(error, for: reportRequest)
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
        if result?.resultState == "not_ready" {
            Text("No final report yet.").foregroundStyle(Theme.Palette.muted)
        } else if let summary = result?.summary ?? status.resultSummary, !summary.isEmpty {
            Text(markdown: summary).lineLimit(3)
            Text("Agent’s report · preview").font(.caption).foregroundStyle(Theme.Palette.muted)
            DisclosureGroup {
                MarkdownBody(summary).textSelection(.enabled).accessibilityIdentifier("jobs.report.body")
            } label: {
                Text("Full agent report").accessibilityIdentifier("jobs.report.expand")
            }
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
    let title: String
    let identifier: String
    let failure: JobDetailFailure
    let retry: () async -> Void

    var body: some View {
        Section {
            Label(title, systemImage: "exclamationmark.triangle").foregroundStyle(Theme.Palette.warning)
                .accessibilityIdentifier("jobs.error.\(identifier)")
            switch failure {
            case .missing: Text("That record is no longer available.").foregroundStyle(Theme.Palette.muted)
            case .unavailable(let message):
                Text(message).font(.subheadline).foregroundStyle(Theme.Palette.muted)
                Text("Previously read details may still be shown.").font(.caption).foregroundStyle(Theme.Palette.muted)
            }
            Button("Try again") { Task { await retry() } }
                .accessibilityIdentifier("jobs.retry.\(identifier)")
        }
    }
}

/// Configuration facts belong in advanced context, never new agent types.
private struct JobExecutionDetails: View {
    let execution: JobExecution
    var body: some View {
        if let worker = execution.target?.assignedPeerId {
            LabeledContent("Configured worker") { Text(worker).font(Theme.Typeface.mono(.footnote)).textSelection(.enabled) }
        }
        if let scope = execution.processScope { LabeledContent("Worker lifetime policy", value: scope) }
        if let continuity = execution.continuity { LabeledContent("Session reuse policy", value: continuity) }
        if let backend = execution.target?.backend { LabeledContent("Backend", value: backend) }
        if let path = execution.target?.path { LabeledContent("Workspace") { Text(path).textSelection(.enabled) } }
    }
}
