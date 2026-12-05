import XCTest

/// Affected history evidence, independent of conversation and Inbox fixtures.
@MainActor
final class JobRunHistoryTests: XCTestCase {
    func testRecordedRunsOpenRealDetailsAndKeepOlderPages() throws {
        continueAfterFailure = false
        for variant in ["light", "dark", "largetext"] {
            historyJourney(variant: variant)
        }
    }

    func testLargestTextRecordedRunJourney() {
        continueAfterFailure = false
        historyJourney(variant: "largetext")
    }

    private func historyJourney(variant: String) {
        let app = XCUIApplication.fixtures(
            appearance: variant == "dark" ? "dark" : "light",
            textSize: variant == "largetext" ? "UICTContentSizeCategoryAccessibilityXXXL" : nil)
        app.launch()
        app.tab("Agents")
        // Schedules now follow live sessions; use the existing bounded,
        // direction-aware local helper for this tall accessibility-size row.
        let recurring = revealFirstRunCopy(app.buttons["jobs.recurring.cal-audit"], in: app)
        XCTAssertTrue(recurring.isHittable, "The initial recurring job must be reachable before navigation")
        recurring.tap()
        app.reveal(app.buttons["jobs.history.expand"]).tap()
        let newest = app.buttons["jobs.history.history-audit-0"]
        app.reveal(newest).waitToAppear()
        XCTAssertGreaterThanOrEqual(newest.frame.height, 44)
        capture(app, "\(variant)--recorded-runs")
        newest.tap()
        app.staticTexts["Checked dependencies; no new advisories recorded."].waitToAppear()
        app.navigationBars["Run details"].waitToAppear()
        capture(app, "\(variant)--recorded-run-result")
        app.navigationBars.buttons.firstMatch.tap()
        let older = app.buttons["jobs.history.older"]
        app.reveal(older, swipes: 16).waitToAppear().tap()
        older.waitToDisappear()
        XCTAssertTrue(app.buttons["jobs.history.history-audit-13"].waitForExistence(timeout: 5))
        let oldest = app.buttons["jobs.history.history-audit-13"]
        if variant == "largetext" {
            app.reveal(oldest, swipes: 16).tap()
        } else {
            let strip = app.scrollViews["jobs.history.strip"]
            app.reveal(strip, swipes: 16)
            for _ in 0..<12 {
                if oldest.isHittable { break }
                strip.swipeLeft()
            }
            XCTAssertTrue(oldest.isHittable)
            oldest.tap()
        }
        app.navigationBars["Run details"].waitToAppear()
        app.navigationBars.buttons.firstMatch.tap()
        XCTAssertFalse(older.exists)
        app.navigationBars.buttons.firstMatch.tap()
        app.reveal(app.buttons["jobs.recurring.cal-first"]).tap()
        revealFirstRunCopy(app.staticTexts["No run recorded yet."], in: app).waitToAppear()
        app.reveal(app.buttons["jobs.history.expand"]).tap()
        app.reveal(app.staticTexts["No retained runs recorded."]).waitToAppear()
        capture(app, "\(variant)--first-run-history")
        app.terminate()
    }

    /// The empty section follows the tall schedule card. Scroll only to reveal
    /// its copy, reversing direction if a gesture moves it above the visible area.
    private func revealFirstRunCopy(_ text: XCUIElement, in app: XCUIApplication) -> XCUIElement {
        for attempt in 0...6 {
            let top = app.navigationBars.firstMatch.frame.maxY
            let bottom = app.tabBars.firstMatch.exists ? app.tabBars.firstMatch.frame.minY : app.frame.maxY
            if text.exists {
                let frame = text.frame
                if frame.minY >= top, frame.maxY <= bottom, text.isHittable { return text }
                if frame.midY < top {
                    guard attempt < 6 else { break }
                    app.swipeDown(velocity: .slow)
                    continue
                }
            }
            guard attempt < 6 else { break }
            app.swipeUp(velocity: .slow)
        }
        XCTFail("First-run copy did not become visible after bounded scrolling")
        return text
    }

    /// Retain the raw audit independently of functional evidence. The original
    /// d5ce run failed on the shared Jobs tab's Dynamic Type support.
    func testUnfilteredRecurringHistoryAudit() throws {
        continueAfterFailure = false
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.reveal(app.buttons["jobs.recurring.cal-audit"]).tap()
        app.reveal(app.buttons["jobs.history.expand"]).tap()
        app.reveal(app.buttons["jobs.history.history-audit-0"]).waitToAppear()
        try app.performAccessibilityAudit()
    }

    private func capture(_ app: XCUIApplication, _ name: String) {
        let attachment = XCTAttachment(screenshot: app.screenshot())
        attachment.name = name
        attachment.lifetime = .keepAlways
        add(attachment)
    }
}
