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

    /// Two agreeing looks are a rest only a poll apart. A look that runs
    /// past the whole budget, as one query on CI's runner sometimes does,
    /// leaves them that far apart, so the wait starts again with a fresh
    /// budget and never compares across the stall (#1380, #1430). One stall
    /// then a rest holds: the stalled look's sample is never one of the two.
    func testSteadyStartsAgainAfterOneStalledLookAndHolds() {
        var looks = 0
        let result = UIWait.steady(0.5, "a look that stalls once", poll: 0.1) { () -> Int in
            looks += 1
            if looks == 2 { Thread.sleep(forTimeInterval: UIWait.budget(0.6)) }  // unscaled: the stall itself, past the budget
            return looks <= 2 ? looks : 7
        }
        XCTAssertTrue(result.outcome.held, "One stalled look failed the wait: \(result.outcome)")
        XCTAssertEqual(looks, 4, "After the stall it looked twice afresh, a poll apart")
        XCTAssertTrue("\(result.outcome)".contains("after a stalled look"), "The outcome doesn't say it started again: \(result.outcome)")
    }

    /// A second stall fails the wait, and says a look stalled rather than
    /// that something kept moving.
    func testSteadyFailsWhenItsLooksStallTwiceAndSaysSo() {
        var looks = 0
        let result = UIWait.steady(0.5, "a look that stalls twice", poll: 0.1) { () -> Int in
            looks += 1
            if looks == 2 || looks == 4 { Thread.sleep(forTimeInterval: UIWait.budget(0.6)) }  // unscaled: each stall, past the budget
            return 7
        }
        XCTAssertFalse(result.outcome.held, "Two looks \(UIWait.budget(0.6)) s apart read as a rest")
        XCTAssertTrue("\(result.outcome)".contains("one look took"), "The failure doesn't name the stalled look: \(result.outcome)")
    }

    /// A look that cannot read the list fails the wait: an unreadable look
    /// once agreed with the next as an empty list, and read as still (#1376).
    /// Each look at a missing list retries for about 2 s, so the budget
    /// leaves room for two: a short one would fail for want of a second look.
    func testTheRowsOfAListThatIsNotThereNeverRest() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.textViews["composer.text"].waitToAppear()
        _ = XCTExpectFailure("A list that is not there has no rows to come to rest") {
            app.list("missing").waitForRowsToRest(10)
        }
    }

    /// The rows themselves are watched, not only the list's own children: a
    /// row that moves inside a still container moves what is compared (#1376).
    func testWhatRestsIncludesEachRowInView() throws {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.textViews["composer.text"].waitToAppear()
        let row = app.bubble("Slice 2 is the conversation view").waitToAppear()
        let frames = try app.list("thread").rowFrames()
        XCTAssertTrue(frames.contains(row.frame), "The row at \(row.frame) is not among the \(frames.count) frames compared")
    }
}
