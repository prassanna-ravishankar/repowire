import RepowireKit
import SwiftUI

/// Navigation value for an agent: a peer_id, never a name.
nonisolated struct AgentLink: Hashable {
    let peerId: String
}

/// One agent: who it is and where it runs, and a way to message it.
struct AgentView: View {
    @Environment(AppModel.self) private var model
    let peerId: String

    private var peer: Peer? { model.peer(id: peerId) }

    var body: some View {
        Group {
            if let peer {
                content(peer)
            } else {
                ContentUnavailableView {
                    Label("Agent not connected", systemImage: "bolt.horizontal.circle")
                } description: {
                    Text("This agent left the mesh.")
                }
            }
        }
        .pageBackground()
        .navigationBarTitleDisplayMode(.inline)
    }

    private func content(_ peer: Peer) -> some View {
        List {
            Section {
                LabeledContent("Status") {
                    HStack(spacing: Theme.Space.xs) {
                        PeerActivity(peer: peer)
                        Text(peer.activityLabel)
                    }
                }
                if let focus = peer.description {
                    LabeledContent("Focus") { Text(focus).multilineTextAlignment(.trailing) }
                }
            }
            Section {
                if let id = model.machineName(peer) {
                    let machine = model.machines.first { $0.id == id }
                    LabeledContent("Machine", value: machine?.isHome == true ? "\(id) (home)" : id)
                        .accessibilityIdentifier("info.machine")
                }
                if let path = peer.path {
                    LabeledContent("Folder") { Text(path).font(Theme.Typeface.mono(.footnote)).textSelection(.enabled) }
                }
                if let circle = peer.circle {
                    LabeledContent(
                        "Circle", value: peer.circleShared == false ? "\(CircleGroup(circle: circle).title), local only" : circle)
                }
                if let backend = peer.backend { LabeledContent("Runtime", value: backend) }
                if let runtimeModel = peer.model { LabeledContent("Model", value: runtimeModel) }
                LabeledContent("Address") {
                    Text(peer.address ?? "@\(peer.wireName)").font(Theme.Typeface.mono(.footnote)).textSelection(.enabled)
                }
            }
        }
        .navigationTitle(model.name(peer))
        .toolbar {
            ToolbarItem(placement: .topBarTrailing) {
                Button("Message", systemImage: "bubble.left") { model.showChat(model.conversationKey(peer)) }
                    .labelStyle(.titleAndIcon)
                    .accessibilityIdentifier("agent.message")
            }
        }
    }
}
