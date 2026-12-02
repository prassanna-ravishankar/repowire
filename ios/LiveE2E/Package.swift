// swift-tools-version: 6.0
import PackageDescription

/// A live end-to-end check of the app's own client (RepowireKit) against a real
/// relay and daemon. Run before every TestFlight build: ios/scripts/live-e2e.sh.
let package = Package(
    name: "LiveE2E",
    platforms: [.macOS(.v15)],
    dependencies: [.package(path: "../RepowireKit")],
    targets: [
        .executableTarget(name: "repowire-e2e", dependencies: [.product(name: "RepowireKit", package: "RepowireKit")])
    ]
)
