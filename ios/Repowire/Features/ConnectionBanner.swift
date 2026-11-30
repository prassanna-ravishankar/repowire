import RepowireKit
import SwiftUI

/// One status line over every tab, shown only when the app is not live or the
/// last refresh failed. The data underneath stays, marked with its age.
struct ConnectionBanner: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        if let text {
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
                Button("Retry") { Task { await model.refresh() } }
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
        case .live: model.lastError
        case .connecting: model.lastUpdated == nil ? "Connecting to the relay" : nil
        case .reconnecting(let seconds): "Connection lost. Retrying in \(seconds)s."
        case .failed(let message): message
        }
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
