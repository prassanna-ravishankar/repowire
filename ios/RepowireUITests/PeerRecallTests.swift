import XCTest

@MainActor
final class PeerRecallTests: XCTestCase {
    override func setUp() {
        super.setUp()
        continueAfterFailure = false
    }

    func testPeerRecallKeepsExactResultAndBackContext() {
        let app = openHistory(mode: "available", peer: "orchestrator")
        search(app, text: "café")
        let hit = app.buttons["recall.result.history:recall-session:turn-50"]
        XCTAssertTrue(hit.waitToAppear().isHittable)
        hit.tap()
        let body = app.staticTexts["recall.fullText"].waitToAppear()
        XCTAssertTrue(body.label.contains("Recall 50 on studio"))
        capture(app, "Exact in-window home recall item")
        app.buttons["Captured recent context"].tap()
        XCTAssertTrue(app.staticTexts["Selected item"].waitToAppear().exists)
        capture(app, "Captured context anchored to selected item")
        app.navigationBars["History item"].buttons.element(boundBy: 0).tap()
        XCTAssertTrue(app.buttons["recall.result.history:recall-session:turn-50"].waitToAppear().isHittable)
        XCTAssertEqual(app.searchFields.element(boundBy: 0).value as? String, "café")
        capture(app, "Back retains submitted query and results")
    }

    func testRemoteRecallAndAvailabilityStayHonest() {
        let app = openHistory(mode: "degraded", peer: "gpu-runner", large: true)
        search(app, text: "café")
        XCTAssertTrue(app.staticTexts["recall.availability"].waitToAppear().label.contains("unavailable"))
        let hit = app.buttons["recall.result.history:recall-session:turn-0"]
        XCTAssertTrue(hit.waitToAppear().isHittable)
        hit.tap()
        let body = app.staticTexts["recall.fullText"].waitToAppear()
        XCTAssertTrue(body.label.contains("Recall 0 on build-box"))
        capture(app, "Remote exact full item and context limit at Accessibility Large")
        app.swipeUp()
        capture(app, "User reading long returned item")
        app.terminate()

        let unavailable = openHistory(mode: "degradedEmpty", peer: "orchestrator")
        search(unavailable, text: "café")
        XCTAssertTrue(unavailable.staticTexts["recall.empty"].waitToAppear().label.contains("available data"))
        capture(unavailable, "Degraded no-match retains availability limitation")
        unavailable.terminate()

        let offline = openHistory(mode: "offline", peer: "orchestrator")
        XCTAssertTrue(offline.staticTexts["recall.error"].waitToAppear().label.contains("offline"))
        capture(offline, "Offline is not no matches")
    }

    private func openHistory(mode: String, peer: String, large: Bool = false) -> XCUIApplication {
        let app = XCUIApplication.fixtures(
            appearance: large ? "dark" : "light", textSize: large ? "UICTContentSizeCategoryAccessibilityL" : nil,
            extra: ["-recallFixture", mode])
        app.launch()
        app.tab("Agents")
        let agent = app.buttons["peer.\(peer)"]
        XCTAssertTrue(agent.waitToAppear().isHittable)
        agent.tap()
        app.buttons["conversation.info"].waitToAppear().tap()
        // Existing About list: a real reading gesture exposes the inspection entry.
        app.swipeUp()
        let entry = app.buttons["info.searchHistory"]
        XCTAssertTrue(entry.waitToAppear().isHittable)
        entry.tap()
        XCTAssertTrue(app.navigationBars["Search history"].waitToAppear().exists)
        return app
    }

    private func search(_ app: XCUIApplication, text: String) {
        let fields = app.searchFields
        XCTAssertEqual(fields.count, 1)
        let field = fields.element(boundBy: 0)
        XCTAssertTrue(field.isHittable)
        field.tap()
        field.typeText(text + "\n")
    }

    private func capture(_ app: XCUIApplication, _ name: String) {
        let facts = XCTAttachment(string: app.debugDescription)
        facts.name = name + " hierarchy"
        facts.lifetime = .keepAlways
        add(facts)
        let pixels = XCTAttachment(screenshot: app.screenshot())
        pixels.name = name
        pixels.lifetime = .keepAlways
        add(pixels)
    }
}
