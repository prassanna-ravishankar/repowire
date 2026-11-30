import RepowireKit
import SwiftUI

/// Durable work: what is running now, then what finished recently. A busy
/// daemon holds thousands of jobs; the recent list shows a page at a time.
struct JobsView: View {
    @Environment(AppModel.self) private var model
    @State private var shown = JobsView.page
    @State private var allAttention = false
    @State private var loadingMore = false
    @State private var selected: Job?

    private static let page = 30

    private var attention: [Job] { (model.jobGroups[.attention] ?? []).sorted(by: Self.newestFirst) }
    private var active: [Job] { (model.jobGroups[.active] ?? []).sorted(by: Self.newestFirst) }
    private var finished: [Job] { (model.jobGroups[.closed] ?? []).sorted(by: Self.newestFirst) }

    var body: some View {
        NavigationStack {
            List {
                if !active.isEmpty {
                    Section {
                        ForEach(active) { job in row(job) }
                    } header: {
                        SectionTitle(text: "Running", count: active.count)
                    }
                }
                if !attention.isEmpty {
                    // Old failures pile up; the newest three say whether something is wrong now.
                    // Nothing from the past week means nothing is wrong now: one line, not a wall.
                    let stale = (attention.first?.updated ?? .distantPast) < .now.addingTimeInterval(-7 * 86_400)
                    Section {
                        ForEach(attention.prefix(allAttention ? attention.count : stale ? 0 : 3)) { job in row(job) }
                        if !allAttention && (stale || attention.count > 3) {
                            Button(stale ? "\(attention.count) older failures, none this week" : "Show all \(attention.count)") {
                                allAttention = true
                            }
                            .listRowBackground(Theme.Palette.surface)
                        }
                    } header: {
                        SectionTitle(text: "Needs a look", count: attention.count)
                    }
                }
                if !finished.isEmpty {
                    Section {
                        ForEach(finished.prefix(shown)) { job in row(job) }
                        if finished.count > shown || model.closedCursor != nil {
                            Button(loadingMore ? "Loading" : "Show more") { showMore() }
                                .disabled(loadingMore)
                                .listRowBackground(Theme.Palette.surface)
                                .accessibilityIdentifier("jobs.more")
                        }
                    } header: {
                        SectionTitle(text: "Recent", count: nil)
                    }
                }
            }
            .listStyle(.insetGrouped)
            .pageBackground()
            .overlay {
                if model.jobs.isEmpty {
                    ContentUnavailableView {
                        Label("No jobs", systemImage: "checklist")
                    } description: {
                        Text("Scheduled and tracked work from your agents shows up here.")
                    }
                }
            }
            .refreshable { await model.reloadJobs() }
            .navigationTitle("Jobs")
            .sheet(item: $selected) { JobDetail(job: $0) }
        }
    }

    /// Reveals what is loaded first, then asks the daemon for the next page.
    private func showMore() {
        shown += Self.page
        guard finished.count < shown, model.closedCursor != nil else { return }
        loadingMore = true
        Task {
            await model.loadMoreClosedJobs()
            loadingMore = false
        }
    }

    private func row(_ job: Job) -> some View {
        Button {
            selected = job
        } label: {
            JobRow(job: job)
        }
        .buttonStyle(.plain)
        .listRowBackground(Theme.Palette.surface)
    }

    private static func newestFirst(_ lhs: Job, _ rhs: Job) -> Bool {
        (lhs.updatedAt ?? "") > (rhs.updatedAt ?? "")
    }
}

/// A job's state in words and a symbol, never a raw id.
struct JobState {
    let label: String
    let symbol: String
    let tint: Color

    init(_ raw: String?) {
        switch raw {
        case "running": (label, symbol, tint) = ("Running", "play.circle.fill", Theme.Palette.accent)
        case "queued", "pending", "scheduled": (label, symbol, tint) = ("Waiting to start", "clock", Theme.Palette.muted)
        case "paused": (label, symbol, tint) = ("Paused", "pause.circle", Theme.Palette.warning)
        case "completed": (label, symbol, tint) = ("Done", "checkmark.circle.fill", Theme.Palette.success)
        case "failed": (label, symbol, tint) = ("Failed", "xmark.octagon.fill", Theme.Palette.danger)
        case "cancelled": (label, symbol, tint) = ("Cancelled", "slash.circle", Theme.Palette.muted)
        case "expired": (label, symbol, tint) = ("Expired", "hourglass", Theme.Palette.muted)
        case "unavailable": (label, symbol, tint) = ("Runner unavailable", "exclamationmark.triangle", Theme.Palette.warning)
        default: (label, symbol, tint) = ((raw ?? "Unknown").capitalized, "circle.dashed", Theme.Palette.muted)
        }
    }
}

struct JobRow: View {
    @Environment(AppModel.self) private var model
    let job: Job

    var body: some View {
        let state = JobState(job.state)
        HStack(alignment: .top, spacing: Theme.Space.m) {
            Image(systemName: state.symbol)
                .font(.body)
                .foregroundStyle(state.tint)
                .frame(width: Theme.Size.statusIcon)
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(job.title ?? job.id)
                    .font(.body.weight(.medium))
                    .foregroundStyle(Theme.Palette.foreground)
                    .lineLimit(2)
                if let detail = job.phase ?? job.resultSummary {
                    Text(detail)
                        .font(.subheadline)
                        .foregroundStyle(Theme.Palette.muted)
                        .lineLimit(2)
                }
                HStack(spacing: Theme.Space.s) {
                    Text(state.label)
                    if let owner = job.assignedPeerId.flatMap(model.peer(id:)) { Text(owner.label) }
                    Timestamp(date: job.updated)
                }
                .font(.caption)
                .foregroundStyle(Theme.Palette.subtle)
            }
            Spacer(minLength: 0)
        }
        .padding(.vertical, Theme.Space.xxs)
        .contentShape(Rectangle())
        .accessibilityElement(children: .combine)
        .accessibilityHint("Shows details")
    }
}

/// Everything the summary view carries about one job.
private struct JobDetail: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    let job: Job

    var body: some View {
        let state = JobState(job.state)
        NavigationStack {
            List {
                Section {
                    Label(state.label, systemImage: state.symbol)
                        .foregroundStyle(state.tint)
                    if let phase = job.phase { Text(phase) }
                    if let summary = job.resultSummary { Text(summary).textSelection(.enabled) }
                }
                Section {
                    if let owner = job.assignedPeerId.flatMap(model.peer(id:)) {
                        LabeledContent("Agent", value: owner.label)
                    }
                    if let kind = job.kind { LabeledContent("Kind", value: kind.capitalized) }
                    if let updated = job.updated {
                        LabeledContent("Updated") { Text(updated, format: .dateTime.day().month().hour().minute()) }
                    }
                    LabeledContent("ID") {
                        Text(job.id).font(Theme.Typeface.mono(.footnote)).textSelection(.enabled)
                    }
                }
            }
            .listStyle(.insetGrouped)
            .pageBackground()
            .navigationTitle(job.title ?? "Job")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .confirmationAction) { Button("Done") { dismiss() } }
            }
        }
        .presentationDetents([.medium, .large])
    }
}

extension Job {
    var updated: Date? { updatedAt.flatMap { MeshEvent(id: "", type: "", timestamp: $0).date } }
}
