import RepowireKit
import SwiftUI
import UserNotifications

/// A sheet from Home: the connection, notifications, which orchestrator is
/// yours, and the version. Disconnecting asks first.
struct SettingsView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var notifications: UNAuthorizationStatus = .notDetermined
    @State private var confirmSignOut = false

    var body: some View {
        NavigationStack {
            List {
                Section("Connection") {
                    LabeledContent("Relay", value: host)
                    LabeledContent("Status") {
                        HStack(spacing: Theme.Space.s) {
                            StatusDot(status: model.connection == .live ? .online : .busy)
                            Text(connectionLabel)
                        }
                    }
                    if let updated = model.lastUpdated {
                        LabeledContent("Updated") { Text(updated, format: .relative(presentation: .named)) }
                    }
                    LabeledContent("Agents", value: "\(model.listedPeers.count)")
                }

                if model.orchestratorCandidates.count > 1 {
                    Section {
                        Picker(
                            "Orchestrator",
                            selection: Binding(get: { model.orchestrator?.peerId }, set: { model.chosenOrchestratorId = $0 })
                        ) {
                            ForEach(model.orchestratorCandidates) { peer in
                                Text(model.name(peer)).tag(Optional(peer.peerId))
                            }
                        }
                    } footer: {
                        Text("Home shows this orchestrator's conversation.")
                    }
                }

                Section {
                    switch notifications {
                    case .authorized, .provisional, .ephemeral:
                        Label("Notifications are on", systemImage: "bell.badge")
                    case .denied:
                        Button("Turn on in iOS Settings", systemImage: "bell.slash") {
                            if let url = URL(string: UIApplication.openNotificationSettingsURLString) { UIApplication.shared.open(url) }
                        }
                    default:
                        Button("Turn on notifications", systemImage: "bell") {
                            Task {
                                _ = await Notifications.enable()
                                notifications = await Notifications.status()
                            }
                        }
                        .foregroundStyle(Theme.Palette.accent)
                        .accessibilityIdentifier("settings.notifications")
                    }
                } header: {
                    Text("Notifications")
                } footer: {
                    Text("Approvals and questions for you arrive as notifications you can answer from the lock screen.")
                }

                Section("About") {
                    LabeledContent("Version", value: Self.version)
                    OutboundLink(title: "Documentation", url: Links.docs)
                    OutboundLink(title: "Source on GitHub", url: Links.github)
                }

                Section {
                    Button("Disconnect", role: .destructive) { confirmSignOut = true }
                        .accessibilityIdentifier("settings.disconnect")
                } footer: {
                    Text("Removes the relay key from this phone. Your daemon and agents keep running.")
                }
            }
            .listStyle(.insetGrouped)
            .pageBackground()
            .navigationTitle("Settings")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) { Button(role: .close) { dismiss() } }
            }
            .task { notifications = await Notifications.status() }
            .confirmationDialog("Disconnect from the relay?", isPresented: $confirmSignOut, titleVisibility: .visible) {
                Button("Disconnect", role: .destructive) {
                    dismiss()
                    model.signOut()
                }
            }
        }
    }

    static var version: String {
        let info = Bundle.main.infoDictionary
        let short = info?["CFBundleShortVersionString"] as? String ?? "?"
        let build = info?["CFBundleVersion"] as? String ?? "?"
        return "\(short) (\(build))"
    }

    private var host: String {
        if case .connected(let host) = model.phase { return host }
        return "None"
    }

    private var connectionLabel: String {
        switch model.connection {
        case .live: "Live"
        case .connecting: "Connecting"
        case .reconnecting: "Reconnecting"
        case .failed: "Failed"
        }
    }

}

/// A link that leaves the app, marked the way Settings marks one.
private struct OutboundLink: View {
    let title: String
    let url: URL

    var body: some View {
        Link(destination: url) {
            HStack {
                Text(title).foregroundStyle(Theme.Palette.foreground)
                Spacer()
                Image(systemName: "arrow.up.right").font(.footnote).foregroundStyle(Theme.Palette.muted)
            }
        }
    }
}
