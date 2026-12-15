import XCTest

/// A size measured from a layout must not feed back into that layout: a strip
/// sized from a room its own bar could stretch grew the room, which grew the
/// strip, and the app never went idle (#1233). Each screen that measures a
/// room is opened with an approval pinned, at the largest text size, upright
/// and on its side; once settled, its rooms may change at most twice more.
@MainActor
final class LayoutFeedbackTests: XCTestCase {
    private static let largest = "UICTContentSizeCategoryAccessibilityXXXL"

    override func setUp() {
        super.setUp()
        // A loop ends at the allowance, not the suite's five minutes.
        executionTimeAllowance = 120
    }

    override func tearDown() {
        XCUIDevice.shared.orientation = .portrait
        super.tearDown()
    }

    func testAMeasuredRoomSettlesInChatUpright() { assertSettles(.portrait) { $0.chat(with: "backend") } }
    func testAMeasuredRoomSettlesInChatOnItsSide() { assertSettles(.landscapeLeft) { $0.chat(with: "backend") } }
    func testAMeasuredRoomSettlesInExpandedUpright() { assertSettles(.portrait, open: Self.expanded) }
    func testAMeasuredRoomSettlesInExpandedOnItsSide() { assertSettles(.landscapeLeft, open: Self.expanded) }

    private static func expanded(_ app: XCUIApplication) {
        app.tab("Agents")
        app.openAgent("backend")
        app.element("agent.needsYou").waitToAppear(10)
    }

    private func assertSettles(
        _ orientation: UIDeviceOrientation, file: StaticString = #filePath, line: UInt = #line,
        open: (XCUIApplication) -> Void
    ) {
        XCUIDevice.shared.orientation = .portrait
        let app = XCUIApplication.fixtures(textSize: Self.largest, extra: ["-measureAudit"])
        app.launch()
        XCUIDevice.shared.orientation = orientation
        open(app)
        app.element("question.ask-backend-1").waitToAppear(10)
        let probe = app.element("debug.measureAudit")
        func changes() -> Int { Int(probe.value as? String ?? "") ?? -1 }
        // Settled: a rotation and a first layout take a few changes, then the
        // count holds. One that never holds is the loop this test looks for.
        let settling = UIWait.steady(5, "the measure count to settle", poll: 0.5) { changes() }
        XCTAssertTrue(
            settling.outcome.held, "The measure count kept changing: \(settling.previous ?? -1) then \(settling.last ?? -1)", file: file,
            line: line)
        let settled = changes()
        Thread.sleep(forTimeInterval: 3)  // unscaled: the window the count is measured over
        let later = changes()
        XCTAssertGreaterThanOrEqual(settled, 0, "The audit's count is readable", file: file, line: line)
        XCTAssertLessThanOrEqual(
            later - settled, 2, "A measured room kept changing after settling: \(settled) then \(later)", file: file, line: line)
    }
}
