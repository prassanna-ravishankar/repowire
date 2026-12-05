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

    /// Only the largest-text boundary not completed by the original native gate.
    func testLargestTextRemainingSearchAndInbox() {
        continueAfterFailure = false
        let app = XCUIApplication.fixtures(textSize: "UICTContentSizeCategoryAccessibilityXXXL", extra: ["-rowSamples"])
        app.launch()
        app.tab("Agents")
        let search = app.searchFields.firstMatch.waitToAppear()
        setQuery("gpu-runner", in: search)
        let remote = app.buttons["peer.gpu-runner"].waitToAppear()
        XCTAssertTrue(remote.label.contains("Online · build-box"))
        app.reveal(app.buttons["agents.history"]).tap()
        app.buttons["agents.offline"].waitToAppear().tap()
        let retained = app.buttons["peer.web"].waitToAppear()
        XCTAssertTrue(retained.label.contains("Dashboard empty states"))
        XCTAssertTrue(retained.label.contains("Working · studio"))
        XCTAssertFalse(retained.label.contains("Last seen"))
        capture(app, "largetext--offline-retained-turn")
        inbox(app, variant: "largetext", stress: true)
        app.terminate()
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
            setQuery("backend", in: search)
            let waiting = app.buttons["peer.backend"].waitToAppear()
            let question = XCTNSPredicateExpectation(predicate: NSPredicate(format: "label CONTAINS 'Needs you'"), object: waiting)
            XCTAssertEqual(XCTWaiter.wait(for: [question], timeout: 5), .completed)
            XCTAssertTrue(waiting.label.contains("Backend storage migration and recovery"))
            capture(app, "\(variant)--waiting-agent")
            app.reveal(app.buttons["agents.history"]).tap()
            app.buttons["agents.offline"].waitToAppear().tap()
            let offline = app.buttons["peer.reviewer"].waitToAppear()
            XCTAssertTrue(offline.label.contains("Reviewer compatibility and regression verification"))
            XCTAssertTrue(offline.label.contains("Last seen"))
            capture(app, "\(variant)--offline-agent")
            app.navigationBars.buttons.firstMatch.tap()
            app.navigationBars.buttons.firstMatch.tap()
            setQuery("gpu-runner", in: search)
            let remote = app.buttons["peer.gpu-runner"].waitToAppear()
            XCTAssertTrue(remote.label.contains("GPU performance and compatibility verification on build-box"))
            XCTAssertTrue(remote.label.contains("Online · build-box"))
            capture(app, "\(variant)--remote-agent")
            app.reveal(app.buttons["agents.history"]).tap()
            app.buttons["agents.offline"].waitToAppear().tap()
            let retained = app.buttons["peer.web"].waitToAppear()
            XCTAssertTrue(retained.label.contains("Dashboard empty states"))
            XCTAssertTrue(retained.label.contains("Working · studio"))
            XCTAssertFalse(retained.label.contains("Last seen"))
            capture(app, "\(variant)--offline-retained-turn")
        }

        inbox(app, variant: variant, stress: stress)
        app.terminate()
    }

    /// Native clearing is independent of the insertion point selected by a tap.
    private func setQuery(_ query: String, in search: XCUIElement) {
        search.tap()
        let previous = search.value as? String ?? ""
        if !previous.isEmpty, previous != search.placeholderValue {
            search.buttons["Clear text"].waitToAppear().tap()
            let cleared = search.value as? String ?? ""
            XCTAssertTrue(cleared.isEmpty || cleared == search.placeholderValue)
        }
        search.typeText(query + "\n")
        XCTAssertEqual(search.value as? String, query)
    }

    private func inbox(_ app: XCUIApplication, variant: String, stress: Bool) {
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
    }

    private func capture(_ app: XCUIApplication, _ name: String) {
        let attachment = XCTAttachment(screenshot: app.screenshot())
        attachment.name = name
        attachment.lifetime = .keepAlways
        add(attachment)
    }
}
