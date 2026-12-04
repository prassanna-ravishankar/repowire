import XCTest

/// Affected history evidence, independent of conversation and Inbox fixtures.
@MainActor
final class JobRunHistoryTests: XCTestCase {
    func testRecordedRunsOpenRealDetailsAndKeepOlderPages() throws {
        continueAfterFailure = false
        for variant in ["light", "dark", "largetext"] {
            let app = XCUIApplication.fixtures(
                appearance: variant == "dark" ? "dark" : "light",
                textSize: variant == "largetext" ? "UICTContentSizeCategoryAccessibilityXXXL" : nil)
            app.launch()
            app.tab("Jobs")
            app.reveal(app.buttons["jobs.recurring.cal-audit"]).tap()
            let newest = app.buttons["jobs.history.history-audit-0"]
            app.reveal(newest).waitToAppear()
            XCTAssertGreaterThanOrEqual(newest.frame.height, 44)
            try app.performAccessibilityAudit()
            capture(app, "\(variant)--recorded-runs")
            newest.tap()
            app.staticTexts["Checked dependencies; no new advisories recorded."].waitToAppear()
            app.navigationBars["Run details"].waitToAppear()
            try app.performAccessibilityAudit()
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
            app.terminate()
        }
    }

    private func capture(_ app: XCUIApplication, _ name: String) {
        let attachment = XCTAttachment(screenshot: app.screenshot())
        attachment.name = name
        attachment.lifetime = .keepAlways
        add(attachment)
    }
}
