import RepowireKit
import SwiftUI

/// A read-only view of the agent's terminal pane (#665 step 1): the visible
/// screen in its own grid and colours. It never types. Live while the daemon
/// can stream the pane; otherwise a snapshot, refreshed when the agent does
/// something and on pull, always saying how old it is.
struct TerminalView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    let peer: Peer

    @State private var snapshot: PaneSnapshot?
    @State private var unavailable: PaneUnavailable?
    @State private var failure: String?
    @State private var live = false
    @State private var lastFetch: ContinuousClock.Instant?
    @State private var fetching = false
    @AppStorage("terminal.fontSize") private var fontSize = Double(Theme.Terminal.fontSize)
    @State private var pinchStart: Double?

    var body: some View {
        NavigationStack {
            content
                .background(Theme.Terminal.background)
                .navigationTitle("Terminal")
                .navigationBarTitleDisplayMode(.inline)
                .toolbar {
                    ToolbarItem(placement: .topBarTrailing) { Button(role: .close) { dismiss() } }
                    ToolbarItem(placement: .principal) {
                        VStack(spacing: 0) {
                            Text("\(model.name(peer)) · Terminal").font(.headline).lineLimit(1)
                            freshness.font(.caption).foregroundStyle(Theme.Palette.muted)
                        }
                        .accessibilityElement(children: .combine)
                    }
                }
                .toolbarBackground(Theme.Terminal.background, for: .navigationBar)
                .toolbarColorScheme(.dark, for: .navigationBar)
        }
        .preferredColorScheme(.dark)
        .task { await watch() }
        // Without a live stream, the agent's own activity is the cue to look again.
        .onChange(of: model.activity[peer.peerId]) {
            guard !live, unavailable == nil else { return }
            Task { await fetch() }
        }
    }

    @ViewBuilder private var content: some View {
        if let unavailable {
            ContentUnavailableView {
                Label(
                    unavailable.needsUpdate ? "Needs a laptop update" : unavailable.noPane ? "No terminal" : "Terminal unavailable",
                    systemImage: unavailable.needsUpdate ? "laptopcomputer.and.arrow.down" : "terminal")
            } description: {
                Text(unavailable.hint)
            } actions: {
                if !unavailable.noPane { Button("Try again") { Task { await fetch(force: true) } } }
            }
            .accessibilityIdentifier("terminal.unavailable")
        } else if let snapshot {
            ScrollView([.horizontal, .vertical]) {
                Text(Self.render(snapshot, size: fontSize))
                    .fixedSize()
                    .textSelection(.enabled)
                    .padding(Theme.Space.m)
                    .accessibilityIdentifier("terminal.screen")
            }
            // The newest output is at the bottom: start there and stay there.
            .defaultScrollAnchor(.bottomLeading)
            .defaultScrollAnchor(.bottomLeading, for: .sizeChanges)
            .refreshable { await fetch(force: true) }
            .simultaneousGesture(
                MagnifyGesture()
                    .onChanged { value in
                        let start = pinchStart ?? fontSize
                        pinchStart = start
                        fontSize = min(
                            max(start * value.magnification, Theme.Terminal.fontRange.lowerBound), Theme.Terminal.fontRange.upperBound)
                    }
                    .onEnded { _ in pinchStart = nil }
            )
        } else if let failure {
            ContentUnavailableView {
                Label("Couldn't load the terminal", systemImage: "exclamationmark.triangle")
            } description: {
                Text(failure)
            } actions: {
                Button("Try again") { Task { await fetch(force: true) } }
            }
        } else {
            ProgressView().tint(Theme.Terminal.foreground).frame(maxWidth: .infinity, maxHeight: .infinity)
        }
    }

    /// "Live", or how old the snapshot is: a snapshot is never mistaken for live.
    private var freshness: some View {
        TimelineView(.periodic(from: .now, by: 1)) { context in
            if let date = snapshot?.date {
                let age = max(0, Int(context.date.timeIntervalSince(date)))
                Text(live ? "Live" : age < 2 ? "Just now" : "As of \(Self.age(age)) ago")
            } else {
                Text(" ")
            }
        }
    }

    /// The live stream first; a relay that cannot carry it yet (or an older
    /// daemon) falls back to snapshots.
    private func watch() async {
        do {
            for try await frame in model.paneStream(for: peer) {
                snapshot = frame
                unavailable = nil
                live = true
            }
            live = false
        } catch let error as PaneUnavailable {
            live = false
            unavailable = error
            return
        } catch is CancellationError {
            return
        } catch {
            live = false
        }
        await fetch(force: true)
    }

    /// One snapshot: at most one in flight, and none within 2 s of the last
    /// unless asked for (open, pull, retry).
    private func fetch(force: Bool = false) async {
        guard !fetching else { return }
        if !force, let lastFetch, ContinuousClock.now - lastFetch < .seconds(2) { return }
        fetching = true
        lastFetch = .now
        defer { fetching = false }
        do {
            snapshot = try await model.pane(for: peer)
            unavailable = nil
            failure = nil
        } catch let error as PaneUnavailable where error.code == "pane_changed" {
            // The pane's occupant changed mid-read; the next read proves it again.
            try? await Task.sleep(for: .milliseconds(500))
            if let again = try? await model.pane(for: peer) { snapshot = again } else { unavailable = error }
        } catch let error as PaneUnavailable {
            unavailable = error
        } catch {
            failure = (error as? MeshError)?.errorDescription ?? error.localizedDescription
        }
    }

    static func age(_ seconds: Int) -> String {
        seconds < 60 ? "\(seconds)s" : seconds < 3600 ? "\(seconds / 60) min" : "\(seconds / 3600) h"
    }

    /// The screen as styled text: the daemon's rows, SGR colours mapped to the
    /// terminal palette, bold and dim as weights, inverse swapping colours.
    static func render(_ snapshot: PaneSnapshot, size: Double) -> AttributedString {
        var out = AttributedString()
        for run in SGR.runs(snapshot.text) {
            var piece = AttributedString(run.text)
            let style = run.style
            var foreground = style.foreground.map(Theme.Terminal.colour) ?? Theme.Terminal.foreground
            var background = style.background.map(Theme.Terminal.colour)
            if style.inverse {
                let swap = background ?? Theme.Terminal.background
                background = foreground
                foreground = swap
            }
            piece.foregroundColor = style.dim ? foreground.opacity(0.6) : foreground
            if let background { piece.backgroundColor = background }
            piece.font = .system(size: size, weight: style.bold ? .bold : .regular, design: .monospaced)
            if style.italic { piece.font = piece.font?.italic() }
            if style.underline { piece.underlineStyle = .single }
            out += piece
        }
        return out
    }
}
