import RepowireKit
import SwiftUI

/// An open ask from an agent. Approvals show the exact command and put Deny and
/// the first option side by side; further options keep their exact wording in a
/// menu. Choices list their options; plain asks take a reply.
struct QuestionCard: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dynamicTypeSize) private var typeSize
    let item: AppModel.NeedsYou
    var compact = false
    @State private var reply = ""

    private var busy: Bool { model.answering.contains(item.correlationId) }
    private var sender: String { model.name(id: item.fromPeerId, fallback: item.from) }

    /// Keep the open-ask state readable without relying on a badge or tint.
    /// Machine context comes only from the canonical sender's current peer.
    private var context: String {
        let state = item.isApproval ? "Needs you · Permission request" : "Needs you"
        guard model.showsMachines,
            let id = item.fromPeerId,
            let peer = model.peer(id: id),
            let machine = model.machineName(peer)
        else { return state }
        return "\(state) · \(machine)"
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                Text(sender)
                    .font(.body.weight(.semibold))
                    .foregroundStyle(Theme.Palette.foreground)
                    .fixedSize(horizontal: false, vertical: true)
                    .frame(maxWidth: .infinity, alignment: .leading)

                HeaderRow {
                    Text(context)
                        .font(.caption)
                        .foregroundStyle(item.isApproval ? Theme.Palette.warning : Theme.Palette.muted)
                        .fixedSize(horizontal: false, vertical: true)
                } trailing: {
                    Timestamp(date: item.askedAt)
                }
            }

            MarkdownBody(item.text)
                .font(compact ? .subheadline : .body.weight(.medium))
                .foregroundStyle(Theme.Palette.foreground)
                .fixedSize(horizontal: false, vertical: true)

            if item.isApproval, let prompt = item.question?.prompt, prompt != item.text {
                Text(prompt)
                    .font(Theme.Typeface.mono(.footnote))
                    .foregroundStyle(Theme.Palette.muted)
                    .padding(Theme.Space.m)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(Theme.Palette.sunken, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
                    .textSelection(.enabled)
            }

            actions
                .disabled(busy)
                .opacity(busy ? 0.6 : 1)
                .overlay { if busy { ProgressView() } }
        }
        .padding(.vertical, Theme.Space.s)
        .sensoryFeedback(.impact(weight: .light), trigger: busy) { _, now in now }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("question.\(item.correlationId)")
    }

    @ViewBuilder private var actions: some View {
        if item.isApproval {
            let first = item.options.first
            let rest = Array(item.options.dropFirst())
            let layout =
                typeSize.isAccessibilitySize
                ? AnyLayout(VStackLayout(spacing: Theme.Space.s)) : AnyLayout(HStackLayout(spacing: Theme.Space.s))
            layout {
                Button("Deny") { answer(outcome: "denied") }
                    .buttonStyle(.rwDestructive)
                    .accessibilityIdentifier("question.deny")
                Button(first?.title ?? "Allow once") { answer(optionId: first?.id) }
                    .buttonStyle(.rwPrimary)
                    .accessibilityIdentifier("question.allow")
            }
            if !rest.isEmpty {
                Menu {
                    ForEach(rest) { option in
                        Button(option.title) { answer(optionId: option.id) }
                    }
                } label: {
                    Label("More", systemImage: "ellipsis.circle")
                        .font(.subheadline.weight(.medium))
                        .frame(maxWidth: .infinity, minHeight: Theme.Size.tapTarget)
                }
                .accessibilityIdentifier("question.more")
            }
        } else if !item.options.isEmpty {
            VStack(spacing: Theme.Space.s) {
                ForEach(item.options) { option in
                    Button(option.title) { answer(optionId: option.id) }
                        .buttonStyle(.rwSecondary)
                        .accessibilityIdentifier("question.option.\(option.id)")
                }
            }
        } else {
            // Many asks are updates that only need closing: one tap acks them.
            Button("Got it") { answer(text: "Got it.") }
                .buttonStyle(.rwSecondary)
                .accessibilityHint("Replies \"Got it\" and closes the question")
                .accessibilityIdentifier("question.ack")
            HStack(alignment: .bottom, spacing: Theme.Space.s) {
                // The same words on every surface: "Reply to <name>", nothing more.
                TextField("Reply to \(sender)", text: $reply, axis: .vertical)
                    .lineLimit(1...4)
                    .padding(.horizontal, Theme.Space.m)
                    .frame(minHeight: Theme.Size.tapTarget)
                    .background(Theme.Palette.sunken, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
                    .accessibilityIdentifier("question.reply")
                Button("Send") { answer(text: reply) }
                    .buttonStyle(RWButtonStyle(kind: .primary))
                    .fixedSize()
                    .disabled(reply.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
            }
        }
    }

    private func answer(optionId: String? = nil, outcome: String? = nil, text: String? = nil) {
        Task { await model.answer(item, optionId: optionId, outcome: outcome, text: text) }
    }
}
