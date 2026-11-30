import RepowireKit
import SwiftUI

/// An open ask in its thread: the agent's message like any other, at the time
/// it was asked, marked "Needs your reply", with its quick answers as chips
/// under it. A written reply goes through the composer ("Replying to ...").
/// The Inbox keeps the full QuestionCard.
struct AskBubble: View {
    @Environment(AppModel.self) private var model
    let item: AppModel.NeedsYou
    let sender: String

    private var busy: Bool { model.answering.contains(item.correlationId) }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            Bubble(
                text: item.text, style: .agent, sender: sender,
                tag: item.isApproval
                    ? .init(text: "Needs your approval", symbol: "hand.raised.fill", tint: Theme.Palette.warning)
                    : .init(text: "Needs your reply", symbol: "arrowshape.turn.up.left.fill", tint: Theme.Palette.accent),
                date: item.askedAt)
            if item.isApproval, let prompt = item.question?.prompt, prompt != item.text {
                Text(prompt)
                    .font(Theme.Typeface.mono(.footnote))
                    .foregroundStyle(Theme.Palette.muted)
                    .padding(Theme.Space.m)
                    .background(RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous).fill(Theme.Palette.sunken))
                    .textSelection(.enabled)
            }
            ViewThatFits(in: .horizontal) {
                HStack(spacing: Theme.Space.s) { chips }
                VStack(alignment: .leading, spacing: Theme.Space.s) { chips }
            }
            .disabled(busy)
            .opacity(busy ? 0.6 : 1)
        }
        .sensoryFeedback(.impact(weight: .light), trigger: busy) { _, now in now }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("question.\(item.correlationId)")
    }

    @ViewBuilder private var chips: some View {
        if item.isApproval {
            let first = item.options.first
            Chip(title: "Deny", tint: Theme.Palette.danger) { answer(outcome: "denied") }
                .accessibilityIdentifier("question.deny")
            Chip(title: first?.title ?? "Allow once", tint: Theme.Palette.accent) { answer(optionId: first?.id) }
                .accessibilityIdentifier("question.allow")
            let rest = Array(item.options.dropFirst())
            if !rest.isEmpty {
                Menu {
                    ForEach(rest) { option in Button(option.title) { answer(optionId: option.id) } }
                } label: {
                    ChipLabel(title: "More", tint: Theme.Palette.foreground)
                }
                .accessibilityIdentifier("question.more")
            }
        } else if !item.options.isEmpty {
            ForEach(item.options) { option in
                Chip(title: option.title, tint: Theme.Palette.foreground) { answer(optionId: option.id) }
                    .accessibilityIdentifier("question.option.\(option.id)")
            }
        } else {
            // Many asks are updates that only need closing: one tap acks them.
            Chip(title: "Got it", tint: Theme.Palette.foreground) { answer(text: "Got it.") }
                .accessibilityHint("Replies \"Got it\" and closes the question")
                .accessibilityIdentifier("question.ack")
        }
    }

    private func answer(optionId: String? = nil, outcome: String? = nil, text: String? = nil) {
        Task { await model.answer(item, optionId: optionId, outcome: outcome, text: text) }
    }
}

/// A quick answer under an ask: small to the eye, a full tap target to the finger.
private struct Chip: View {
    let title: String
    let tint: Color
    let action: () -> Void

    var body: some View {
        Button(action: action) { ChipLabel(title: title, tint: tint) }
            .buttonStyle(.plain)
    }
}

private struct ChipLabel: View {
    let title: String
    let tint: Color

    var body: some View {
        Text(title)
            .font(.subheadline.weight(.semibold))
            .foregroundStyle(tint)
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.s)
            // Outlined, as Lyft, Expedia and UNIQLO draw quick replies under a message.
            .overlay(Capsule().strokeBorder(tint.opacity(0.5), lineWidth: Theme.Stroke.hairline))
            .frame(minHeight: Theme.Size.tapTarget)
            .contentShape(.rect)
    }
}
