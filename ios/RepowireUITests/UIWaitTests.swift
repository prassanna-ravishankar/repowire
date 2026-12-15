import XCTest

/// The waits themselves: what "at rest" means has to hold, or every check
/// built on it says less than it claims.
@MainActor
final class UIWaitTests: XCTestCase {
    /// At rest means two looks a poll apart that agree. The first look once
    /// counted against itself, so a moving row read as still at once (#1367).
    func testWaitToRestLooksTwiceAPollApart() {
        let app = XCUIApplication.fixtures()
        app.launch()
        let field = app.textViews["composer.text"].waitToAppear()
        let start = Date()
        field.waitToRest()
        let took = Date().timeIntervalSince(start)
        XCTAssertGreaterThanOrEqual(took, 0.3, "At rest after \(took) s: one look, not two a poll apart")
    }

    /// And it compares them: a sample that changes on every look never holds,
    /// and the failure names the last two.
    func testSteadyNeverHoldsWhileTheSampleChanges() {
        var looks = 0
        let result = UIWait.steady(1, "a counter", poll: 0.1) {
            looks += 1
            return looks
        }
        XCTAssertFalse(result.outcome.held, "A counter read as steady after \(looks) looks")
        XCTAssertEqual(result.previous, looks - 1)
        XCTAssertEqual(result.last, looks)
        XCTAssertGreaterThan(looks, 2, "It kept looking until the budget ran out")
    }

    /// A sample that holds still is steady on the second look, a poll later.
    func testSteadyHoldsOnTheSecondLook() {
        var looks = 0
        let result = UIWait.steady(1, "a constant", poll: 0.1) {
            looks += 1
            return 7
        }
        XCTAssertTrue(result.outcome.held)
        XCTAssertEqual(looks, 2)
    }
}
