import XCTest

/// A phone on its side has about 400 pt of height. The pinned approval
/// still shows its answers, clear of the bars, and the thread keeps room.
@MainActor
final class LandscapeTests: XCTestCase {
    private static let largest = "UICTContentSizeCategoryAccessibilityXXXL"

    override func tearDown() {
        XCUIDevice.shared.orientation = .portrait
        super.tearDown()
    }

    private func sideways(_ textSize: String? = nil) -> XCUIApplication {
        XCUIDevice.shared.orientation = .portrait
        let app = XCUIApplication.fixtures(textSize: textSize)
        app.launch()
        XCUIDevice.shared.orientation = .landscapeLeft
        return app
    }

    /// The card's answers are hittable, below the view switch and above the composer.
    private func assertAnswersInView(
        _ app: XCUIApplication, in scope: XCUIElement, _ place: String, file: StaticString = #filePath, line: UInt = #line
    ) {
        let card = scope.descendants(matching: .any)["question.ask-backend-1"].waitToAppear()
        let allow = card.buttons["question.allow"]
        XCTAssertTrue(allow.waitForExistence(timeout: 5), "\(place): Allow exists", file: file, line: line)
        // Chat pins the ask once it has measured the card: wait for it to settle.
        let top0 = app.segmentedControls["view.switch"].frame.maxY
        let settled = NSPredicate { _, _ in allow.isHittable && allow.frame.minY >= top0 }
        _ = XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: settled, object: nil)], timeout: 3)
        let top = app.segmentedControls["view.switch"].frame.maxY
        let bottom = app.visibleComposer(file: file, line: line).frame.minY
        XCTAssertTrue(allow.isHittable, "\(place): Allow is hittable: \(allow.frame)", file: file, line: line)
        XCTAssertGreaterThanOrEqual(allow.frame.minY, top, "\(place): Allow below the view switch", file: file, line: line)
        XCTAssertLessThanOrEqual(allow.frame.maxY, bottom, "\(place): Allow above the composer", file: file, line: line)
    }

    func testAnApprovalsAnswersStayInViewOnItsSide() {
        for size in [nil, Self.largest] {
            let app = sideways(size)
            let label = size == nil ? "default" : "largest"
            app.chat(with: "backend")
            // In Chat the approval is a thread row: "1 open", shown while it
            // is out of view, takes you to it.
            app.descendants(matching: .any)["question.ask-backend-1"].waitToAppear()
            let open = app.buttons["conversation.open"]
            if open.waitForExistence(timeout: 2) { open.tap() }
            assertAnswersInView(app, in: app, "Chat, \(label)")
            app.tab("Agents")
            app.reveal(app.buttons["peer.backend"]).tap()
            app.buttons["agent.info"].waitToAppear()
            // Chat's copy of the card stays in the tree: look in Needs you.
            assertAnswersInView(app, in: app.element("agent.needsYou").waitToAppear(), "Expanded, \(label)")
            app.terminate()
        }
    }

    /// On its side the composer grows to two lines, not six, so a long
    /// draft leaves the thread its room.
    func testTheComposerGrowsToTwoLinesOnItsSide() {
        for size in [nil, Self.largest] {
            let app = sideways(size)
            app.chat(with: "orchestrator")
            let field = app.textViews["composer.text"].waitToAppear()
            field.tap()
            app.keyboards.firstMatch.waitToAppear()
            let one = app.visibleComposer().frame.height
            field.typeText((1...6).map { "Line \($0)" }.joined(separator: "\n"))
            let grown = app.visibleComposer().frame.height
            let place = size ?? "the default size"
            XCTAssertGreaterThan(grown, one + 1, "The composer grows at \(place)")
            XCTAssertLessThan(grown, one * 2, "Two lines at most at \(place): \(one) to \(grown)")
            app.terminate()
        }
    }

    /// On its side the tab bar stays whole as the thread scrolls, as it does
    /// upright (#1181): Agents in reach, and whole again when turned back.
    func testTheTabBarKeepsAgentsOnItsSide() {
        let app = sideways()
        app.textViews["composer.text"].waitToAppear()
        for _ in 0..<3 { app.swipeUp() }
        for _ in 0..<2 { app.swipeDown() }
        Thread.sleep(forTimeInterval: 1)
        let agents = app.tabBars.buttons["Agents"]
        XCTAssertTrue(agents.exists && agents.isHittable, "Agents in reach on its side")
        XCUIDevice.shared.orientation = .portrait
        Thread.sleep(forTimeInterval: 1)
        XCTAssertNotEqual(app.tabBars.buttons["Chat"].value as? String, "Collapsed", "Whole again upright")
        XCTAssertTrue(app.tabBars.buttons["Agents"].isHittable, "Agents upright")
    }
}
