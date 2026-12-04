import XCTest

/// The actual Agents and Inbox rows, with no relay or conversation-scroll gate.
@MainActor
final class RowHierarchyTests: XCTestCase {
    func testNormalRows() {
        continueAfterFailure = false
        rows(variant: "normal", stress: false)
    }

    func testLongNamesAndStatesAtThreeTextVariants() {
        continueAfterFailure = false
        for variant in ["light", "dark", "largetext"] {
            rows(variant: variant, stress: true)
        }
    }

    private func rows(variant: String, stress: Bool) {
        let app = XCUIApplication.fixtures(
            appearance: variant == "dark" ? "dark" : "light",
            textSize: variant == "largetext" ? "UICTContentSizeCategoryAccessibilityXXXL" : nil,
            extra: stress ? ["-rowSamples"] : [])
        app.launch()
        app.tab("Agents")
        let orchestrator = app.buttons["peer.orchestrator"].waitToAppear()
        XCTAssertTrue(orchestrator.label.contains(stress ? "Orchestrator release and delivery coordination" : "Orchestrator"))
        XCTAssertTrue(orchestrator.label.contains("Coordinating the iOS redesign and the relay fix rollout"))
        XCTAssertTrue((orchestrator.label + (orchestrator.value as? String ?? "")).contains("claude-code"))
        capture(app, "\(variant)--agents")

        if stress {
            let working = XCTNSPredicateExpectation(
                predicate: NSPredicate(format: "label CONTAINS 'Working · studio'"), object: orchestrator)
            XCTAssertEqual(XCTWaiter.wait(for: [working], timeout: 5), .completed)
            let search = app.searchFields.firstMatch.waitToAppear()
            search.tap()
            search.typeText("backend\n")
            let waiting = app.buttons["peer.backend"].waitToAppear()
            let question = XCTNSPredicateExpectation(predicate: NSPredicate(format: "label CONTAINS 'Needs you'"), object: waiting)
            XCTAssertEqual(XCTWaiter.wait(for: [question], timeout: 5), .completed)
            XCTAssertTrue(waiting.label.contains("Backend storage migration and recovery"))
            capture(app, "\(variant)--waiting-agent")
            search.tap()
            search.typeText(String(repeating: XCUIKeyboardKey.delete.rawValue, count: "backend".count))
            search.typeText("reviewer\n")
            let offline = app.buttons["peer.reviewer"].waitToAppear()
            XCTAssertTrue(offline.label.contains("Reviewer compatibility and regression verification"))
            XCTAssertTrue(offline.label.contains("Last seen"))
            capture(app, "\(variant)--offline-agent")
            search.tap()
            search.typeText(String(repeating: XCUIKeyboardKey.delete.rawValue, count: "reviewer".count))
            search.typeText("gpu-runner\n")
            let remote = app.buttons["peer.gpu-runner"].waitToAppear()
            XCTAssertTrue(remote.label.contains("GPU performance and compatibility verification on build-box"))
            XCTAssertTrue(remote.label.contains("Online · build-box"))
            capture(app, "\(variant)--remote-agent")
            search.tap()
            search.typeText(String(repeating: XCUIKeyboardKey.delete.rawValue, count: "gpu-runner".count))
            search.typeText("web\n")
            let retained = app.buttons["peer.web"].waitToAppear()
            XCTAssertTrue(retained.label.contains("Dashboard empty states"))
            XCTAssertTrue(retained.label.contains("Working · studio"))
            XCTAssertFalse(retained.label.contains("Last seen"))
            capture(app, "\(variant)--offline-retained-turn")
        }

        app.tab("Inbox")
        app.segmentedControls["inbox.filter"].buttons["Unread"].waitToAppear().tap()
        let message = app.buttons["inbox.item.inb-4"].waitToAppear()
        XCTAssertTrue(message.label.contains(stress ? "Orchestrator release and delivery coordination" : "Orchestrator"))
        XCTAssertTrue(message.label.contains("Slice 2 is the conversation view"))
        capture(app, "\(variant)--inbox-messages")
        // The row still opens its exact home conversation via the existing handoff.
        XCTAssertTrue(message.isHittable)
        message.tap()
        let target = app.buttons["conversation.talkingTo"].waitToAppear()
        XCTAssertTrue(target.label.contains(stress ? "Orchestrator release and delivery coordination" : "Orchestrator"))
        XCTAssertTrue(app.tabBars.buttons["Conversation"].isSelected)
        app.terminate()
    }

    private func capture(_ app: XCUIApplication, _ name: String) {
        let attachment = XCTAttachment(screenshot: app.screenshot())
        attachment.name = name
        attachment.lifetime = .keepAlways
        add(attachment)
    }
}
