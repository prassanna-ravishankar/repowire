import RepowireKit
import SwiftUI

/// An agent's tmux pane, read only (#665): the screen as the terminal has it,
/// never reflowed. Live while the view is on screen and the app is active,
/// else the last screen with its age. Nothing is kept: no disk cache, and a
/// cover over it whenever the app is not active, so the app switcher's
/// snapshot shows no screen.
struct TerminalView: View {
    let peer: Peer
    @Environment(AppModel.self) private var model
    @Environment(\.scenePhase) private var scenePhase
    @State private var capture: PaneCapture?
    @State private var rows: [AttributedString] = []
    /// Each row as VoiceOver reads it; nil skips a frame-only row.
    @State private var spoken: [String?] = []
    @State private var live = false
    @State private var refusal: PaneRefusal?
    @State private var failure: String?
    /// The grid's point size once pinched or fitted; nil opens it readable.
    @State private var size: CGFloat?
    /// The smallest size it opens at: the caption size, so it follows
    /// Dynamic Type. Fitting 80 columns to a phone drew about 7 pt (#1180);
    /// a wider pane scrolls sideways instead, and Fit to width is a tap away.
    @ScaledMetric(relativeTo: .caption2) private var readable: CGFloat = 11
    @State private var pinch: CGFloat = 1
    @State private var width: CGFloat = 0
    @State private var viewport: CGSize = .zero

    private static let sizes: ClosedRange<CGFloat> = 4...40

    var body: some View {
        VStack(spacing: 0) {
            status
            if let refusal {
                ContentUnavailableView {
                    Label("No screen to show", systemImage: "terminal")
                } description: {
                    Text(refusal.hint)
                }
            } else if let failure, capture == nil {
                ContentUnavailableView {
                    Label("Could not read the pane", systemImage: "terminal")
                } description: {
                    Text(failure)
                }
            } else {
                grid
            }
        }
        .background(Theme.Terminal.background)
        .overlay {
            if scenePhase != .active {
                Theme.Palette.page.ignoresSafeArea()
                    .overlay { Image(systemName: "eye.slash").font(.largeTitle).foregroundStyle(Theme.Palette.subtle) }
                    .accessibilityIdentifier("terminal.cover")
            }
        }
        .navigationTitle("Terminal")
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            ToolbarItem(placement: .topBarTrailing) {
                Button("Fit to width", systemImage: "arrow.left.and.right.square") { zoom(to: fitSize) }
                    .disabled(capture == nil || drawnSize == fitSize)
            }
        }
        .onGeometryChange(for: CGFloat.self, of: \.size.width) { width = $0 }
        .onChange(of: drawKey) { draw() }
        // Streams only while this view is on screen and the app is active.
        .task(id: scenePhase == .active) {
            guard scenePhase == .active else {
                live = false
                return
            }
            await watch()
        }
    }

    // MARK: Status

    private var status: some View {
        HStack(spacing: Theme.Space.s) {
            if live {
                Label("Live", systemImage: "circle.fill")
                    .labelStyle(StatusLabel())
                    .foregroundStyle(Theme.Palette.success)
            } else if let date = capture?.capturedDate {
                TimelineView(.periodic(from: .now, by: 1)) { context in
                    Text("As of \(date.ago(relativeTo: context.date))")
                }
                .foregroundStyle(Theme.Palette.muted)
            }
            Spacer(minLength: Theme.Space.s)
            if let hidden = capture?.redacted, hidden > 0 {
                Label(hidden == 1 ? "1 value hidden" : "\(hidden) values hidden", systemImage: "eye.slash")
                    .labelStyle(StatusLabel())
                    .foregroundStyle(Theme.Palette.muted)
                    .accessibilityIdentifier("terminal.hidden")
            }
        }
        .font(.footnote)
        // Compact at every size, so the screen keeps the room: VoiceOver
        // reads it all the same.
        .dynamicTypeSize(...DynamicTypeSize.xxLarge)
        .padding(.horizontal, Theme.Space.l)
        .padding(.vertical, Theme.Space.s)
        .background(Theme.Palette.page)
        .accessibilityElement(children: .combine)
        .accessibilityAddTraits(.isHeader)
        .accessibilityIdentifier("terminal.status")
    }

    // MARK: Grid

    private var grid: some View {
        ScrollView([.horizontal, .vertical]) {
            VStack(alignment: .leading, spacing: 0) {
                ForEach(rows.indices, id: \.self) { index in
                    Text(rows[index])
                        .lineLimit(1)
                        .fixedSize()
                        .accessibilityLabel(spoken[index] ?? "")
                        .accessibilityHidden(spoken[index] == nil)
                }
            }
            .scaleEffect(pinch, anchor: .topLeading)
            .padding(Theme.Space.s)
            .privacySensitive()
            // A screen smaller than the view starts at its top left, as on
            // the terminal, not in the middle.
            .frame(minWidth: viewport.width, minHeight: viewport.height, alignment: .topLeading)
        }
        .onGeometryChange(for: CGSize.self, of: \.size) { viewport = $0 }
        .accessibilityIdentifier("terminal.grid")
        .refreshable { await read() }
        .simultaneousGesture(
            MagnifyGesture()
                .onChanged { pinch = $0.magnification }
                .onEnded { value in
                    pinch = 1
                    zoom(to: drawnSize * value.magnification)
                })
    }

    private var drawKey: [AnyHashable] { [capture?.capturedAt, capture?.text, size, width, readable] }

    private var drawnSize: CGFloat {
        size ?? min(max(fitSize, readable), Self.sizes.upperBound)
    }

    /// Fit to width: the size at which the pane's columns fill the view.
    private var fitSize: CGFloat {
        guard let capture, capture.cols > 0, width > 0 else { return 12 }
        let perPoint = Theme.Typeface.terminalWidth(of: "M", size: 10) / 10
        let room = width - 2 * Theme.Space.s
        return min(max(room / (CGFloat(capture.cols) * perPoint), Self.sizes.lowerBound), 16)
    }

    private func zoom(to size: CGFloat) {
        self.size = min(max(size, Self.sizes.lowerBound), Self.sizes.upperBound)
    }

    private func draw() {
        guard let capture else {
            rows = []
            spoken = []
            return
        }
        rows = TerminalRows.styled(capture.screen, size: drawnSize)
        spoken = capture.screen.lines.map { TerminalScreen.spoken(String($0.characters)) }
    }

    // MARK: Transport

    /// The stream while it lasts; the snapshot once it ends or is refused for
    /// room (`too_many_viewers`). `pane_changed` retries once on its own.
    private func watch() async {
        var retried = false
        while !Task.isCancelled {
            do {
                for try await frame in model.paneStream(of: peer) {
                    show(frame)
                    live = true
                }
            } catch let refused as PaneRefusal where refused.error != "too_many_viewers" {
                live = false
                if refused.error == "pane_changed", !retried {
                    retried = true
                    continue
                }
                refusal = refused
                return
            } catch {}
            live = false
            guard !Task.isCancelled else { return }
            await read()
            return
        }
    }

    private func read() async {
        do {
            show(try await model.pane(of: peer))
        } catch let refused as PaneRefusal {
            refusal = refused
        } catch {
            failure = error.localizedDescription
        }
    }

    private func show(_ frame: PaneCapture) {
        capture = frame
        refusal = nil
        failure = nil
        draw()
    }
}

