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
        XCTAssertTrue(app.staticTexts["From Telegram"].exists, "A Telegram message reads as the human's own")
        app.buttons["home.needsYou"].tap()
        app.element("question.ask-backend-1").waitToAppear()
    }

    func testAnAskWaitsForItsReply() {
        let app = XCUIApplication.fixtures()
        app.launch()

        let field = app.textFields["composer.text"].waitToAppear()
        field.tap()
        field.typeText("Status of the relay fix?")
        app.buttons["composer.send"].tap()
        app.staticTexts["Status of the relay fix?"].waitToAppear()
        // The fixture orchestrator acks with a reply a moment later.
        app.staticTexts["Got it. Looking now; I'll report back here."].waitToAppear()
        XCTAssertFalse(app.element("conversation.waiting").exists, "The reply closes the wait")
    }

    func testApprovingAToolCallClearsIt() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Inbox")

        let card = app.element("question.ask-backend-1").waitToAppear()
        // The badge counts only what needs you: the two open questions.
        XCTAssertEqual(app.tabBars.buttons["Inbox"].value as? String, "2 items")
        card.buttons["question.allow"].tap()
        card.waitToDisappear()
        XCTAssertTrue(app.element("question.ask-docs-1").exists, "Only the answered question closes")
    }

    func testOpeningAMessageMarksItRead() {
        let app = XCUIApplication.fixtures()
        app.launch()

        app.tab("Inbox")
        app.element("question.ask-backend-1").waitToAppear()
        let row = app.element("inbox.item.inb-1")
        XCTAssertTrue(row.label.contains("Unread"), "The infra notice lists under Messages, unread")
        row.tap()
        app.textFields["composer.text"].waitToAppear()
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

        let field = app.textFields["composer.text"].waitToAppear()
        XCTAssertFalse(app.buttons["composer.send"].exists, "Send appears once there is text, as in Messages")
        field.tap()
        field.typeText("Ship the empty states")
        app.buttons["composer.send"].tap()
        app.staticTexts["Ship the empty states"].waitToAppear()
        XCTAssertEqual(field.value as? String, "Ask web", "Composer clears after a successful send")
    }

    func testOfflinePeerCannotBeMessaged() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.swipeUp()
        app.buttons["peer.reviewer"].waitToAppear().tap()
        let field = app.textFields["composer.text"].waitToAppear()
        field.tap()
        field.typeText("Are you there?")
        XCTAssertFalse(app.buttons["composer.send"].waitToAppear().isEnabled, "An offline agent cannot be messaged")
    }

    func testCollapsingACircleHidesItsPeers() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        let backend = app.buttons["peer.backend"].waitToAppear()
        let circle = app.element("circle.repowire")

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

    func testAJumpButtonReturnsToTheNewestMessage() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.buttons["conversation.info"].waitToAppear()
        XCTAssertFalse(app.buttons["conversation.jump"].exists, "At the newest message there is nothing to jump to")
        app.swipeDown()
        app.swipeDown()
        app.buttons["conversation.jump"].waitToAppear().tap()
        app.buttons["conversation.jump"].waitToDisappear()
    }

    func testDisconnectReturnsToOnboarding() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.buttons["home.settings"].waitToAppear().tap()
        app.buttons["settings.disconnect"].waitToAppear().tap()
        app.sheets.buttons["Disconnect"].firstMatch.waitToAppear().tap()
        app.buttons["onboarding.connect"].waitToAppear()
    }
}

extension String {
    fileprivate func repeated(_ count: Int) -> String { String(repeating: self, count: count) }
}
