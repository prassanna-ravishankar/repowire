import XCTest

@MainActor
final class CommandActivityTests: XCTestCase {
    override func setUp() {
        super.setUp()
        continueAfterFailure = false
    }

    func testToolOnlyCommandShowsProvidedPreviewAndOutcome() {
        let app = open(mode: "completed")
        let row = app.buttons["activity.command.cmd-fixture"].waitToAppear()
        capture(app, "Tool-only command before assistant prose")
        XCTAssertTrue(row.isHittable)
        XCTAssertTrue(row.label.contains("Ended") && row.label.contains("succeeded"))
        row.tap()
        XCTAssertTrue(app.staticTexts["Output preview truncated"].waitToAppear().exists)
        XCTAssertTrue(app.staticTexts["Recorded exit: 0"].exists)
        capture(app, "Expanded bounded provided command and output")
    }

    func testLastObservedRunningAndConflictRemainDistinctAtLargeText() {
        let running = open(mode: "running", large: true)
        let row = running.buttons["activity.command.cmd-fixture"].waitToAppear()
        capture(running, "Last observed running has no success claim")
        XCTAssertTrue(row.label.contains("Last observed running") && row.label.contains("outcome unknown"))
        running.terminate()
        let conflicted = open(mode: "conflict", large: true)
        let conflict = conflicted.buttons["activity.command.cmd-fixture"].waitToAppear()
        XCTAssertTrue(conflict.isHittable)
        conflict.tap()
        XCTAssertTrue(conflicted.staticTexts["Conflicting observations. Outcome is unknown."].waitToAppear().exists)
        capture(conflicted, "Conflict stays unknown with retained preview")
    }

    private func open(mode: String, large: Bool = false) -> XCUIApplication {
        let app = XCUIApplication.fixtures(
            appearance: large ? "dark" : "light", textSize: large ? "UICTContentSizeCategoryAccessibilityL" : nil,
            extra: ["-commandActivityFixture", mode])
        app.launch()
        app.tab("Agents")
        let peer = app.buttons["peer.orchestrator"].waitToAppear()
        XCTAssertTrue(peer.isHittable)
        peer.tap()
        return app
    }

    private func capture(_ app: XCUIApplication, _ name: String) {
        let facts = XCTAttachment(string: app.debugDescription)
        facts.name = name + " synthetic fixture hierarchy"
        facts.lifetime = .keepAlways
        add(facts)
        let pixels = XCTAttachment(screenshot: app.screenshot())
        pixels.name = name
        pixels.lifetime = .keepAlways
        add(pixels)
    }
}
