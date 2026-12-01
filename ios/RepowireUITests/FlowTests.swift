import XCTest

/// Functional coverage of the human's core jobs, run against FixtureMesh.
@MainActor
final class FlowTests: XCTestCase {
    override func setUp() {
        continueAfterFailure = false
    }

    func testOnboardingRejectsABadKeyThenConnects() {
        let app = XCUIApplication.fixtures(onboarding: true)
        app.launch()

        let connect = app.buttons["onboarding.connect"].waitToAppear()
        XCTAssertFalse(connect.isEnabled, "Connect must wait for a plausible key")

        let key = app.secureTextFields["onboarding.key"]
        key.tap()
        key.typeText("rw_wrong_key")
        XCTAssertTrue(connect.isEnabled)
        connect.tap()
        app.element("onboarding.error").waitToAppear()

        key.tap()
        key.typeText(XCUIKeyboardKey.delete.rawValue.repeated(12) + "rw_test_demo")
        connect.tap()
        app.element("home.needsYou").waitToAppear()
    }

    func testHomeIsTheOrchestratorsConversation() {
        let app = XCUIApplication.fixtures()
        app.launch()

        // Found by role: the orchestrator's thread, with what needs you above it.
        app.buttons["conversation.info"].waitToAppear()
        XCTAssertTrue(app.bubble("From Telegram").exists, "A Telegram message reads as the human's own")
        app.buttons["home.needsYou"].tap()
        app.element("question.ask-backend-1").waitToAppear()
    }

    func testAnAskWaitsForItsReply() {
        let app = XCUIApplication.fixtures()
        app.launch()

        let field = app.textViews["composer.text"].waitToAppear()
        field.tap()
        field.typeText("Status of the relay fix?")
        app.buttons["composer.send"].tap()
        app.bubble("Status of the relay fix?").waitToAppear()
        // The fixture orchestrator acks with a reply a moment later.
        app.bubble("Got it. Looking now; I'll report back here.").waitToAppear()
        // The reply closes the wait (the status line fades out).
        app.element("conversation.waiting").waitToDisappear()
    }

    func testAnAnswerShowsAsYourMessageLinkedToTheQuestion() {
        let app = XCUIApplication.fixtures()
        app.launch()
        // Docs asks which relay host to use, in its own thread.
        app.tab("Agents")
        app.reveal(app.buttons["peer.docs"]).tap()
        app.buttons["question.option.hosted"].waitToAppear().tap()
        // Your answer shows as your message, with a link row back to the question.
        app.bubble("repowire.io").waitToAppear()
        app.element("conversation.replyHint").waitToAppear().tap()
    }

    func testApprovingAToolCallClearsIt() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Inbox")

