import RepowireKit
import SwiftUI

/// Metadata from this accepted Direct window, never a file-access capability.
struct FilesEvidenceView: View {
    let index: AttachmentEvidenceIndex
    let context: String
    var readFailed = false
    let sourceAvailable: (AttachmentEvidenceRow) -> Bool
    let showSource: (AttachmentEvidenceRow) -> Void
    @Environment(\.dismiss) private var dismiss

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
                Text("Storage origin is not verified. File opening and downloading are unavailable.")
                    .font(.caption).foregroundStyle(Theme.Palette.muted)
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
        .toolbar { ToolbarItem(placement: .confirmationAction) { Button("Close") { dismiss() } } }
    }
}
