import RepowireKit
import SwiftUI

/// Reads one of the agent's tool calls whole, on the machine it runs on.
/// Expanded sets it for the calls it shows.
struct ToolCallReader {
    let read: (_ callId: String, _ sessionId: String?) async throws -> ToolCallDetail
}

extension EnvironmentValues {
    @Entry var toolCallReader: ToolCallReader?
}

/// A tool call the reader opened: which call, in which session.
nonisolated struct OpenedCall: Identifiable {
    let call: TranscriptTurn.ToolCall
    let sessionId: String?
    var id: String { call.id ?? call.name }
}

/// What a tool call did, read on open: an edit as a coloured diff, a
/// command with its output and exit status, a search with its hits, any
/// other tool's result. Without it (an older daemon, a runtime with no
/// history) the call's input and error, as the row knew them.
struct ToolCallSheet: View {
    @Environment(\.dismiss) private var dismiss
    @Environment(\.toolCallReader) private var reader
    let opened: OpenedCall
    @State private var detail: ToolCallDetail?
    @State private var failure: MeshError?

    private var call: TranscriptTurn.ToolCall { opened.call }

    var body: some View {
        NavigationStack {
            ScrollView {
                VStack(alignment: .leading, spacing: Theme.Space.l) {
                    if let detail {
                        DetailBody(detail: detail)
                    } else if failure != nil {
                        unavailable
                    } else {
                        ProgressView().frame(maxWidth: .infinity, minHeight: Theme.Size.tapTarget)
                    }
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(Theme.Space.l)
            }
            .navigationTitle(call.toolName.title)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) { Button(role: .close) { dismiss() } }
            }
            .accessibilityIdentifier("tool.sheet")
        }
        .presentationDetents([.medium, .large])
        .task(id: opened.id) { await load() }
    }

    private func load() async {
        guard let reader, let id = call.id else {
            failure = .server(status: 404, message: "")
            return
        }
        do {
            detail = try await reader.read(id, opened.sessionId)
        } catch is CancellationError {
            return
        } catch {
            failure = error as? MeshError ?? .server(status: 0, message: error.localizedDescription)
        }
    }

    /// A 404: an older daemon, a runtime with no history, a call not written
    /// yet. Anything else is a failure to say.
    private var notRecorded: Bool {
        if case .server(404, _) = failure { true } else { false }
    }

    /// What the row already had, with a word on why there is no more.
    private var unavailable: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            Text(notRecorded ? "What this call did isn't recorded where Repowire can read it." : failure?.localizedDescription ?? "")
                .font(.footnote)
                .foregroundStyle(Theme.Palette.muted)
                .accessibilityIdentifier("tool.unavailable")
            if let error = call.error { ErrorText(text: error) }
            Section("Input") { CodeBlock(text: call.input) }
        }
    }
}

/// The detail by its kind, then the input it was given.
private struct DetailBody: View {
    let detail: ToolCallDetail

    var body: some View {
        if let error = detail.error, detail.bash == nil { ErrorText(text: error) }
        if let edit = detail.edit {
            EditView(edit: edit)
        } else if let bash = detail.bash {
            BashView(bash: bash, running: detail.state == .running)
        } else if let search = detail.search {
            SearchView(search: search)
        }
        if let result = detail.result {
            Section("Result") {
                if result.text.isEmpty {
                    Text("No text in its result.").font(.footnote).foregroundStyle(Theme.Palette.muted)
                } else {
                    CodeBlock(text: result.text, identifier: "tool.result")
                }
                Cut(cut: result.truncated == true)
            }
        }
        if detail.kind != "bash" {
            DisclosureGroup("Input") {
                CodeBlock(text: detail.input)
                Cut(cut: detail.inputTruncated == true)
            }
            .font(.footnote.weight(.semibold))
            .tint(Theme.Palette.muted)
            .accessibilityIdentifier("tool.input")
        }
    }
}

/// Each file it changed: its path and counts, then its hunks, a line each,
/// added lines green and removed lines red.
private struct EditView: View {
    let edit: ToolCallDetail.Edit

    var body: some View {
        ForEach(Array(edit.files.enumerated()), id: \.offset) { _, file in
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                    Text(file.path)
                        .font(Theme.Typeface.mono(.footnote, weight: .semibold))
                        .foregroundStyle(Theme.Palette.foreground)
                        .truncationMode(.head)
                        .textSelection(.enabled)
                    Spacer(minLength: Theme.Space.xs)
                    let counts = file.counts
                    Text(file.change == "create" ? "new" : file.change == "delete" ? "deleted" : "")
                        .font(.caption)
                        .foregroundStyle(Theme.Palette.muted)
                    Text("+\(counts.added)").font(.caption.monospacedDigit()).foregroundStyle(Theme.Palette.success)
                    Text("−\(counts.removed)").font(.caption.monospacedDigit()).foregroundStyle(Theme.Palette.danger)
                }
                .accessibilityElement(children: .combine)
                .accessibilityLabel("\(file.path), \(file.counts.added) added, \(file.counts.removed) removed")
                VStack(alignment: .leading, spacing: 0) {
                    ForEach(Array(file.hunks.enumerated()), id: \.offset) { index, hunk in
                        if index > 0 || hunk.oldStart > 1 {
                            Text(hunk.oldStart > 0 ? "Line \(hunk.newStart)" : "")
                                .font(.caption2)
                                .foregroundStyle(Theme.Palette.subtle)
                                .frame(maxWidth: .infinity, alignment: .leading)
                                .padding(.horizontal, Theme.Space.s)
                                .padding(.vertical, Theme.Space.xxs)
                        }
                        ForEach(Array(hunk.lines.enumerated()), id: \.offset) { _, line in DiffLine(line: line) }
                    }
                }
                .clipShape(.rect(cornerRadius: Theme.Radius.control, style: .continuous))
                .background(Theme.Palette.sunken, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
                .accessibilityIdentifier("tool.diff")
            }
        }
        Cut(cut: edit.truncated == true)
    }
}

