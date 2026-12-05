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

        independentReadsAndPresentation()
    }

    func testResidualIndependentReadsAndPresentation() {
        continueAfterFailure = false
        independentReadsAndPresentation()
    }

    func testAccessibilityHistoryPresentation() {
        continueAfterFailure = false
        let app = XCUIApplication.fixtures(
            textSize: "UICTContentSizeCategoryAccessibilityXXXL", extra: ["-agentsHomeFixture", "pages"])
        app.launch()
        app.tab("Agents")
        visible(app.buttons["agents.history"], app, towardEarlier: false).tap()
        app.navigationBars["History"].waitToAppear()
        let row = app.buttons["jobs.recurring.cal-cancelled"]
        visible(row, app, towardEarlier: false, requiresFullBounds: false)
        XCTAssertTrue(row.label.contains("Earlier cancelled schedule"))
        XCTAssertTrue(row.label.contains("Schedule cancelled"))
        // Combined row semantics do not establish full physical visibility.
        // These bounded viewport samples require separate manual title/state review.
        capture(app, "accessibility-xxxl--history-title-portion")
        for portion in 1...2 {
            let list = app.collectionViews.firstMatch
            list.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.55)).press(
                forDuration: 0.05, thenDragTo: list.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.4)))
            capture(app, "accessibility-xxxl--history-state-portion-\(portion)")
        }
        let facts = XCTAttachment(string: app.debugDescription)
        facts.name = "accessibility-xxxl--history-semantic-hierarchy"
        facts.lifetime = .keepAlways
        add(facts)
        app.terminate()
    }

    private func independentReadsAndPresentation() {
        let failure = XCUIApplication.fixtures(extra: ["-agentsHomeFixture", "jobsUnavailable"])
        failure.launch()
        failure.tab("Agents")
        let peer = failure.buttons["peer.orchestrator"].waitToAppear()
        visible(failure.staticTexts["Couldn’t refresh scheduled work"], failure).waitToAppear()
        // A jobs failure must not erase the successful roster or its destination.
        returnToKnownPeer(peer, failure).tap()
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
            intersectingSchedule(sample).waitToAppear()
            capture(sample, "\(variant)--scheduled")
            visible(sample.buttons["agents.history"], sample).tap()
            visible(sample.buttons["jobs.recurring.cal-cancelled"], sample).waitToAppear()
            capture(sample, "\(variant)--history")
            sample.terminate()
        }
    }

    private func intersectingSchedule(_ app: XCUIApplication) -> XCUIElement {
        let schedule = app.buttons["jobs.recurring.cal-audit"]
        for step in 0...18 {
            let top = app.navigationBars.firstMatch.frame.maxY
            let bottom = app.tabBars.firstMatch.frame.minY
            if schedule.exists, schedule.isHittable, schedule.frame.maxY > top, schedule.frame.minY < bottom { return schedule }
            guard step < 18 else { break }
            let list = app.collectionViews.firstMatch
            let direction: CGFloat = schedule.exists && schedule.frame.maxY <= top ? 0.8 : 0.2
            list.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5)).press(
                forDuration: 0.05, thenDragTo: list.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: direction)))
        }
        capture(app, "failed-exact-schedule-entry")
        XCTFail("Exact schedule must be hittable and intersect the content viewport")
        return schedule
    }

    private func returnToKnownPeer(_ peer: XCUIElement, _ app: XCUIApplication) -> XCUIElement {
        // This exact peer was observed before scrolling down to the jobs error.
        for step in 0...18 {
            let top = app.navigationBars.firstMatch.frame.maxY
            let bottom = app.tabBars.firstMatch.frame.minY
            if peer.exists, peer.isHittable, peer.frame.minY >= top, peer.frame.maxY <= bottom { return peer }
            guard step < 18 else { break }
            let list = app.collectionViews.firstMatch
            list.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.3)).press(
                forDuration: 0.05, thenDragTo: list.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.8)))
        }
        capture(app, "failed-return-to-known-peer")
        XCTFail("Previously observed exact peer was not reachable after bounded upward return")
        return peer
    }

    @discardableResult
    private func visible(
        _ element: XCUIElement, _ app: XCUIApplication, towardEarlier: Bool? = nil, requiresFullBounds: Bool = true
    ) -> XCUIElement {
        for step in 0...18 {
            let top = app.navigationBars.firstMatch.frame.maxY
            let bottom = app.tabBars.firstMatch.frame.minY
            if element.exists {
                let inViewport =
                    requiresFullBounds
                    ? element.frame.minY >= top && element.frame.maxY <= bottom
                    : element.frame.maxY > top && element.frame.minY < bottom
                if element.isHittable, inViewport { return element }
            }
            guard step < 18 else { break }
            let list = app.collectionViews.firstMatch
            let earlier = towardEarlier ?? (element.exists && element.frame.minY < top)
            let direction: CGFloat = earlier ? 0.8 : 0.2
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
