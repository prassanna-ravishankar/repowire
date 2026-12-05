import XCTest

/// Presentation only. No answer, send, permission selection or routing mutation.
@MainActor
final class InboxPresentationTests: XCTestCase {
    private let longName = "Storage migration and compatibility verification across release environments"

    func testBaselineNormalInbox() {
        continueAfterFailure = false
        let app = launch("normal")
        capture(app, "normal--questions-first-viewport")
        messages(app, variant: "normal", handoff: false)
        app.terminate()
    }

    func testCandidateInboxAtThreeVariants() {
        continueAfterFailure = false
        for variant in ["normal", "dark", "accessibility-xxxl"] {
            let app = launch(variant)
            capture(app, "\(variant)--questions-first-viewport")
            let approval = app.element("question.ask-backend-1")
            visible(approval.staticTexts[longName], app: app)
            XCTAssertTrue(approval.staticTexts["Needs you · Permission request · studio"].exists)
            XCTAssertTrue(approval.buttons["question.deny"].exists)
            XCTAssertTrue(approval.buttons["question.allow"].exists)
            let more = visible(approval.buttons["question.more"], app: app)
            more.tap()
            XCTAssertTrue(app.buttons["Always allow"].waitForExistence(timeout: 3))
            capture(app, "\(variant)--permission-extra-options")
            // Close the native menu by tapping outside it; never select an answer.
            app.navigationBars.firstMatch.tap()

            let remote = app.element("question.ask-presentation-remote")
            visible(remote.staticTexts[longName], app: app)
            XCTAssertTrue(remote.staticTexts["Needs you · build-box"].exists)
            capture(app, "\(variant)--remote-identity-markdown")
            visible(remote.buttons["question.ack"], app: app)
            capture(app, "\(variant)--remote-controls")

            let missing = app.element("question.ask-presentation-missing")
            visible(missing.staticTexts["Archived verification sender"], app: app)
            XCTAssertTrue(missing.staticTexts["Needs you"].exists)
            capture(app, "\(variant)--missing-peer")

            let choice = app.element("question.ask-docs-1")
            visible(choice.buttons["question.option.hosted"], app: app)
            XCTAssertTrue(choice.buttons["question.option.self"].exists)
            capture(app, "\(variant)--plain-choice")

            let busy = app.element("question.ask-presentation-busy")
            visible(busy.buttons["question.ack"], app: app)
            XCTAssertFalse(busy.buttons["question.ack"].isEnabled)
            capture(app, "\(variant)--busy")

            let plain = app.element("question.ask-infra-1")
            visible(plain.buttons["question.ack"], app: app)
            let field = visible(plain.descendants(matching: .any)["question.reply"], app: app)
            XCTAssertTrue(field.isEnabled)
            XCTAssertFalse(plain.buttons["Send"].isEnabled)
            capture(app, "\(variant)--free-text-controls")
            messages(app, variant: variant, handoff: true)
            app.terminate()
        }
    }

    private func launch(_ variant: String) -> XCUIApplication {
        let app = XCUIApplication.fixtures(
            appearance: variant == "dark" ? "dark" : "light",
            textSize: variant == "accessibility-xxxl" ? "UICTContentSizeCategoryAccessibilityXXXL" : nil,
            extra: ["-inboxSamples"])
        app.launch()
        app.tab("Inbox")
        app.element("question.ask-backend-1").staticTexts[longName].waitToAppear()
        return app
    }

    private func messages(_ app: XCUIApplication, variant: String, handoff: Bool) {
        let unread = app.segmentedControls["inbox.filter"].buttons["Unread"]
        visible(unread, app: app).tap()
        let message = app.buttons["inbox.item.inb-4"].waitToAppear()
        XCTAssertTrue(message.label.contains("Slice 2 is the conversation view"))
        capture(app, "\(variant)--unread-messages")
        if handoff {
            visible(message, app: app).tap()
            let target = app.buttons["conversation.talkingTo"].waitToAppear()
            XCTAssertTrue(target.label.contains("Orchestrator"))
            XCTAssertTrue(app.tabBars.buttons["Conversation"].isSelected)
        }
    }

    /// Observe initial and every landing, reverse when above the visible list.
    /// Individual controls/text are targeted; a whole AX card can exceed a screen.
    @discardableResult
    private func visible(_ element: XCUIElement, app: XCUIApplication) -> XCUIElement {
        for step in 0...24 {
            let top = app.navigationBars.firstMatch.frame.maxY
            let bottom = app.tabBars.firstMatch.frame.minY
            if element.exists, element.isHittable, element.frame.minY >= top, element.frame.maxY <= bottom {
                return element
            }
            guard step < 24 else { break }
            let list = app.collectionViews.firstMatch
            let start = list.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5))
            let direction: CGFloat = element.exists && element.frame.minY < top ? 0.78 : 0.22
            start.press(forDuration: 0.05, thenDragTo: list.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: direction)))
        }
        XCTFail("Expected visible presentation target: \(element.identifier), frame \(element.frame)")
        return element
    }

    private func capture(_ app: XCUIApplication, _ name: String) {
        let attachment = XCTAttachment(screenshot: app.screenshot())
        attachment.name = name
        attachment.lifetime = .keepAlways
        add(attachment)
    }
}
