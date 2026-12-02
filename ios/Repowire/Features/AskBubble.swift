import RepowireKit
import SwiftUI

/// An open ask in its thread: the agent's message like any other, at the time
/// it was asked, marked "Needs you", with its quick answers as chips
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
                // One word for an open ask on every surface (consistency audit 14);
                // the symbol tells an approval from a question.
                tag: item.isApproval
                    ? .init(text: "Needs you", symbol: "hand.raised.fill", tint: Theme.Palette.warning)
                    : .init(text: "Needs you", symbol: "arrowshape.turn.up.left.fill", tint: Theme.Palette.accent),
                date: item.askedAt, menu: MessageMenu(text: item.text, date: item.askedAt, ask: item))
            if item.isApproval, let prompt = item.question?.prompt, prompt != item.text {
                Text(prompt)
                    .font(Theme.Typeface.mono(.footnote))
                    .foregroundStyle(Theme.Palette.muted)
                    .padding(Theme.Space.m)
                    .background(Theme.Palette.sunken, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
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
        let answers = AskAnswer.all(for: item)
        // An approval shows Deny and its first option; the rest wait under More.
        let shown = item.isApproval ? Array(answers.prefix(2)) : answers
        ForEach(shown) { answer in
            Chip(title: answer.title, tint: tint(answer)) { self.answer(answer) }
                .accessibilityHint(answer.text == nil ? "" : "Replies \"\(answer.title)\" and closes the question")
                .accessibilityIdentifier(identifier(answer))
        }
        let rest = Array(answers.dropFirst(shown.count))
        if !rest.isEmpty {
            Menu {
                ForEach(rest) { answer in Button(answer.title) { self.answer(answer) } }
            } label: {
                ChipLabel(title: "More", tint: Theme.Palette.foreground)
            }
            .accessibilityIdentifier("question.more")
        }
    }

    private func tint(_ answer: AskAnswer) -> Color {
        if answer.destructive { return Theme.Palette.danger }
        return item.isApproval ? Theme.Palette.accent : Theme.Palette.foreground
    }

    private func identifier(_ answer: AskAnswer) -> String {
        if answer.destructive { return "question.deny" }
        if item.isApproval { return "question.allow" }
        if let id = answer.optionId { return "question.option.\(id)" }
        return "question.ack"
    }

    private func answer(_ answer: AskAnswer) {
        Task { await model.answer(item, optionId: answer.optionId, outcome: answer.outcome, text: answer.text) }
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
            .overlay { Capsule().strokeBorder(tint.opacity(0.5), lineWidth: Theme.Stroke.hairline) }
            .frame(minHeight: Theme.Size.tapTarget)
            .contentShape(.rect)
    }
}
