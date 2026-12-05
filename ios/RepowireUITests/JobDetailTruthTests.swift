import XCTest

@MainActor
final class JobDetailTruthTests: XCTestCase {
    private let tail = "Final fixture paragraph: all recorded detail remains available."

    /// One affected gate; no answers, sends, older-page walk or broad tour.
    func testDetailReadsAndDisclosures() {
        continueAfterFailure = false
        reportVariants(["normal", "dark", "accessibility-xxxl"])
        independentReadStates()
    }

    func testResidualAccessibilityAndIndependentReads() {
        continueAfterFailure = false
        reportVariants(["accessibility-xxxl"])
        independentReadStates()
    }

    func testIndependentResourceReadStates() {
        continueAfterFailure = false
        independentReadStates()
    }

    func testAccessibilityDetailPresentation() {
        continueAfterFailure = false
        reportVariants(["accessibility-xxxl"])
    }

    func testAccessibilityHistoryIdentityAndBack() {
        continueAfterFailure = false
        let app = launch("report", variant: "accessibility-xxxl")
        let headers = app.buttons.matching(identifier: "jobs.history.expand")
        let header = headers.element
        visible(header, app, towardEarlier: false).tap()
        let exact = app.buttons["jobs.history.history-audit-0"]
        exact.waitToAppear()
        landCanonicalHistoryRow(exact, app)
        XCTAssertEqual(headers.count, 1)
        XCTAssertEqual(app.buttons.matching(identifier: "jobs.history.history-audit-0").count, 1)
        capture(app, "accessibility-xxxl--canonical-history-identifiers")
        exact.tap()
        app.navigationBars["Run details"].waitToAppear()
        visible(app.staticTexts["Agent’s report · preview"], app, towardEarlier: false, requiresFullBounds: false).waitToAppear()
        app.navigationBars.buttons.firstMatch.tap()
        app.navigationBars["Recurring job"].waitToAppear()
        XCTAssertEqual(headers.count, 1)
        XCTAssertTrue(app.buttons["jobs.history.history-audit-0"].exists)
        capture(app, "accessibility-xxxl--history-back-retained")
        app.terminate()
    }

    func testResultOnlyRetryAndReportIdentity() {
        continueAfterFailure = false
        resultOnlyRetry()
    }

