import RepowireKit
import SwiftUI
import UserNotifications

/// The Settings sheet: pairing (the relay and its key), your machines,
/// notifications, which orchestrator is yours, and the version. A new key
/// replaces the old one in place; disconnecting asks first.
struct SettingsView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var notifications: UNAuthorizationStatus = .notDetermined
    @State private var confirmSignOut = false
    @State private var replacing = false

    var body: some View {
        NavigationStack {
            List {
                Section("Pairing") {
                    LabeledContent("Relay") { ExactText(host) }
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

                if !model.machines.isEmpty {
                    Section {
                        ForEach(model.machines, id: \.id) { machine in
                            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                ExactText(machine.isHome ? "\(machine.id) (home)" : machine.id)
                                ExactText(details(machine)).font(.footnote).foregroundStyle(Theme.Palette.muted)
                            }
                            .accessibilityElement(children: .combine)
                            .accessibilityIdentifier("settings.machine.\(machine.id)")
                        }
                    } header: {
                        Text("Machines")
                    } footer: {
                        if let unread = model.unreadMachinesText { Text(unread) }
                    }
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
                        Text("Chat opens on this orchestrator.")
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
                    Button("Replace key") { replacing = true }
                        .foregroundStyle(Theme.Palette.accent)
                        .accessibilityIdentifier("settings.replaceKey")
                    // The role alone draws in pageBackground's foreground, not red.
                    Button("Disconnect", role: .destructive) { confirmSignOut = true }
                        .foregroundStyle(Theme.Palette.danger)
                        .accessibilityIdentifier("settings.disconnect")
                } footer: {
                    Text(
                        "Replace key takes a new key for this relay and keeps your conversations and notifications. "
                            + "Disconnect removes the key from this phone. Your daemon and agents keep running.")
                }
            }
            .listStyle(.insetGrouped)
            .accessibilityIdentifier("list.settings")
            .pageBackground()
            .navigationTitle("Settings")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) { Button(role: .close) { dismiss() } }
            }
            .task { notifications = await Notifications.status() }
            .sheet(isPresented: $replacing) { ReplaceKeySheet() }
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

    /// "daemon · v0.24.1 · spawns Claude Code, Codex"
    private func details(_ machine: Machine) -> String {
        let agents = model.peers.filter { model.machineName($0) == machine.id && $0.status != .offline }.count
        let spawns = (machine.backends ?? []).isEmpty ? nil : "spawns \((machine.backends ?? []).map(Runtime.name).joined(separator: ", "))"
        return [machine.kind, machine.version.map { "v\($0)" }, "\(agents) \(agents == 1 ? "agent" : "agents")", spawns]
            .compactMap(\.self).joined(separator: " · ")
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
        case .keyRejected: "Key not accepted"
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
