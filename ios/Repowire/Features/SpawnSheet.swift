import RepowireKit
import SwiftUI

/// Starts an agent (rfcs/machines.md, the web's spawn picker): pick the
/// machine, then a runtime it has, then a folder it allows. The machine's own
/// `POST /spawn` does it, reached through the relay with the machine's name.
struct SpawnSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var machineId: String?
    @State private var config: SpawnConfig?
    @State private var loading = false
    @State private var backend = ""
    @State private var profile = ""
    @State private var path = ""
    @State private var circle = ""
    @State private var starting = false
    @State private var started: String?
    @State private var error: String?

    private var machine: Machine? { model.spawnMachines.first { $0.id == machineId } }
    private var trimmedCircle: String { circle.trimmingCharacters(in: .whitespaces) }
    /// A daemon that says `default_circle` needs a circle: it suggests one,
    /// and when it can't (empty), you name one. One too old to say decides
    /// itself, so the field may stay empty and no circle is sent.
    private var needsCircle: Bool { config?.defaultCircle != nil }
    private var canStart: Bool {
        machine != nil && !backend.isEmpty && !path.trimmingCharacters(in: .whitespaces).isEmpty
            && (!needsCircle || !trimmedCircle.isEmpty) && !starting
    }

    var body: some View {
        NavigationStack {
            Form {
                if let started {
                    Section {
                        Label(started, systemImage: "checkmark.circle")
                            .accessibilityIdentifier("spawn.outcome")
                    }
                } else {
                    Section("Machine") {
                        Picker("Machine", selection: $machineId) {
                            ForEach(model.spawnMachines) { machine in
                                Text(machine.isHome && model.showsMachines ? "\(machine.id) (home)" : machine.id).tag(Optional(machine.id))
                            }
                        }
                        .accessibilityIdentifier("spawn.machine")
                    }
                    if loading {
                        Section { ProgressView() }
                    } else if let config {
                        runtime(config)
                    }
                    if let error {
                        Section { Text(error).foregroundStyle(Theme.Palette.danger).font(.footnote) }
                    }
                }
            }
            .navigationTitle("New agent")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                if started == nil {
                    ToolbarItem(placement: .cancellationAction) { Button("Cancel") { dismiss() } }
                    ToolbarItem(placement: .confirmationAction) {
                        Button(starting ? "Starting…" : "Start") { Task { await start() } }
                            .disabled(!canStart)
                            .accessibilityIdentifier("spawn.start")
                    }
                } else {
                    ToolbarItem(placement: .confirmationAction) { Button("Done") { dismiss() } }
                }
            }
            .sensoryFeedback(.success, trigger: started) { _, new in new != nil }
        }
        .onAppear { if machineId == nil { machineId = (model.spawnMachines.first(where: \.isHome) ?? model.spawnMachines.first)?.id } }
        .task(id: machineId) { await load() }
        .accessibilityIdentifier("spawn.sheet")
    }

    @ViewBuilder private func runtime(_ config: SpawnConfig) -> some View {
        if config.enabled == false || config.backends.isEmpty {
            Section {
                // The web's words.
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    // Named unless it is the machine requests land on, as on the web.
                    Text(machine?.isHome == false ? "Spawn is disabled on \(machine?.id ?? "")." : "Spawn is disabled.")
                    Text("Set daemon.spawn.commands and daemon.spawn.allowed_paths in ~/.repowire/config.yaml")
                        .font(Theme.Typeface.mono(.caption))
                }
                .font(.footnote)
                .foregroundStyle(Theme.Palette.muted)
                .accessibilityIdentifier("spawn.disabled")
            }
        } else {
            Section("Runtime") {
                Picker("Runtime", selection: $backend) {
                    ForEach(config.backends, id: \.self) { Text($0).tag($0) }
                }
                .accessibilityIdentifier("spawn.backend")
                if !config.profiles(backend).isEmpty {
                    Picker("Profile", selection: $profile) {
                        Text("None").tag("")
                        ForEach(config.profiles(backend), id: \.self) { Text($0).tag($0) }
                    }
                }
            }
            Section {
                TextField("~/src/project", text: $path)
                    .font(Theme.Typeface.mono(.body))
                    .textInputAutocapitalization(.never)
                    .autocorrectionDisabled()
                    .accessibilityIdentifier("spawn.path")
                ForEach(config.allowedPaths ?? [], id: \.self) { allowed in
                    Button(allowed) { path = allowed }
                        .font(Theme.Typeface.mono(.footnote))
                }
            } header: {
                Text("Folder")
            } footer: {
                if let allowed = config.allowedPaths, !allowed.isEmpty { Text("This machine allows folders under these.") }
            }
            Section {
                // As the web words it: an old daemon (no default_circle) picks.
                TextField(config.defaultCircle == nil ? "the machine's default" : "name a circle", text: $circle)
                    .textInputAutocapitalization(.never)
                    .autocorrectionDisabled()
                    .accessibilityIdentifier("spawn.circle")
            } header: {
                Text("Circle")
            } footer: {
                if config.defaultCircle?.isEmpty == true {
                    Text("Name the circle its team works in.")
                }
            }
        }
    }

    private func load() async {
        guard let machine else { return }
        loading = true
        defer { loading = false }
        do {
            let loaded = try await model.spawnConfig(machine)
            config = loaded
            if !loaded.backends.contains(backend) { backend = loaded.backends.first ?? "" }
            // The machine's own default circle, which you can change.
            if circle.isEmpty, let suggested = loaded.defaultCircle, !suggested.isEmpty { circle = suggested }
            profile = ""
            error = nil
        } catch {
            config = nil
            self.error = (error as? LocalizedError)?.errorDescription ?? error.localizedDescription
        }
    }

    private func start() async {
        guard let machine else { return }
        starting = true
        defer { starting = false }
        do {
            let request = SpawnRequest(
                path: path.trimmingCharacters(in: .whitespaces), backend: backend, profile: profile.isEmpty ? nil : profile,
                circle: trimmedCircle.isEmpty ? nil : trimmedCircle)
            let name = try await model.spawn(request, on: machine)
            let on = model.showsMachines ? " on \(machine.id)" : ""
            started = "Started \(name ?? "an agent")\(on). It shows in Agents once it connects."
            error = nil
        } catch {
            self.error = (error as? LocalizedError)?.errorDescription ?? error.localizedDescription
        }
    }
}
