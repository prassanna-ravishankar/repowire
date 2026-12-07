import SwiftUI

/// Two views of one agent, as on the web: Simplified is the conversation
/// (Chat), Expanded its work as a tree (the agent screen). Each screen shows
/// the switch on its own view; picking the other opens that screen on the
/// same agent.
struct ViewSwitch: View {
    nonisolated enum Mode: String, CaseIterable, Identifiable {
        case simplified = "Simplified"
        case expanded = "Expanded"

        var id: Self { self }
    }

    let current: Mode
    let open: (Mode) -> Void

    var body: some View {
        Picker(
            "View",
            selection: Binding(get: { current }, set: { if $0 != current { open($0) } })
        ) {
            ForEach(Mode.allCases) { mode in
                Text(mode.rawValue).tag(mode).accessibilityIdentifier("view.\(mode)")
            }
        }
        .pickerStyle(.segmented)
        .fixedSize()
        .padding(.horizontal, Theme.Space.l)
        .padding(.vertical, Theme.Space.xs)
        .frame(maxWidth: .infinity)
        .accessibilityIdentifier("view.switch")
    }
}
