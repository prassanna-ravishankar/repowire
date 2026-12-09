import UIKit

/// Keeps the app running while a send finishes after the phone locks or the
/// app leaves the screen. iOS allows about 30 s; when that runs out the send
/// is left as it stands (a failed send shows Try again) rather than the app
/// being ended for holding on.
enum BackgroundTime {
    static func run(_ name: String, _ work: () async -> Void) async {
        let grant = Grant()
        grant.id = UIApplication.shared.beginBackgroundTask(withName: name) { grant.end() }
        await work()
        grant.end()
    }

    private final class Grant {
        var id = UIBackgroundTaskIdentifier.invalid

        func end() {
            guard id != .invalid else { return }
            UIApplication.shared.endBackgroundTask(id)
            id = .invalid
        }
    }
}
