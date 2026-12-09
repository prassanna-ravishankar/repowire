import RepowireKit
import SwiftUI

/// One status line over every tab, shown only when the app is not live or the
/// last refresh failed. The data underneath stays, marked with its age. A blip
/// shorter than `grace` (a relay redeploy is about 10 s, often less) never
/// shows: the app reconnects and resyncs on its own.
struct ConnectionBanner: View {
    @Environment(AppModel.self) private var model
    @State private var shown: String?
    @State private var replacing = false
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    private static let grace: Duration = .seconds(5)

    var body: some View {
        content
            .task(id: text) {
                // A rejected key needs the human at once; anything else waits out the grace.
                if model.connection == .keyRejected {
                    shown = text
                    return
                }
                guard text != nil else {
                    shown = nil
                    return
                }
                try? await Task.sleep(for: Self.grace)
                if !Task.isCancelled { shown = text }
            }
            .animation(Theme.Motion.standard, value: shown)
    }

    @ViewBuilder private var content: some View {
        if let text = shown {
            // At the accessibility sizes the button goes under the words, which
            // keep the width; a refused key's sentence shows whole, as it is
            // the one thing to read.
            let large = dynamicTypeSize.isAccessibilitySize
            let layout =
                large
                ? AnyLayout(VStackLayout(alignment: .leading, spacing: Theme.Space.s)) : AnyLayout(HStackLayout(spacing: Theme.Space.s))
            layout {
                HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                    Image(systemName: icon)
                        .accessibilityHidden(true)
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        Text(text).lineLimit(model.connection == .keyRejected ? nil : 2)
                        if let updated = model.lastUpdated {
                            Text("Showing what loaded \(updated.formatted(.relative(presentation: .named)))")
                                .font(.caption2)
                                .foregroundStyle(Theme.Palette.muted)
                        }
                    }
                }
                if !large { Spacer(minLength: 0) }
                // A refused key won't pass on a retry: it needs a new one.
                if model.connection == .keyRejected {
                    Button("Enter a new key") { replacing = true }
                        .font(.footnote.weight(.semibold))
                        .accessibilityIdentifier("connection.replaceKey")
                } else {
                    Button("Try again") { Task { await model.refresh() } }
                        .font(.footnote.weight(.semibold))
                }
            }
            .font(.footnote.weight(.medium))
            .foregroundStyle(tint)
            .padding(.horizontal, Theme.Space.l)
            .padding(.vertical, Theme.Space.s)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(.bar)
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("connection.banner")
            .sheet(isPresented: $replacing) { ReplaceKeySheet() }
        }
    }

    private var text: String? {
        switch model.connection {
        case .live: homeOffline ?? model.unreadMachinesText ?? model.lastError
        case .connecting: model.lastUpdated == nil ? "Connecting to the relay" : nil
        case .reconnecting: "Reconnecting…"
        case .keyRejected: "The relay no longer accepts this key. It may have been rotated."
        }
    }

    /// Home is off, and the relay names what is on: say so, never pretend
    /// another machine's inbox is yours (rfcs/machines.md).
    private var homeOffline: String? {
        guard let offline = model.homeOffline else { return nil }
        // The sentence alone, as the web shows it.
        return offline.errorDescription ?? "Your home machine is offline."
    }

    private var icon: String {
        switch model.connection {
        case .live, .keyRejected: "exclamationmark.triangle"
        case .connecting, .reconnecting: "arrow.triangle.2.circlepath"
        }
    }

    private var tint: Color {
        switch model.connection {
        case .live, .keyRejected: Theme.Palette.danger
        case .connecting, .reconnecting: Theme.Palette.warning
        }
    }
}
