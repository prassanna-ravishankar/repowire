#if DEBUG
    import RepowireKit
    import SwiftUI

    /// The actual failing components, centered without scroll chrome: isolates
    /// normal-layout contrast from the audit's scroll-to-visible movement (#888).
    struct ContrastFixture: View {
        @Environment(AppModel.self) private var model

        var body: some View {
            VStack(alignment: .leading, spacing: Theme.Space.xl) {
                if let peer = model.peers.first(where: { $0.peerId == "p-backend" }),
                    let question = model.needsYou(from: peer).first
                {
                    Bubble(text: "3. Route reads through the store.", style: .agent, sender: "Backend", date: nil)
                        .accessibilityIdentifier("contrast.marker")
                    AskBubble(item: question, sender: model.name(peer))
                } else {
                    ProgressView()
                }
            }
            .padding(Theme.Space.l)
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .center)
            .background(Theme.Palette.page)
            .tint(Theme.Palette.accent)
            .accessibilityIdentifier("contrast.fixture")
        }
    }
#endif
