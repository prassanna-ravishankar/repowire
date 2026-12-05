import SwiftUI
import UIKit

/// The Reply sheet alone owns this keyboard-adjusted physical region. Its
/// retained SwiftUI child receives the constrained proposal, not a keyboard
/// height inferred from notifications or accessibility frames.
struct ReplyKeyboardContent<Content: View>: UIViewControllerRepresentable {
    let content: Content
    #if DEBUG
        @Environment(ReplyViewportProbe.self) private var probe: ReplyViewportProbe?
    #endif

    init(@ViewBuilder content: () -> Content) { self.content = content() }

    func makeUIViewController(context: Context) -> Controller {
        Controller(root: forwarded(context))
    }

    func updateUIViewController(_ controller: Controller, context: Context) {
        controller.host.rootView = forwarded(context)
        #if DEBUG
            controller.record = { [weak probe] frames in
                if probe?.guideFrames != frames { probe?.guideFrames = frames }
            }
        #endif
    }

    static func dismantleUIViewController(_ controller: Controller, coordinator: ()) {
        controller.removeContent()
    }

    private func forwarded(_ context: Context) -> ForwardedContent {
        ForwardedContent(content: content, values: context.environment, transaction: context.transaction)
    }

    struct ForwardedContent: View {
        let content: Content
        let values: EnvironmentValues
        let transaction: Transaction

        var body: some View {
            content
                .environment(\.self, values)
                .modifier(ReplyTransaction(transaction: transaction))
        }
    }

    final class Controller: UIViewController {
        let host: UIHostingController<ForwardedContent>
        #if DEBUG
            var record: ((ReplyViewportProbe.GuideFrames) -> Void)?
        #endif

        init(root: ForwardedContent) {
            host = UIHostingController(rootView: root)
            // UIKit's guide is the sole keyboard authority for this child.
            // Container safe areas still propagate; other hosts are untouched.
            host.safeAreaRegions = .container
            super.init(nibName: nil, bundle: nil)
        }

        @available(*, unavailable)
        required init?(coder: NSCoder) { fatalError("init(coder:) has not been implemented") }

        override func viewDidLoad() {
            super.viewDidLoad()
            view.backgroundColor = .clear
            view.clipsToBounds = true
            addChild(host)
            host.view.backgroundColor = .clear
            host.view.clipsToBounds = true
            host.view.translatesAutoresizingMaskIntoConstraints = false
            view.addSubview(host.view)
            // Keep the native default docked-keyboard policy. Inset AX keyboard
            // rectangles do not imply a floating-keyboard policy change.
            let safe = view.safeAreaLayoutGuide
            NSLayoutConstraint.activate([
                host.view.topAnchor.constraint(equalTo: safe.topAnchor),
                host.view.leadingAnchor.constraint(equalTo: safe.leadingAnchor),
                host.view.trailingAnchor.constraint(equalTo: safe.trailingAnchor),
                host.view.bottomAnchor.constraint(equalTo: view.keyboardLayoutGuide.topAnchor),
            ])
            host.didMove(toParent: self)
        }

        override func viewDidLayoutSubviews() {
            super.viewDidLayoutSubviews()
            #if DEBUG
                // Passive evidence only: these facts never configure constraints
                // or feed the composition's sizing, scrolling or focus state.
                record?(
                    .init(
                        bounds: view.bounds, safeArea: view.safeAreaLayoutGuide.layoutFrame,
                        keyboard: view.keyboardLayoutGuide.layoutFrame, child: host.view.frame,
                        orientation: UIDevice.current.orientation.rawValue))
            #endif
        }

        func removeContent() {
            #if DEBUG
                record = nil
            #endif
            guard host.parent === self else { return }
            host.willMove(toParent: nil)
            host.view.removeFromSuperview()
            host.removeFromParent()
        }
    }
}

/// Transaction closures may be invoked off the main actor by SwiftUI.
nonisolated private struct ReplyTransaction: ViewModifier {
    let transaction: Transaction
    func body(content: Content) -> some View {
        content.transaction { [transaction] value in value = transaction }
    }
}