    private func landCanonicalHistoryRow(_ row: XCUIElement, _ app: XCUIApplication) {
        for step in 0...18 {
            guard row.exists else { break }  // No direction inference for a virtualized/absent target.
            let frame = row.frame
            let top = app.navigationBars.firstMatch.frame.maxY
            let bottom = app.tabBars.firstMatch.frame.minY
            if frame.minY >= top, frame.maxY <= bottom, row.isHittable { return }
            guard step < 18, frame.height <= bottom - top else { break }
            let overflow: CGFloat
            if frame.minY < top {
                overflow = top - frame.minY
            } else if frame.maxY > bottom {
                overflow = bottom - frame.maxY
            } else {
                break  // Within bounds but not hittable: do not move or retry a tap.
            }
            let list = app.collectionViews.firstMatch
            let distance = min(0.15, max(0.03, abs(overflow) / list.frame.height))
            let landing = 0.5 + (overflow > 0 ? distance : -distance)
            list.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5)).press(
                forDuration: 0.05, thenDragTo: list.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: landing)))
        }
        capture(app, "failed-canonical-history-landing")
        let facts = XCTAttachment(string: app.debugDescription)
        facts.name = "canonical-history-landing-failure-hierarchy"
        facts.lifetime = .keepAlways
        add(facts)
        XCTFail("Exact canonical history row did not land fully within the content viewport")
    }

    private func reportVariants(_ variants: [String]) {
        for variant in variants {
            let app = launch("report", variant: variant)
            visible(app.staticTexts["Agent’s report · preview"], app, towardEarlier: false, requiresFullBounds: false).waitToAppear()
            XCTAssertFalse(app.staticTexts[tail].exists)
            capture(app, "\(variant)--report-preview")
            let disclosure = app.buttons["jobs.report.expand"]
            visible(disclosure, app, towardEarlier: false).tap()
            visible(app.staticTexts[tail], app, towardEarlier: false, requiresFullBounds: false).waitToAppear()
            // Prove actual expanded/collapsed content, not a container ID that
            // SwiftUI can flatten out of the accessibility tree.
            visible(disclosure, app, towardEarlier: true).tap()
            app.staticTexts[tail].waitToDisappear()
            visible(disclosure, app, towardEarlier: true).tap()
            visible(app.staticTexts[tail], app, towardEarlier: false, requiresFullBounds: false).waitToAppear()
            capture(app, "\(variant)--complete-report-tail")
            visible(app.element("jobs.instructions.expand"), app, towardEarlier: false).tap()
            visible(
                app.staticTexts["Fixture instructions: inspect recorded output only; do not send messages."], app, towardEarlier: false,
                requiresFullBounds: false
            ).waitToAppear()
            capture(app, "\(variant)--instructions")
            XCTAssertFalse(app.buttons["jobs.history.history-audit-0"].exists)
            visible(app.element("jobs.history.expand"), app, towardEarlier: true).tap()
            let exact = app.buttons["jobs.history.history-audit-0"].waitToAppear()
            visible(exact, app, towardEarlier: false)
            capture(app, "\(variant)--retained-history")
            exact.tap()
            app.navigationBars["Run details"].waitToAppear()
            visible(app.staticTexts["Agent’s report · preview"], app, towardEarlier: false, requiresFullBounds: false).waitToAppear()
            app.navigationBars.buttons.firstMatch.tap()
            app.navigationBars["Recurring job"].waitToAppear()
            XCTAssertTrue(app.buttons["jobs.history.history-audit-0"].exists)
            app.terminate()
        }

    }

    private func independentReadStates() {
        let missing = launch("latestMissing")
        capture(missing, "latest404--before-assertions")
        missing.staticTexts["The latest run is no longer available."].waitToAppear()
        XCTAssertFalse(missing.buttons["jobs.latest"].exists)
        XCTAssertFalse(missing.staticTexts["No run recorded yet."].exists)
        visible(missing.element("jobs.history.expand"), missing).tap()
        visible(missing.staticTexts["No retained runs recorded."], missing).waitToAppear()
        capture(missing, "latest404--successful-empty-history")
        missing.terminate()

        let history = launch("historyMissing")
        capture(history, "history404--before-assertions")
        history.staticTexts["No final report yet."].waitToAppear()
        XCTAssertTrue(history.buttons["jobs.latest"].exists)
        visible(history.element("jobs.history.expand"), history).tap()
        visible(history.buttons["Retry reading history"], history).waitToAppear()
        XCTAssertTrue(history.staticTexts["Run history is unavailable on this connection."].exists)
        XCTAssertFalse(history.staticTexts["No retained runs recorded."].exists)
        capture(history, "history404--independent-active-status")
        visible(history.element("jobs.history.expand"), history).tap()
        history.staticTexts["Unavailable · open for details and retry"].waitToAppear()
        capture(history, "history404--collapsed-error")
        history.terminate()

        resultOnlyRetry()
    }

    private func resultOnlyRetry() {
        let retry = launch("reportRetry")
        capture(retry, "report503--before-assertions")
        retry.staticTexts["Completed"].waitToAppear()
        visible(retry.buttons["jobs.retry.report"], retry).waitToAppear()
        capture(retry, "report503--valid-status")
        XCTAssertEqual(retry.buttons.matching(identifier: "jobs.retry.report").count, 1)
        retry.buttons["jobs.retry.report"].tap()
        retry.element("jobs.error.report").waitToDisappear()
        XCTAssertFalse(retry.element("jobs.error.schedule").exists)
        XCTAssertFalse(retry.element("jobs.error.latest").exists)
        let reportHeaders = retry.buttons.matching(identifier: "jobs.report.expand")
        visible(reportHeaders.element, retry).tap()
        XCTAssertEqual(reportHeaders.count, 1)
        visible(retry.staticTexts[tail], retry).waitToAppear()
        visible(retry.staticTexts["Result-only retry recovered."], retry).waitToAppear()
        capture(retry, "report-retry--recovered-full-tail")
        retry.terminate()
    }

    private func launch(_ scenario: String, variant: String = "normal") -> XCUIApplication {
        let app = XCUIApplication.fixtures(
            appearance: variant == "dark" ? "dark" : "light",
            textSize: variant == "accessibility-xxxl" ? "UICTContentSizeCategoryAccessibilityXXXL" : nil,
            extra: ["-jobDetailFixture", scenario])
        app.launch()
        app.tab("Agents")
        let schedule = intersectingSchedule(app)
        XCTAssertTrue(schedule.isHittable)
        schedule.tap()
        app.navigationBars["Recurring job"].waitToAppear()
        return app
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
        capture(app, "failed-visibility--\(element.identifier)")
        let facts = XCTAttachment(
            string:
                "Expected target \(element.identifier), frame \(element.frame), exists \(element.exists), hittable \(element.isHittable)")
        facts.lifetime = .keepAlways
        add(facts)
        XCTFail("Presentation target did not become visible after bounded direction-aware scrolling")
        return element
    }

    private func capture(_ app: XCUIApplication, _ name: String) {
        let attachment = XCTAttachment(screenshot: app.screenshot())
        attachment.name = name
        attachment.lifetime = .keepAlways
        add(attachment)
    }
}
