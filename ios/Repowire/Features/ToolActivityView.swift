import RepowireKit
import SwiftUI

struct ToolActivityView: View {
    let row: CommandActivityRow
    let clipped: Bool
    @State private var expanded = false

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            Button {
                expanded.toggle()
            } label: {
                HStack {
                    VStack(alignment: .leading, spacing: Theme.Space.xs) {
                        Label("Observed command", systemImage: "terminal").font(.footnote)
                        Text(row.observation?.command ?? "Retained conflict").lineLimit(1).font(Theme.Typeface.mono(.caption))
                        Text(status + " · partial coverage").font(.caption).foregroundStyle(Theme.Palette.muted)
                    }
                    Spacer(minLength: 0)
                    Image(systemName: expanded ? "chevron.down" : "chevron.right").font(.caption).accessibilityHidden(true)
                }
                .frame(minHeight: Theme.Size.tapTarget, alignment: .leading)
            }
            .buttonStyle(.plain)
            .accessibilityElement(children: .ignore)
            .accessibilityLabel("Observed command. \(row.observation?.command ?? "Retained conflict"). \(status). Partial coverage.")
            .accessibilityValue(expanded ? "Expanded" : "Collapsed")
            .accessibilityIdentifier("activity.command.\(row.id.subject)")
            if expanded { preview }
        }
    }

    private var preview: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            Text("Retained observations · partial coverage").font(.caption).foregroundStyle(Theme.Palette.muted)
            if clipped { Text("The device's retained activity snapshot has been clipped.").font(.caption) }
            if row.state.conflict { Text("Conflicting observations. Outcome is unknown.") }
            if row.localConflict { Text("The client observed inconsistent data for one repeated event ID.") }
            if row.clippedUncertainty {
                Text("Evicted observations may include conflicting evidence. Outcome remains unknown until a fresh retained snapshot.")
            }
            if let observation = row.observation {
                Text("Command preview").font(.caption)
                Text(observation.command).font(Theme.Typeface.mono(.footnote)).textSelection(.enabled)
                if observation.commandTruncated { Text("Command preview truncated").font(.caption) }
                Text("Output preview").font(.caption)
                if let output = observation.output {
                    Text(output.isEmpty ? "(Empty output)" : output).font(Theme.Typeface.mono(.footnote)).textSelection(.enabled)
                } else {
                    Text("Output not provided")
                }
                if observation.outputTruncated { Text("Output preview truncated").font(.caption) }
                Text(observation.exitCode.map { "Recorded exit: \($0)" } ?? "Exit not provided")
                Text("Source: \(observation.profile)").font(.caption).textSelection(.enabled)
            } else {
                Text("Command preview is not retained with this conflict marker.")
            }
            Text("Last observation: \(row.lastObserved)").font(.caption).textSelection(.enabled)
            Text("Observed source facts, not execution controls or complete history.").font(.caption)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private var status: String {
        if row.clippedUncertainty {
            return
                "\(row.state.lifecycle == "ended" ? "Ended" : row.state.lifecycle == "running" ? "Last observed running" : "Lifecycle unknown") · outcome unknown · snapshot clipped"
        }
        if row.state.conflict { return "\(row.state.lifecycle == "ended" ? "Ended" : "Lifecycle unknown") · outcome unknown · conflict" }
        if row.state.lifecycle == "running" { return "Last observed running · outcome unknown" }
        return
            "\(row.state.lifecycle == "ended" ? "Ended" : "Lifecycle unknown") · \(row.state.outcome == "unknown" ? "outcome unknown" : row.state.outcome)"
    }
}
