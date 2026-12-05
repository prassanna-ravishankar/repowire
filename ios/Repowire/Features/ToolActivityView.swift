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
                        Label(title, systemImage: row.kind == "command" ? "terminal" : "wrench.and.screwdriver").font(.footnote)
                        Text(summary).lineLimit(1).font(Theme.Typeface.mono(.caption))
                        Text(status + " · partial coverage").font(.caption).foregroundStyle(Theme.Palette.muted)
                    }
                    Spacer(minLength: 0)
                    Image(systemName: expanded ? "chevron.down" : "chevron.right").font(.caption).accessibilityHidden(true)
                }
                .frame(minHeight: Theme.Size.tapTarget, alignment: .leading)
            }
            .buttonStyle(.plain)
            .accessibilityElement(children: .ignore)
            .accessibilityLabel("\(title). \(summary). \(status). Partial coverage.")
            .accessibilityValue(expanded ? "Expanded" : "Collapsed")
            .accessibilityIdentifier("activity.\(row.kind).\(row.id.subject)")
            if expanded { preview }
        }
    }

    private var preview: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            Text("Retained observations · partial coverage").font(.caption).foregroundStyle(Theme.Palette.muted)
            if clipped { Text("The device's retained activity snapshot has been clipped.").font(.caption) }
            if row.state.conflict { Text("Conflicting observations. Outcome is unknown.") }
            if row.localConflict { Text("The client observed inconsistent identities or repeated event data.") }
            if row.clippedUncertainty {
                Text("Evicted observations may include conflicting evidence. Outcome remains unknown until a fresh retained snapshot.")
            }
            if row.sourceInconsistent { Text("Source facts are inconsistent. Outcome is unknown.") }
            if let observation = row.observation?.commandValue {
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
            } else if let observation = row.observation?.toolValue {
                metadataPreview(observation)
            } else {
                Text(
                    row.kind == "command"
                        ? "Command preview is not retained with this conflict marker."
                        : "Tool metadata is not retained with this conflict marker.")
            }
            Text("Last observation: \(row.lastObserved)").font(.caption).textSelection(.enabled)
            Text("Observed source facts, not execution controls or complete history.").font(.caption)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private var title: String {
        switch row.kind {
        case "mcp": "Observed MCP tool"
        case "dynamic": "Observed dynamic tool"
        default: "Observed command"
        }
    }

    private var summary: String {
        if let command = row.observation?.commandValue { return command.command }
        guard let tool = row.observation?.toolValue else { return "Retained conflict" }
        let scope = row.kind == "mcp" ? tool.server : tool.namespace
        return scope.map { $0.isEmpty ? tool.tool : "\($0) · \(tool.tool)" } ?? tool.tool
    }

    @ViewBuilder
    private func metadataPreview(_ observation: ToolObservation) -> some View {
        Text("Tool: \(observation.tool)").textSelection(.enabled)
        if row.kind == "mcp" {
            Text("Server: \(observation.server ?? "Unknown")").textSelection(.enabled)
            Text(
                observation.errorPresent.map {
                    $0 ? "Source reported an error; error text was not captured." : "No error was reported in this observation."
                } ?? "Error presence was not provided.")
        } else {
            Text(observation.namespace.map { "Namespace: \($0.isEmpty ? "(Empty)" : $0)" } ?? "Namespace was not provided.").textSelection(
                .enabled)
            Text(observation.success.map { "Provider-reported success: \($0 ? "Yes" : "No")" } ?? "Success was not provided.")
        }
        if observation.labelsLimited { Text("Source labels were shortened.") }
        if let result = observation.resultPreview {
            resultPreview(result)
            Text("Arguments and formal error text were not captured.")
        } else {
            Text("Arguments, result text and error text were not captured.")
        }
        Text("Source: \(observation.profile)").font(.caption).textSelection(.enabled)
    }

    @ViewBuilder
    private func resultPreview(_ result: ToolResultPreview) -> some View {
        Text("Private result preview").font(.caption)
        Text("Provider text may contain sensitive information. It is not redacted or proof of success.").font(.caption)
        switch result.availability {
        case "available":
            if result.entriesTotal == 0 { Text("The source provided an empty result array.") }
            if result.entriesScanned > 0, result.atoms.isEmpty { Text("No eligible text was retained from the scanned entries.") }
            Text(
                "Source entries: \(result.entriesTotal ?? 0); scanned: \(result.entriesScanned); unscanned: \(result.entriesUnscanned ?? 0)."
            )
            .font(.caption)
            Text(
                "Eligible text entries in scanned prefix: \(result.textSeenScanned); omitted: \(result.textOmittedScanned); unsupported entries: \(result.unsupportedEntriesScanned)."
            )
            .font(.caption)
            ForEach(Array(result.atoms.enumerated()), id: \.offset) { _, atom in
                Text("Source entry \(atom.entryIndex + 1)").font(.caption)
                Text(verbatim: atom.text.isEmpty ? "(Empty text)" : atom.text)
                    .font(Theme.Typeface.mono(.footnote)).textSelection(.enabled)
                if atom.limited { Text("This text preview was shortened.").font(.caption) }
            }
            if result.scanLimited { Text("The remaining entries were not inspected; their text eligibility is unknown.").font(.caption) }
            if result.limited { Text("This is a limited preview.").font(.caption) }
        case "not_captured_start": Text("Results are not captured in a start observation.")
        case "omitted_outcome": Text("Result text was omitted because this observation was not eligible.")
        case "not_provided": Text("The source explicitly provided no result.")
        default: Text(result.sourceIssue == "missing" ? "The result field was missing." : "The result format was unavailable.")
        }
    }

    private var status: String {
        if row.clippedUncertainty {
            return
                "\(row.state.lifecycle == "ended" ? "Ended" : row.state.lifecycle == "running" ? "Last observed running" : "Lifecycle unknown") · outcome unknown · snapshot clipped"
        }
        if row.sourceInconsistent {
            return "\(row.state.lifecycle == "ended" ? "Ended" : "Last observed running") · outcome unknown · inconsistent source facts"
        }
        if row.state.conflict { return "\(row.state.lifecycle == "ended" ? "Ended" : "Lifecycle unknown") · outcome unknown · conflict" }
        if row.state.lifecycle == "running" { return "Last observed running · outcome unknown" }
        if row.kind != "command", row.state.outcome == "succeeded" { return "Ended · tool reported success" }
        if row.kind != "command", row.state.outcome == "failed" { return "Ended · tool reported failure" }
        return
            "\(row.state.lifecycle == "ended" ? "Ended" : "Lifecycle unknown") · \(row.state.outcome == "unknown" ? "outcome unknown" : row.state.outcome)"
    }
}
