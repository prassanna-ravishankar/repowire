import SwiftUI

/// Two views of one agent, as on the web: Simplified is the conversation
/// (Chat), Expanded its work as a tree (the agent screen). Each screen shows
/// the switch on its own view; picking the other opens that screen on the
/// same agent. Upright it is a row under the title; on its side (compact
/// height) it sits in the navigation bar instead, as Phone's Recents does
/// with its own switch, so the header ends with the bar (#1195).
struct ViewSwitch: View {
    nonisolated enum Mode: String, CaseIterable, Identifiable {
        case simplified = "Simplified"
        case expanded = "Expanded"

        var id: Self { self }
    }

    let current: Mode
    /// In the navigation bar: no row of its own around it.
    var inBar = false
    let open: (Mode) -> Void

    var body: some View {
        if inBar {
            picker
        } else {
            picker
                .padding(.horizontal, Theme.Space.l)
                .padding(.vertical, Theme.Space.xs)
                .frame(maxWidth: .infinity)
        }
    }

    private var picker: some View {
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
        .accessibilityIdentifier("view.switch")
    }
}
