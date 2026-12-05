import XCTest

@MainActor
final class AgentsHomeTests: XCTestCase {
    func testLiveSchedulesHistoryAndIndependentReads() {
        continueAfterFailure = false
        let app = XCUIApplication.fixtures(extra: ["-agentsHomeFixture", "pages"])
        app.launch()
        app.tab("Agents")
        app.buttons["peer.orchestrator"].waitToAppear()
        XCTAssertFalse(app.tabBars.buttons["Jobs"].exists)
        XCTAssertFalse(app.buttons["jobs.recurring.cal-cancelled"].exists)
        XCTAssertFalse(app.buttons["jobs.run.failed-fire-0"].exists)
        visible(app.buttons["jobs.more.active"], app).tap()
        visible(app.buttons["jobs.recurring.cal-later"], app).waitToAppear()
        capture(app, "agents--later-schedule-page")
        visible(app.buttons["jobs.recurring.cal-audit"], app).tap()
        visible(app.buttons["jobs.latest"], app).tap()
        app.navigationBars["Run details"].waitToAppear()
        app.staticTexts["Nightly dependency audit"].waitToAppear()
        capture(app, "schedule--exact-current-run")
        app.navigationBars.buttons.firstMatch.tap()
        app.navigationBars.buttons.firstMatch.tap()
        visible(app.buttons["jobs.active.cancelled-parent-active"], app).tap()
        app.navigationBars["Run details"].waitToAppear()
        app.staticTexts["Work still running after schedule cancellation"].waitToAppear()
        app.navigationBars.buttons.firstMatch.tap()
        visible(app.buttons["agents.history"], app).tap()
        app.buttons["jobs.recurring.cal-cancelled"].waitToAppear()
        app.buttons["jobs.past"].waitToAppear().tap()
        visible(app.buttons["jobs.run.failed-fire-0"], app).waitToAppear()
        capture(app, "history--terminal-failures-retained")
        app.navigationBars.buttons.firstMatch.tap()
        app.buttons["agents.offline"].waitToAppear().tap()
        app.buttons["peer.reviewer"].waitToAppear()
        capture(app, "history--offline-agent")
        app.terminate()

        let failure = XCUIApplication.fixtures(extra: ["-agentsHomeFixture", "jobsUnavailable"])
        failure.launch()
        failure.tab("Agents")
        let peer = failure.buttons["peer.orchestrator"].waitToAppear()
        visible(failure.staticTexts["Couldn’t refresh scheduled work"], failure).waitToAppear()
        // A jobs failure must not erase the successful roster or its destination.
        visible(peer, failure).tap()
        failure.buttons["conversation.info"].waitToAppear()
        XCTAssertTrue(failure.element("conversation.title").label.contains("Orchestrator"))
        capture(failure, "jobs-read-failed--live-conversation-reachable")
        failure.terminate()

        // Presentation/reachability only: do not repeat the state/data matrix.
        for variant in ["dark", "accessibility-xxxl"] {
            let sample = XCUIApplication.fixtures(
                appearance: variant == "dark" ? "dark" : "light",
                textSize: variant == "accessibility-xxxl" ? "UICTContentSizeCategoryAccessibilityXXXL" : nil,
                extra: ["-agentsHomeFixture", "pages"])
            sample.launch()
            sample.tab("Agents")
            sample.buttons["peer.orchestrator"].waitToAppear()
            capture(sample, "\(variant)--live")
            visible(sample.buttons["jobs.recurring.cal-audit"], sample).waitToAppear()
            capture(sample, "\(variant)--scheduled")
            visible(sample.buttons["agents.history"], sample).tap()
            visible(sample.buttons["jobs.recurring.cal-cancelled"], sample).waitToAppear()
            capture(sample, "\(variant)--history")
            sample.terminate()
        }
    }

    @discardableResult
    private func visible(_ element: XCUIElement, _ app: XCUIApplication) -> XCUIElement {
        for step in 0...18 {
            let top = app.navigationBars.firstMatch.frame.maxY
            let bottom = app.tabBars.firstMatch.frame.minY
            if element.exists, element.isHittable, element.frame.minY >= top, element.frame.maxY <= bottom { return element }
            guard step < 18 else { break }
            let list = app.collectionViews.firstMatch
            let direction: CGFloat = element.exists && element.frame.minY < top ? 0.8 : 0.2
            list.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5)).press(
                forDuration: 0.05, thenDragTo: list.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: direction)))
        }
        capture(app, "failed-target--\(element.identifier)")
        XCTFail("Expected visible target \(element.identifier), frame \(element.frame)")
        return element
    }

    private func capture(_ app: XCUIApplication, _ name: String) {
        let attachment = XCTAttachment(screenshot: app.screenshot())
        attachment.name = name
        attachment.lifetime = .keepAlways
        add(attachment)
    }
}
