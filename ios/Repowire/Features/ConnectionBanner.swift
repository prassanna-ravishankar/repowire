import RepowireKit
import SwiftUI

/// One status line over every tab, shown only when the app is not live or the
/// last refresh failed. The data underneath stays, marked with its age. A blip
/// shorter than `grace` (a relay redeploy is about 10 s, often less) never
/// shows: the app reconnects and resyncs on its own.
struct ConnectionBanner: View {
    @Environment(AppModel.self) private var model
    @State private var shown: String?

    private static let grace: Duration = .seconds(5)

    var body: some View {
        content
            .task(id: text) {
                // A rejected key needs the human at once; anything else waits out the grace.
                if case .failed = model.connection {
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
            HStack(spacing: Theme.Space.s) {
                Image(systemName: icon)
                    .accessibilityHidden(true)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(text).lineLimit(2)
                    if let updated = model.lastUpdated {
                        Text("Showing what loaded \(updated.formatted(.relative(presentation: .named)))")
                            .font(.caption2)
                            .foregroundStyle(Theme.Palette.muted)
                    }
                }
                Spacer(minLength: 0)
                Button("Try again") { Task { await model.refresh() } }
                    .font(.footnote.weight(.semibold))
            }
            .font(.footnote.weight(.medium))
            .foregroundStyle(tint)
            .padding(.horizontal, Theme.Space.l)
            .padding(.vertical, Theme.Space.s)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(.bar)
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("connection.banner")
        }
    }

    private var text: String? {
        switch model.connection {
        case .live: homeOffline ?? model.unreadMachinesText ?? model.lastError
        case .connecting: model.lastUpdated == nil ? "Connecting to the relay" : nil
        case .reconnecting: "Reconnecting…"
        case .failed(let message): message
        }
    }

    /// Home is off, and the relay names what is on: say so, never pretend
    /// another machine's inbox is yours (rfcs/machines.md).
    private var homeOffline: String? {
        guard let offline = model.homeOffline else { return nil }
        let said = offline.errorDescription ?? "Your home machine is offline."
        let online = offline.machines.map(\.id)
        return online.isEmpty ? said : "\(said) Online: \(online.formatted(.list(type: .and)))."
    }

    private var icon: String {
        switch model.connection {
        case .live, .failed: "exclamationmark.triangle"
        case .connecting, .reconnecting: "arrow.triangle.2.circlepath"
        }
    }

    private var tint: Color {
        switch model.connection {
        case .live, .failed: Theme.Palette.danger
        case .connecting, .reconnecting: Theme.Palette.warning
        }
    }
}