        let card = app.element("question.ask-backend-1").waitToAppear()
        card.buttons["question.allow"].tap()
        card.waitToDisappear()
        XCTAssertTrue(app.element("question.ask-docs-1").exists, "Only the answered question closes")
    }

    func testOpeningAMessageMarksItRead() {
        let app = XCUIApplication.fixtures()
        app.launch()

        app.tab("Inbox")
        app.element("question.ask-backend-1").waitToAppear()
        // Below the two open questions, so below the fold on a phone.
        let row = app.reveal(app.element("inbox.item.inb-1"), in: app.collectionViews.firstMatch, swipes: 2)
        XCTAssertTrue(row.label.contains("Unread"), "The infra notice lists under Messages, unread")
        row.tap()
        app.textViews["composer.text"].waitToAppear()
        app.navigationBars.element.buttons.firstMatch.tap()
        XCTAssertFalse(app.element("inbox.item.inb-1").waitToAppear().label.contains("Unread"), "Opening it marks it read")
    }

    func testDenyingAToolCallClearsIt() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Inbox")

        let card = app.element("question.ask-backend-1").waitToAppear()
        card.buttons["question.deny"].tap()
        card.waitToDisappear()
    }

    func testChoosingAnOptionAnswersTheQuestion() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Inbox")

        let card = app.element("question.ask-docs-1").waitToAppear()
        card.buttons["question.option.hosted"].tap()
        card.waitToDisappear()
    }

    func testMessagingAPeerShowsInItsConversation() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.buttons["peer.web"].waitToAppear().tap()

        let field = app.textViews["composer.text"].waitToAppear()
        XCTAssertFalse(app.buttons["composer.send"].isEnabled, "Send waits for text")
        field.tap()
        field.typeText("Ship the empty states")
        app.buttons["composer.send"].tap()
        app.bubble("Ship the empty states").waitToAppear()
        XCTAssertEqual((field.value as? String) ?? "", "", "Composer clears after a successful send")
    }

    func testOfflinePeerCannotBeMessaged() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.swipeUp()
        app.buttons["peer.reviewer"].waitToAppear().tap()
        let field = app.textViews["composer.text"].waitToAppear()
        field.tap()
        field.typeText("Are you there?")
        XCTAssertFalse(app.buttons["composer.send"].waitToAppear().isEnabled, "An offline agent cannot be messaged")
    }

    func testCollapsingACircleHidesItsPeers() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        let backend = app.buttons["peer.backend"].waitToAppear()
        let circle = app.buttons["circle.repowire"].firstMatch

        circle.tap()
        backend.waitToDisappear()
        XCTAssertTrue(app.buttons["peer.infra"].exists, "Other circles stay open")

        circle.tap()
        backend.waitToAppear()
    }

    func testJobsAreGroupedByState() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Jobs")
        app.staticTexts["Nightly dependency audit"].waitToAppear().tap()
        app.navigationBars["Nightly dependency audit"].waitToAppear()
        app.navigationBars.buttons.firstMatch.tap()
        XCTAssertTrue(app.staticTexts["Flaky test triage"].waitToAppear().exists)
    }

    func testLongPressRepliesWithAQuote() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.buttons["conversation.info"].waitToAppear()
        // The message lifts with its menu: Copy, Select text, Reply, Share.
        // The newest of your messages, on screen at the bottom; your bubbles
        // sit on the trailing side of their row.
        app.bubble("What's left before the redesign ships").waitToAppear()
            .coordinate(withNormalizedOffset: CGVector(dx: 0.9, dy: 0.5)).press(forDuration: 1)
        app.buttons["Select text"].waitToAppear()
        app.buttons["Reply"].tap()
        app.element("composer.reply").waitToAppear()
        app.buttons["composer.reply.dismiss"].tap()
        // Back to the orchestrator's open ask, or to no chip at all.
        XCTAssertFalse(app.staticTexts.matching(NSPredicate(format: "label BEGINSWITH 'Replying to \"'")).firstMatch.exists)
    }

    func testALongMessageStaysAboveTheKeyboard() {
        let app = XCUIApplication.fixtures()
        app.launch()
        let field = app.textViews["composer.text"].waitToAppear()
        field.tap()
        // Past the field's six lines it scrolls inside, the newest line in view.
        field.typeText((1...12).map { "Line \($0) of a long message" }.joined(separator: "\n"))
        let keyboard = app.keyboards.firstMatch.waitToAppear()
        XCTAssertLessThanOrEqual(field.frame.maxY, keyboard.frame.minY + 1, "The field sits above the keyboard")
    }

    func testReplyFromTheInboxOpensTheConversation() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Inbox")
        // An agent's message in the Inbox: Reply opens its thread, quoting it.
        let row = app.descendants(matching: .any).matching(NSPredicate(format: "identifier BEGINSWITH 'inbox.item.'")).firstMatch
        app.reveal(row).press(forDuration: 1)
        app.buttons["Reply"].waitToAppear().tap()
        app.element("composer.reply").waitToAppear()
    }

    func testAJumpButtonReturnsToTheNewestMessage() {
        let app = XCUIApplication.fixtures()
        app.launchArguments.append("-scrollProbe")
        app.launch()
        app.buttons["conversation.info"].waitToAppear()
        Thread.sleep(forTimeInterval: 2)
        let probe = app.element("debug.scroll").label
        print("scroll probe at rest: \(probe)")
        XCTAssertFalse(app.buttons["conversation.jump"].exists, "At the newest message there is nothing to jump to (\(probe))")
        app.swipeDown()
        app.swipeDown()
        Thread.sleep(forTimeInterval: 1)
        let up = app.element("debug.scroll").label
        XCTAssertTrue(app.buttons["conversation.jump"].waitForExistence(timeout: 5), "Scrolled up, the chip shows (\(up))")
        app.buttons["conversation.jump"].tap()
        // The scroll animates; a slow CI simulator can take several seconds.
        app.buttons["conversation.jump"].waitToDisappear(15)
        // No dismissed state: scrolling up again brings it back.
        app.swipeDown()
        app.swipeDown()
        app.buttons["conversation.jump"].waitToAppear().tap()
        app.buttons["conversation.jump"].waitToDisappear(15)
    }

    func testDisconnectReturnsToOnboarding() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.buttons["home.settings"].waitToAppear().tap()
        app.buttons["settings.disconnect"].waitToAppear().tap()
        app.sheets.buttons["Disconnect"].firstMatch.waitToAppear().tap()
        app.buttons["onboarding.connect"].waitToAppear()
    }

    func testTerminalShowsThePaneOrSaysWhyNot() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.reveal(app.buttons["peer.backend"]).tap()
        app.buttons["conversation.terminal"].waitToAppear().tap()
        XCTAssertTrue(
            app.element("terminal.screen").waitToAppear().label.contains("go test -race"), "The pane's text shows, escapes stripped")
        app.buttons["Close"].firstMatch.tap()
        app.navigationBars.buttons.element(boundBy: 0).tap()
        app.reveal(app.buttons["peer.docs"]).tap()
        app.buttons["conversation.terminal"].waitToAppear().tap()
        XCTAssertTrue(
            app.element("terminal.unavailable").waitToAppear().exists, "An agent without a pane says so, with the daemon's reason")
    }
}

extension String {
    fileprivate func repeated(_ count: Int) -> String { String(repeating: self, count: count) }
}
