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
        app.tab("Jobs")
        // This first row is visible on entry. The shared upward-only reveal
        // can scroll its tall accessibility-size label past the viewport.
        let recurring = app.buttons["jobs.recurring.cal-audit"].waitToAppear()
        XCTAssertTrue(recurring.isHittable, "The initial recurring job must be reachable before navigation")
        recurring.tap()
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
        app.staticTexts["No run recorded yet."].waitToAppear()
        app.reveal(app.staticTexts["No retained runs recorded."]).waitToAppear()
        capture(app, "\(variant)--first-run-history")
        app.terminate()
    }

    /// Retain the raw audit independently of functional evidence. The original
    /// d5ce run failed on the shared Jobs tab's Dynamic Type support.
    func testUnfilteredRecurringHistoryAudit() throws {
        continueAfterFailure = false
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Jobs")
        app.reveal(app.buttons["jobs.recurring.cal-audit"]).tap()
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