/// One diff line: its mark in a narrow gutter, wrapped text, a tint for an
/// added or removed line.
private struct DiffLine: View {
    let line: String

    private var mark: Character? { line.first }

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.xs) {
            Text(mark == "+" ? "+" : mark == "-" ? "−" : " ")
                .foregroundStyle(mark == "+" ? Theme.Palette.success : mark == "-" ? Theme.Palette.danger : Theme.Palette.subtle)
            Text(String(line.dropFirst()).replacingOccurrences(of: "\t", with: "    "))
                .foregroundStyle(Theme.Palette.foreground)
                .frame(maxWidth: .infinity, alignment: .leading)
        }
        .font(Theme.Typeface.mono(.caption))
        .padding(.horizontal, Theme.Space.s)
        .padding(.vertical, Theme.Stroke.hairline)
        .background(mark == "+" ? Theme.Palette.added : mark == "-" ? Theme.Palette.removed : .clear)
        .accessibilityElement(children: .combine)
        .accessibilityLabel((mark == "+" ? "Added: " : mark == "-" ? "Removed: " : "") + line.dropFirst())
    }
}

/// The command, its exit status, and what it printed.
private struct BashView: View {
    let bash: ToolCallDetail.Bash
    let running: Bool

    var body: some View {
        CodeBlock(text: "$ " + bash.command, identifier: "tool.command")
        HStack(spacing: Theme.Space.xs) {
            Image(systemName: symbol).accessibilityHidden(true)
            Text(status)
        }
        .font(.footnote.weight(.semibold))
        .foregroundStyle(tint)
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("tool.exit")
        if bash.output.isEmpty {
            Text(running ? "No output yet." : "No output.").font(.footnote).foregroundStyle(Theme.Palette.muted)
        } else {
            CodeBlock(text: bash.output, identifier: "tool.output")
        }
        Cut(cut: bash.truncated == true)
    }

    private var status: String {
        if running { return "Running" }
        guard let code = bash.exitCode else { return "No exit status" }
        return "Exit \(code)"
    }

    private var symbol: String {
        if running { return "circle.dotted" }
        return bash.exitCode == 0 ? "checkmark.circle" : "xmark.circle.fill"
    }

    private var tint: Color {
        if running || bash.exitCode == nil { return Theme.Palette.muted }
        return bash.exitCode == 0 ? Theme.Palette.success : Theme.Palette.danger
    }
}

/// The pattern, then each hit: a file, or a line in one with its text.
private struct SearchView: View {
    let search: ToolCallDetail.Search

    var body: some View {
        CodeBlock(text: search.pattern, identifier: "tool.pattern")
        Text(count)
            .font(.footnote.weight(.semibold))
            .foregroundStyle(Theme.Palette.muted)
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            ForEach(Array(search.hits.enumerated()), id: \.offset) { _, hit in
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(hit.line.map { "\(hit.path):\($0)" } ?? hit.path)
                        .font(Theme.Typeface.mono(.caption, weight: .semibold))
                        .foregroundStyle(Theme.Palette.accent)
                    if let text = hit.text, !text.isEmpty {
                        Text(text.trimmingCharacters(in: .whitespaces))
                            .font(Theme.Typeface.mono(.caption))
                            .foregroundStyle(Theme.Palette.foreground)
                    }
                }
                .textSelection(.enabled)
                .accessibilityElement(children: .combine)
            }
        }
        .accessibilityIdentifier("tool.hits")
        Cut(cut: search.truncated == true)
    }

    private var count: String {
        let n = search.hits.count
        guard n > 0 else { return "No matches." }
        return "\(n)\(search.truncated == true ? "+" : "") \(n == 1 ? "match" : "matches")"
    }
}

/// Monospaced text on the sunken fill, selectable.
private struct CodeBlock: View {
    let text: String
    var identifier: String?

    var body: some View {
        Text(text)
            .font(Theme.Typeface.mono(.caption))
            .foregroundStyle(Theme.Palette.foreground)
            .textSelection(.enabled)
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(Theme.Space.s)
            .background(Theme.Palette.sunken, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
            .accessibilityIdentifier(identifier ?? "")
    }
}

private struct ErrorText: View {
    let text: String

    var body: some View {
        Text(text)
            .font(Theme.Typeface.mono(.caption))
            .foregroundStyle(Theme.Palette.danger)
            .textSelection(.enabled)
            .accessibilityIdentifier("tool.error")
    }
}

/// Said under a part the daemon cut to its limit.
private struct Cut: View {
    let cut: Bool

    var body: some View {
        if cut {
            Text("Cut short: the rest is in the agent's transcript.")
                .font(.caption)
                .foregroundStyle(Theme.Palette.subtle)
        }
    }
}
