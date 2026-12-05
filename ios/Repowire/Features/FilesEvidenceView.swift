import RepowireKit
import SwiftUI

/// Metadata from this accepted Direct window, never a file-access capability.
struct FilesEvidenceView: View {
    let index: AttachmentEvidenceIndex
    let context: String
    var readFailed = false
    let sourceAvailable: (AttachmentEvidenceRow) -> Bool
    var saveKey: (@MainActor (AttachmentEvidenceRow) -> SaveCopyKey?)? = nil
    var readCopy: (@MainActor (SaveCopyKey, @MainActor () -> SaveCopyKey?) async throws -> BoundAttachmentFile)? = nil
    let showSource: (AttachmentEvidenceRow) -> Void
    @Environment(\.dismiss) private var dismiss
    @State private var copy = SaveCopyController()

    private var activeCopyKey: SaveCopyKey? {
        copy.row.flatMap { saveKey?($0) }
    }

    var body: some View {
        List {
            Section {
                Text(context).font(.subheadline)
                if readFailed {
                    Text("Couldn’t refresh this conversation. Showing previously loaded metadata.").font(.caption).foregroundStyle(
                        Theme.Palette.muted)
                }
                Text("Metadata from loaded Direct messages only. This is not a complete file history.")
                    .font(.caption).foregroundStyle(Theme.Palette.muted)
                Text(
                    index.rows.contains(where: { saveKey?($0) != nil })
                        ? "Storage origin is not verified. Save a copy verifies this upload on the current home connection. File opening is unavailable."
                        : "Storage origin is not verified. File opening and downloading are unavailable."
                )
                .font(.caption).foregroundStyle(Theme.Palette.muted)
            }
            if copy.busy || copy.message != nil {
                Section {
                    if let message = copy.message { Text(message).textSelection(.enabled) }
                    if copy.busy {
                        switch copy.lifecycle.phase {
                        case .downloading: ProgressView("Verifying this copy…")
                        case .preparing: ProgressView("Preparing temporary copy…")
                        case .ready: ProgressView("Opening system export…")
                        case .presenting: Text("The system exporter controls saving this copy.")
                        case .withdrawing: Text("Waiting for the exporter to close before removing the temporary copy.")
                        case .releasing: Text("Removing the temporary copy…")
                        case .idle: EmptyView()
                        }
                        if copy.cleanupFailed {
                            Button("Retry cleanup") { copy.retryCleanup() }
                        } else {
                            Button("Cancel save", role: .cancel) { copy.cancel() }
                                .disabled(copy.lifecycle.phase == .releasing)
                        }
                    }
                }
            }
            if !index.supported {
                Section {
                    Text("File metadata is unavailable on this connection.")
                        .foregroundStyle(Theme.Palette.muted)
                }
            } else {
                if index.limited {
                    Section {
                        Text("Some loaded messages have incomplete or unavailable file metadata.")
                            .foregroundStyle(Theme.Palette.muted)
                    }
                }
                if index.rows.isEmpty {
                    Section {
                        Text("No file references in the supported metadata currently loaded.")
                            .foregroundStyle(Theme.Palette.muted)
                    }
                }
                ForEach(index.rows) { row in
                    Section {
                        Text(row.reference.filename ?? "Unnamed file reference")
                            .font(.body.weight(.medium)).textSelection(.enabled)
                        if let type = row.reference.contentType { LabeledContent("Recorded type", value: type) }
                        if let size = row.reference.size {
                            LabeledContent("Recorded size", value: ByteCountFormatter.string(fromByteCount: size, countStyle: .file))
                        }
                        if row.reference.metadataLimited {
                            Text("Metadata is incomplete.").font(.caption).foregroundStyle(Theme.Palette.muted)
                        }
                        LabeledContent("Recorded peer", value: row.id.peer)
                        if let machine = row.id.machine { LabeledContent("Recorded machine", value: machine) }
                        if !row.item.excerpt.isEmpty {
                            Text(row.item.excerpt).font(.subheadline).lineLimit(3)
                        }
                        if let saveKey, let readCopy, saveKey(row) != nil {
                            Button("Save a copy…") {
                                copy.start(row: row, currentKey: { saveKey(row) }, download: readCopy)
                            }
                            .disabled(copy.busy)
                        }
                        if sourceAvailable(row) {
                            Button("Show source") { showSource(row) }
                        } else {
                            Text("Source is no longer available in this view.")
                                .font(.caption).foregroundStyle(Theme.Palette.muted)
                        }
                    }
                }
            }
        }
        .listStyle(.insetGrouped).pageBackground()
        .navigationTitle("Files")
        .toolbar {
            ToolbarItem(placement: .confirmationAction) {
                Button("Close") {
                    copy.cancel()
                    dismiss()
                }
            }
        }
        .onChange(of: activeCopyKey) { [copy] _, _ in copy.sourceChanged() }
        .onDisappear { [copy] in copy.cancel() }
        .sheet(
            item: Binding(
                get: { [copy] in copy.export },
                set: { [copy] value in if value == nil { copy.cancel() } })
        ) { [copy] export in
            SaveCopyExporter(
                fileURL: export.lease.fileURL, withdrawing: copy.withdrawing,
                willHandoff: { [copy] in copy.willHandoff(export.request) },
                event: { [copy] event in copy.exporterEvent(event, request: export.request) }
            )
            .interactiveDismissDisabled()
        }
    }
}
