import XCTest

/// The pre-history product tree, with an unfiltered recurrence audit.
@MainActor
final class HistoryBaselineAuditTests: XCTestCase {
    func testUnfilteredRecurringBaselineAudit() throws {
        continueAfterFailure = false
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Jobs")
        app.reveal(app.buttons["jobs.recurring.cal-audit"]).tap()
        app.staticTexts["No final report yet."].waitToAppear()
        let attachment = XCTAttachment(screenshot: app.screenshot())
        attachment.name = "baseline--recurring-before-raw-audit"
        attachment.lifetime = .keepAlways
        add(attachment)
        try app.performAccessibilityAudit()
    }
}