/// A status line's icon, small beside its words.
private struct StatusLabel: LabelStyle {
    func makeBody(configuration: Configuration) -> some View {
        HStack(spacing: Theme.Space.xs) {
            configuration.icon.imageScale(.small)
            configuration.title
        }
    }
}

/// A pane's rows in the theme's colours, each character padded to whole
/// cells, so the grid keeps the terminal's columns whatever font draws it.
enum TerminalRows {
    static func styled(_ screen: TerminalScreen, size: CGFloat) -> [AttributedString] {
        let cell = Theme.Typeface.terminalWidth(of: "M", size: size)
        var widths: [Character: CGFloat] = [:]
        return screen.lines.map { line in
            var row = AttributedString()
            for run in line.runs {
                var piece = AttributedString(line[run.range].characters)
                apply(run[TerminalStyleAttribute.self] ?? .plain, to: &piece, size: size)
                for index in piece.characters.indices where !piece.characters[index].isASCII {
                    let character = piece.characters[index]
                    let drawn = widths[character] ?? Theme.Typeface.terminalWidth(of: String(character), size: size)
                    widths[character] = drawn
                    let next = piece.characters.index(after: index)
                    piece[index..<next].kern = CGFloat(TerminalScreen.cells(character)) * cell - drawn
                }
                row.append(piece)
            }
            return row
        }
    }

    private static func apply(_ style: TerminalStyle, to piece: inout AttributedString, size: CGFloat) {
        var foreground = style.foreground.map(Theme.Terminal.color) ?? Theme.Terminal.foreground
        var background = style.background.map(Theme.Terminal.color)
        if style.inverse {
            (foreground, background) = (background ?? Theme.Terminal.background, foreground)
        }
        if style.dim { foreground = foreground.opacity(0.6) }
        if style.conceal { foreground = background ?? Theme.Terminal.background }
        piece.foregroundColor = foreground
        piece.backgroundColor = background
        piece.font = Theme.Typeface.terminal(size: size, bold: style.bold, italic: style.italic)
        if style.underline { piece.underlineStyle = .single }
        if style.strikethrough { piece.strikethroughStyle = .single }
    }
}
