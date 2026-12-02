import Foundation

/// A short outage between the phone and the daemon: the relay restarting (a
/// redeploy is about 10 s) or the daemon's tunnel reconnecting.
public enum Blip {
    /// The gaps between tries: about 15 s in all, longer than a relay redeploy.
    public static let delays: [Duration] = [.seconds(1), .seconds(2), .seconds(4), .seconds(8)]

    /// Runs `attempt`, trying again through a blip. Only an error that means the
    /// request never reached the daemon is retried, so nothing is done twice.
    /// Runs on the caller's actor, so a main-actor caller can pass a closure
    /// that touches its own state.
    nonisolated(nonsending) public static func ride<T>(
        delays: [Duration] = Blip.delays, _ attempt: nonisolated(nonsending) () async throws -> T
    ) async throws -> T {
        for delay in delays {
            do {
                return try await attempt()
            } catch  where neverArrived(error) {
                try await Task.sleep(for: delay)
            }
        }
        return try await attempt()
    }

    /// The request did not reach the daemon: no connection to the relay, or the
    /// relay had no daemon to pass it to. A timeout or a dropped connection is
    /// not one of these: the daemon may have acted on the request.
    public static func neverArrived(_ error: Error) -> Bool {
        switch error {
        case MeshError.noDaemon: true
        case MeshError.server(let status, let message): (status == 502 || status == 503) && !message.contains("larger than")
        case let error as URLError:
            [.notConnectedToInternet, .cannotConnectToHost, .cannotFindHost, .dnsLookupFailed].contains(error.code)
        default: false
        }
    }
}
