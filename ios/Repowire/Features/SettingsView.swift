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
                    row("Relay", value: host)
                    HStack {
                        Text("Status")
                        Spacer()
                        StatusDot(status: model.connection == .live ? .online : .busy)
                        Text(connectionLabel)
                            .foregroundStyle(Theme.Palette.muted)
                    }
                    .accessibilityElement(children: .combine)
                    if let updated = model.lastUpdated {
                        HStack {
                            Text("Updated")
                            Spacer()
                            Text(updated, format: .relative(presentation: .named))
                                .foregroundStyle(Theme.Palette.muted)
                        }
                    }
                    row("Agents", value: "\(model.listedPeers.count)")
                }

                if model.orchestratorCandidates.count > 1 {
                    Section {
                        Picker(
                            "Orchestrator",
                            selection: Binding(get: { model.orchestrator?.peerId }, set: { model.chosenOrchestratorId = $0 })
                        ) {
                            ForEach(model.orchestratorCandidates) { peer in
                                Text(peer.label).tag(Optional(peer.peerId))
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
                        .accessibilityIdentifier("settings.notifications")
                    }
                } header: {
                    Text("Notifications")
                } footer: {
                    Text("Approvals and questions for you arrive as notifications you can answer from the lock screen.")
                }

                Section("About") {
                    row("Version", value: Self.version)
                    Link("Documentation", destination: Links.docs)
                    Link("Source on GitHub", destination: Links.github)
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
                ToolbarItem(placement: .confirmationAction) { Button("Done") { dismiss() } }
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

    private func row(_ title: String, value: String) -> some View {
        HStack {
            Text(title)
            Spacer()
            Text(value)
                .foregroundStyle(Theme.Palette.muted)
                .textSelection(.enabled)
        }
        .accessibilityElement(children: .combine)
    }
}
