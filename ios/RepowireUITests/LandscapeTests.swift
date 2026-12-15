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

    private func sideways(_ textSize: String? = nil, extra: [String] = []) -> XCUIApplication {
        XCUIDevice.shared.orientation = .portrait
        let app = XCUIApplication.fixtures(textSize: textSize, extra: extra)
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
        XCTAssertTrue(allow.appears(within: 5), "\(place): Allow exists", file: file, line: line)
        // Chat pins the ask once it has measured the card: wait for it to settle.
        let top0 = app.segmentedControls["view.switch"].frame.maxY
        let settled = NSPredicate { _, _ in allow.isHittable && allow.frame.minY >= top0 }
        _ = UIWait.wait(for: [XCTNSPredicateExpectation(predicate: settled, object: nil)], 3)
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
            if open.appears(within: 2) { open.tap() }
            assertAnswersInView(app, in: app, "Chat, \(label)")
            app.tab("Agents")
            app.openAgent("backend")
            app.buttons["agent.info"].waitToAppear()
            // Chat's copy of the card stays in the tree: look in Needs you.
            assertAnswersInView(app, in: app.element("agent.needsYou").waitToAppear(), "Expanded, \(label)")
            app.terminate()
        }
    }

    /// On its side at the largest text, with an approval pinned, the
    /// composer sits whole above the tab bar (#1203): the bars and the card
    /// fit the 402 pt, so the bottom bar doesn't run under the tab bar.
    func testTheComposerClearsTheTabBarWithAnApprovalPinnedOnItsSide() {
        let app = sideways(Self.largest)
        app.tab("Agents")
        app.openAgent("backend")
        app.element("agent.needsYou").waitToAppear()
        app.element("agent.needsYou").descendants(matching: .any)["question.allow"].waitToAppear()
        let composer = app.visibleComposer().waitToRest()
        // The tab bar's frame is its whole band, margin included; its
        // buttons are the floating pill you see.
        let pill = app.tabBars.buttons["Agents"].frame
        XCTAssertLessThanOrEqual(composer.frame.maxY, pill.minY, "Composer \(composer.frame) above the tab bar's pill \(pill)")
    }

    /// On its side the view switch sits in the navigation bar beside the
    /// title, not on a row of its own below it (#1195): the header ends with
    /// the bar, and the switch never meets the title or the status line.
    func testTheViewSwitchSitsInTheBarOnItsSide() {
        for size in [nil, Self.largest] {
            let app = sideways(size)
            let label = size == nil ? "default" : "largest"
            app.chat(with: "backend")
            assertSwitchInTheBar(app, "Chat, \(label)")
            app.tab("Agents")
            app.openAgent("backend")
            app.buttons["agent.info"].waitToAppear()
            assertSwitchInTheBar(app, "Expanded, \(label)")
            app.terminate()
        }
    }

    /// With the switch beside it at the largest size, a long agent name
    /// still shows a readable start, not just an ellipsis.
    func testALongNameKeepsAReadableStartBesideTheSwitchOnItsSide() {
        let app = sideways(Self.largest, extra: ["-rowSamples"])
        let name = "Backend storage migration and recovery"
        app.chat(with: "backend")
        assertReadableTitle(app, name, "Chat")
        app.tab("Agents")
        app.openAgent("backend")
        app.buttons["agent.info"].waitToAppear()
        assertReadableTitle(app, name, "Expanded")
    }

    private func assertReadableTitle(
        _ app: XCUIApplication, _ name: String, _ place: String, file: StaticString = #filePath, line: UInt = #line
    ) {
        app.segmentedControls["view.switch"].waitToAppear()
        let title = app.navigationBars.firstMatch.staticTexts[name]
        XCTAssertTrue(title.appears(within: 5), "\(place): the title is in the bar", file: file, line: line)
        title.waitToRest(file: file, line: line)
        // About ten letters of the headline at its largest bar size.
        XCTAssertGreaterThanOrEqual(
            title.frame.width, 120, "\(place): the title shows a readable start: \(title.frame)", file: file, line: line)
    }

    private func assertSwitchInTheBar(_ app: XCUIApplication, _ place: String, file: StaticString = #filePath, line: UInt = #line) {
        let toggle = app.segmentedControls["view.switch"].waitToAppear().waitToRest(file: file, line: line)
        let bar = app.navigationBars.firstMatch.frame
        let frame = toggle.frame
        XCTAssertLessThanOrEqual(frame.maxY, bar.maxY, "\(place): the switch \(frame) ends within the bar \(bar)", file: file, line: line)
        // A bar item's frame is its glass capsule, which can start a point
        // above the bar's own frame: hold its middle to the bar instead.
        XCTAssertTrue(bar.minY...bar.maxY ~= frame.midY, "\(place): the switch \(frame) is in the bar \(bar)", file: file, line: line)
        let modes = Set(["Simplified", "Expanded"])
        let texts = app.navigationBars.firstMatch.staticTexts.allElementsBoundByIndex
            .filter { !modes.contains($0.label) && !$0.frame.isEmpty }
        XCTAssertFalse(texts.isEmpty, "\(place): the title and status are in the bar", file: file, line: line)
        for text in texts {
            XCTAssertFalse(
                frame.intersects(text.frame), "\(place): the switch \(frame) clears '\(text.label)' \(text.frame)", file: file, line: line)
        }
    }

    /// Resting at the thread's end, an approval whose answers show shows
    /// its subject too, below the top bar, at every size: no one approves
    /// without seeing what (#1347). Upright here, on its side below: one
    /// launch per size each, as one test of ten launches ran past its
    /// allowance on CI (#1383).
    func testAnApprovalsSubjectShowsWheneverItsAnswersDoUpright() {
        assertSubjectAtEverySize(side: false)
    }

    func testAnApprovalsSubjectShowsWheneverItsAnswersDoOnItsSide() {
        assertSubjectAtEverySize(side: true)
    }

    private func assertSubjectAtEverySize(side: Bool, file: StaticString = #filePath, line: UInt = #line) {
        let sizes: [String?] = [
            nil, "UICTContentSizeCategoryXXXL", "UICTContentSizeCategoryAccessibilityM",
            "UICTContentSizeCategoryAccessibilityXL", Self.largest,
        ]
        for size in sizes {
            let app = side ? sideways(size) : XCUIApplication.fixtures(textSize: size)
            if !side { app.launch() }
            app.chat(with: "backend")
            assertSubjectWithAnswers(app, "\(side ? "On its side" : "Upright"), \(size ?? "default")", file: file, line: line)
            app.terminate()
        }
    }

    /// Pinned on its side, the approval goes back into the thread once the
    /// phone is upright again, where it has room: the last measure kept while
    /// pinned does not hold it there.
    func testAnApprovalPinnedOnItsSideReturnsToTheThreadUpright() {
        let app = sideways(Self.largest)
        app.chat(with: "backend")
        let pinned = app.element("chat.pinned")
        XCTAssertTrue(pinned.appears(within: 5), "On its side at the largest size the approval is pinned")
        XCTAssertTrue(pinned.descendants(matching: .any)["question.ask-backend-1"].exists, "The pinned card is the approval")
        XCUIDevice.shared.orientation = .portrait
        let back = UIWait.until(5, "the approval to leave the pinned strip") { !pinned.exists }
        XCTAssertTrue(back.held, "Upright the approval is back in the thread (\(back))")
        assertSubjectWithAnswers(app, "Upright again")
    }

    /// Wherever the approval's Allow is hittable, its title is below the top
    /// bar: the navigation bar and what hangs under it (the view switch and
    /// the open pill).
    private func assertSubjectWithAnswers(
        _ app: XCUIApplication, _ place: String, file: StaticString = #filePath, line: UInt = #line
    ) {
        let card = app.descendants(matching: .any).matching(identifier: "question.ask-backend-1").firstMatch.waitToAppear()
            .waitToRest(file: file, line: line)
        let allow = card.buttons["question.allow"]
        guard allow.exists, allow.isHittable else { return }
        let subject = card.staticTexts["Approval needed"].firstMatch
        var top = app.navigationBars.firstMatch.frame.maxY
        for hung in [app.segmentedControls["view.switch"], app.buttons["conversation.open"]] where hung.exists {
            top = max(top, hung.frame.maxY)
        }
        XCTAssertTrue(subject.exists, "\(place): the card has its title", file: file, line: line)
        XCTAssertGreaterThanOrEqual(
            subject.frame.minY, top, "\(place): Allow shows, so its title \(subject.frame) is below the top bar (\(top))",
            file: file, line: line)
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
        app.list("thread").waitForRowsToRest()
        let agents = app.tabBars.buttons["Agents"].waitToRest()
        XCTAssertTrue(agents.exists && agents.isHittable, "Agents in reach on its side")
        XCUIDevice.shared.orientation = .portrait
        app.tabBars.buttons["Agents"].waitToRest()
        XCTAssertNotEqual(app.tabBars.buttons["Chat"].value as? String, "Collapsed", "Whole again upright")
        XCTAssertTrue(app.tabBars.buttons["Agents"].isHittable, "Agents upright")
    }
}
