import XCTest

/// The PR check's one UI test: the app launches on the fixture mesh, opens
/// on Chat, and Agents lists the mesh. The full flows, the accessibility
/// audit and the screenshot tour run in the manual "full" workflow.
@MainActor
final class SmokeTests: XCTestCase {
    func testLaunchChatAndAgents() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.buttons["chat.switcher"].waitToAppear()
        app.textViews["composer.text"].waitToAppear()
        app.tab("Agents")
        app.buttons["peer.orchestrator"].waitToAppear()
    }
}
