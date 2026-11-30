#if DEBUG
    import UIKit

    /// Headless design review without a simulator: launched with
    /// `-fixtures -tourScreen <screen> -tourOut <name>`, the app opens that
    /// screen, draws its own window, writes it to stdout as `TOUR <name> <base64 png>`, and quits.
    /// Runs anywhere the app runs, including "Designed for iPad" on a Mac.
    enum DesignTour {
        enum Screen: String {
            case home, inbox, peers, jobs, settings, peer, orchestrator, onboarding, terminal
        }

        static var screen: Screen? {
            UserDefaults.standard.string(forKey: "tourScreen").flatMap(Screen.init(rawValue:))
        }

        /// The peer a `peer` screen opens, by name.
        static var peerName: String { UserDefaults.standard.string(forKey: "tourPeer") ?? "backend" }

        private static var output: String { UserDefaults.standard.string(forKey: "tourOut") ?? screen?.rawValue ?? "screen" }

        /// Waits for the screen to settle, captures the key window, and exits.
        @MainActor
        static func captureWhenSettled() {
            guard screen != nil else { return }
            Task { @MainActor in
                try? await Task.sleep(for: .seconds(2.5))
                guard
                    let window = UIApplication.shared.connectedScenes
                        .compactMap({ ($0 as? UIWindowScene)?.keyWindow }).first
                else { exit(2) }
                let image = UIGraphicsImageRenderer(bounds: window.bounds).image { _ in
                    _ = window.drawHierarchy(in: window.bounds, afterScreenUpdates: true)
                }
                // stdout, not a file: the app's sandbox container is not readable
                // from outside without a privacy prompt. `open --stdout` captures it.
                guard let png = image.pngData() else { exit(3) }
                FileHandle.standardOutput.write(Data("TOUR \(output) \(png.base64EncodedString())\n".utf8))
                exit(0)
            }
        }
    }
#endif
