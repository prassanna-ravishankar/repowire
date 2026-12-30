import XCTest

/// Every UI test's app notes the touches it gets (#1384): a tap that shows
/// no effect then says whether it reached the app, in any test.
@MainActor
final class TouchReceiptTests: XCTestCase {
    /// A plain launch, without `-speechAudit`, keeps the trace and notes a
    /// tap's touches in it.
    func testEveryLaunchNotesTheTouchesItGets() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.textViews["composer.text"].waitToAppear().tap()
        let noted = UIWait.until(5, "the tap's touch in the trace") { app.trace.contains("Touch ended") }
        XCTAssertTrue(noted.held, "No touch noted: \(app.trace)")
    }
}
