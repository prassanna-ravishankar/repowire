import RepowireKit
import SwiftUI

/// The daemon supplies occurrence identity and order; spacing never represents elapsed time.
struct JobRunHistoryView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dynamicTypeSize) private var typeSize
    let calendarId: String
    let refresh: Int
    @State private var runs: [RecordedJobRun] = []
    @State private var cursor: String?
    @State private var readState = JobDetailRead<JobRunsPage>()
    @State private var expanded = false
    private var loaded: Bool { readState.value != nil }
    private var loading: Bool { readState.loading }
    private var error: String? {
        switch readState.failure {
        case .missing: "Run history is unavailable on this connection. Your latest run details remain available above."
        case .unavailable(let message): "Couldn’t read run history. \(message)"
        case nil: nil
        }
    }
    @State private var generation = 0
    @State private var loadedKey: String?
    @State private var failedReset = true

    private var readKey: String { "\(calendarId)|\(refresh)|\(model.jobsReadAt?.timeIntervalSince1970 ?? 0)" }

    var body: some View {
        Section {
            DisclosureGroup(isExpanded: $expanded) {
                if expanded {
                    historyContent
                        .task(id: readKey) {
                            guard loadedKey != readKey else { return }
                            await read(reset: true)
                        }
                }
            } label: {
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    Text("Run history")
                    if error != nil {
                        Text("Unavailable · open for details and retry").font(.caption).foregroundStyle(Theme.Palette.muted)
                    } else if !loaded {
                        Text("Open to read retained runs").font(.caption).foregroundStyle(Theme.Palette.muted)
                    }
                }
            }
            .accessibilityIdentifier("jobs.history.expand")
        } footer: {
            if expanded, !runs.isEmpty {
                Text("Newest first · retained runs only. Spacing does not represent time.")
            }
        }
    }

    @ViewBuilder private var historyContent: some View {
        if !runs.isEmpty {
            if typeSize.isAccessibilitySize {
                ForEach(runs) { run in link(run) }
            } else {
                ScrollView(.horizontal) {
                    HStack(alignment: .top, spacing: Theme.Space.m) {
                        ForEach(runs) { run in
                            link(run).frame(width: Theme.Size.tapTarget * 3, alignment: .leading)
                        }
                    }
                    .padding(.vertical, Theme.Space.xs)
                }
                .accessibilityIdentifier("jobs.history.strip")
            }
        } else if loaded, error == nil {
            Text("No retained runs recorded.").foregroundStyle(Theme.Palette.muted)
        }
        if let error {
            Text(error).font(.subheadline).foregroundStyle(Theme.Palette.muted)
            if !runs.isEmpty {
                Text("Showing previously read runs.").font(.caption).foregroundStyle(Theme.Palette.muted)
            }
            Button("Retry reading history") { Task { await read(reset: failedReset) } }
                .frame(minHeight: Theme.Size.tapTarget)
        }
        if loading { ProgressView("Reading recorded runs") }
        if cursor != nil, !loading, error == nil {
            Button("Load older runs") { Task { await read(reset: false) } }
                .frame(minHeight: Theme.Size.tapTarget)
                .accessibilityIdentifier("jobs.history.older")
        }
    }

    private func link(_ run: RecordedJobRun) -> some View {
        let state = JobState(run.job.state)
        return NavigationLink {
            JobRunDetail(id: run.id, title: run.job.title ?? "Run")
        } label: {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                Image(systemName: state.symbol).foregroundStyle(state.tint).accessibilityHidden(true)
                Text(state.label).font(.subheadline.weight(.medium)).fixedSize(horizontal: false, vertical: true)
                if let date = run.recordedDate {
                    Text(date, format: .dateTime.month().day().hour().minute()).font(.caption)
                    Text(run.timestampBasis == "scheduled" ? "Scheduled" : "Created").font(.caption2)
                } else {
                    Text("Time unknown").font(.caption)
                }
            }
            .frame(minHeight: Theme.Size.tapTarget, alignment: .leading)
        }
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("jobs.history.\(run.id)")
    }

    private func read(reset: Bool) async {
        if !reset, loading { return }
        generation += 1
        let requestGeneration = generation
        let requestKey = readKey
        let request = readState.begin(key: requestKey)
        do {
            let page = try await model.jobRuns(calendarId: calendarId, cursor: reset ? nil : cursor)
            try Task.checkCancellation()
            guard requestGeneration == generation else { return }
            var seen = Set<String>()
            runs = ((reset ? [] : runs) + page.work).filter { seen.insert($0.id).inserted }
            cursor = page.nextCursor
            readState.receive(page, for: request)
            loadedKey = requestKey
        } catch {
            guard requestGeneration == generation else { return }
            failedReset = reset
            readState.fail(error, for: request)
        }
    }
}
