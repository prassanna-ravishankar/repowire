import RepowireKit
import SwiftUI

/// The Chat's title: who you are talking to and how they are, and whether
/// anyone else needs you. A tap opens the switcher.
struct SwitcherTitle: View {
    @Environment(AppModel.self) private var model
    let key: String?
    /// Open asks for you in other conversations.
    let elsewhere: Int
    /// Unread in other conversations.
    let unread: Int
    let action: () -> Void

    private var peer: Peer? { key.flatMap(model.peer(id:)) }

    var body: some View {
        Button(action: action) {
            HStack(spacing: Theme.Space.s) {
                VStack(spacing: 0) {
                    HStack(spacing: Theme.Space.xs) {
                        ExactText(key.map(model.name(key:)) ?? "No orchestrator")
                            .font(.headline)
                            .lineLimit(1)
                        Image(systemName: "chevron.down")
                            .font(.caption2.weight(.bold))
                            .foregroundStyle(Theme.Palette.muted)
                    }
                    if let peer {
                        HStack(spacing: Theme.Space.xs) {
                            PeerActivity(peer: peer)
                            Text(subtitle(peer))
                        }
                        .font(.caption2)
                        .foregroundStyle(Theme.Palette.muted)
                        .lineLimit(1)
                    }
                }
                if elsewhere > 0 {
                    CountBadge(count: elsewhere, style: .needsYou)
                } else if unread > 0 {
                    CountBadge(count: unread, style: .unread)
                }
            }
            .padding(.horizontal, Theme.Space.s)
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityLabel("Talking to \(key.map(model.name(key:)) ?? "no one")")
        .accessibilityValue(
            [elsewhere > 0 ? "\(elsewhere) need you elsewhere" : nil, unread > 0 ? "\(unread) unread elsewhere" : nil]
                .compactMap(\.self).joined(separator: ", ")
        )
        .accessibilityHint("Switches agent")
        .accessibilityIdentifier("chat.switcher")
    }

    private func subtitle(_ peer: Peer) -> String {
        if peer.status == .offline, let seen = peer.lastSeenDate { return "Last seen \(seen.ago())" }
        guard model.showsMachines, let machine = model.machineName(peer) else { return peer.activityLabel }
        return "\(peer.activityLabel) · \(machine)"
    }
}

/// Every conversation you can switch to: who needs you first, each row with
/// its open asks and unread, the same counts the web shows.
struct AgentSwitcher: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    let selected: String?
    let pick: (String?) -> Void

    var body: some View {
        NavigationStack {
            List {
                ForEach(model.switcherKeys, id: \.self) { key in
                    Button {
                        // The orchestrator is the default: picking it follows whichever one is current.
                        pick(model.peer(id: key)?.peerId == model.orchestrator?.peerId ? nil : key)
                    } label: {
                        SwitcherRow(key: key, selected: key == selected)
                    }
                    .buttonStyle(.plain)
                    .listRowBackground(Theme.Palette.surface)
                    .accessibilityIdentifier("switcher.\(model.peer(id: key)?.name ?? model.conversation(key)?.displayName ?? key)")
                }
            }
            .listStyle(.plain)
            .accessibilityIdentifier("list.switcher")
            .pageBackground()
            .navigationTitle("Talk to")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) { Button(role: .close) { dismiss() } }
            }
        }
        .presentationDetents([.medium, .large])
    }
}

private struct SwitcherRow: View {
    @Environment(AppModel.self) private var model
    let key: String
    let selected: Bool

    private var peer: Peer? { model.peer(id: key) }
    private var row: ConversationSummary? { model.conversation(key) }

    var body: some View {
        HStack(spacing: Theme.Space.m) {
            Monogram(
                name: model.name(key: key), seed: peer?.peerId ?? key, isOrchestrator: peer?.isOrchestrator == true,
                size: Theme.Size.avatarSmall + Theme.Space.s
            ) {
                if let peer { StatusBadge(peer: peer) }
            }
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                ExactText(model.name(key: key))
                    .font(.body.weight((row?.unreadCount ?? 0) > 0 ? .semibold : .regular))
                    .foregroundStyle(Theme.Palette.foreground)
                    .lineLimit(1)
                if let line, !line.isEmpty {
                    Text(line).font(.footnote).foregroundStyle(Theme.Palette.muted).lineLimit(1)
                }
            }
            Spacer(minLength: Theme.Space.s)
            if let asks = row?.openAsksCount, asks > 0 { CountBadge(count: asks, style: .needsYou) }
            if let unread = row?.unreadCount, unread > 0 { CountBadge(count: unread, style: .unread) }
            if selected {
                Image(systemName: "checkmark").font(.footnote.weight(.semibold)).foregroundStyle(Theme.Palette.accent)
            }
        }
        .padding(.vertical, Theme.Space.xxs)
        .contentShape(.rect)
        .accessibilityElement(children: .combine)
        .accessibilityAddTraits(selected ? .isSelected : [])
    }

    private var line: String? {
        guard let peer else { return row?.online == true ? "Online" : "Offline" }
        return [peer.activityLabel, peer.description].compactMap(\.self).joined(separator: " · ")
    }
}

/// A count capsule: filled for what needs you, outlined for unread.
/// Needs-you is the filled accent number, the one to act on; unread is a
/// plain muted number beside it, so the two never read as the same thing.
struct CountBadge: View {
    enum Style { case needsYou, unread }
    let count: Int
    let style: Style

    var body: some View {
        Group {
            switch style {
            case .needsYou:
                Text("\(count)")
                    .font(.caption.weight(.bold))
                    .foregroundStyle(Theme.Palette.onAccent)
                    .padding(.horizontal, Theme.Space.s - Theme.Space.xxs)
                    .frame(minWidth: Theme.Size.avatarBadge + Theme.Space.xs, minHeight: Theme.Size.avatarBadge + Theme.Space.xs)
                    .background(Theme.Palette.accentFill, in: .capsule)
            case .unread:
                Text("\(count)")
                    .font(.subheadline)
                    .foregroundStyle(Theme.Palette.muted)
            }
        }
        .monospacedDigit()
        .accessibilityLabel(style == .needsYou ? "\(count) need you" : "\(count) unread")
    }
}

/// An agent's state on its monogram's corner: working, waiting, online.
struct StatusBadge: View {
    let peer: Peer

    var body: some View {
        if peer.isWorking {
            ThinkingOrb(tint: Theme.Palette.onBubble)
                .frame(width: Theme.Size.avatarBadge - Theme.Space.xs, height: Theme.Size.avatarBadge - Theme.Space.xs)
                .background(Theme.Palette.accentFill, in: .circle)
                .background { Circle().fill(Theme.Palette.surface).padding(-Theme.Space.xxs) }
        } else if peer.turnState == "awaiting_input" {
            Circle().fill(Theme.Palette.warning)
                .frame(width: Theme.Size.statusDot, height: Theme.Size.statusDot)
                .background { Circle().fill(Theme.Palette.surface).padding(-Theme.Space.xxs) }
        } else if peer.status != .offline {
            Circle().fill(Theme.Palette.success)
                .frame(width: Theme.Size.statusDot, height: Theme.Size.statusDot)
                .background { Circle().fill(Theme.Palette.surface).padding(-Theme.Space.xxs) }
        }
    }
}
