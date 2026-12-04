import XCTest

final class ComposerDraftTests: XCTestCase {
    override func setUpWithError() throws { continueAfterFailure = false }

    func testPeerSwitchKeepsEachEditedDraftAcrossRelaunch() {
        let app = XCUIApplication.fixtures(extra: ["-draftOwnershipSeed"])
        app.launch()
        expectDraft(app, "Orchestrator saved draft", viewing: "Every agent")
        append(" edited A", in: app)
        expectDraft(app, "Orchestrator saved draft edited A", viewing: "Every agent")
        choose("docs", in: app)
        expectDraft(app, "Docs saved draft", viewing: "Docs")
        append(" edited B", in: app)
        expectDraft(app, "Docs saved draft edited B", viewing: "Docs")
        choose("all", in: app)
        expectDraft(app, "Orchestrator saved draft edited A", viewing: "Every agent")
        // Viewing the same orchestrator directly must not replace its draft.
        choose("orchestrator", in: app)
        expectDraft(app, "Orchestrator saved draft edited A", viewing: "Orchestrator")
        choose("docs", in: app)
        expectDraft(app, "Docs saved draft edited B", viewing: "Docs")

        app.terminate()
        // No seed flag or draft launch defaults: these values must come from
        // the edits persisted by the first process, not launch-time overrides.
        app.launchArguments = XCUIApplication.fixtures().launchArguments
        app.launch()
        expectDraft(app, "Orchestrator saved draft edited A", viewing: "Every agent")
        choose("docs", in: app)
        expectDraft(app, "Docs saved draft edited B", viewing: "Docs")
    }

    private func append(_ suffix: String, in app: XCUIApplication) {
        let field = app.textViews["composer.text"]
        // These seeded, normal-size drafts occupy one line. Tap its trailing
        // whitespace so typing appends rather than placing a caret mid-word.
        field.coordinate(withNormalizedOffset: CGVector(dx: 0.95, dy: 0.5)).tap()
        field.typeText(suffix)
    }

    private func choose(_ peer: String, in app: XCUIApplication) {
        app.buttons["conversation.talkingTo"].tap()
        app.buttons["picker.\(peer)"].waitToAppear().tap()
    }

    private func expectDraft(_ app: XCUIApplication, _ expected: String, viewing: String) {
        let field = app.textViews["composer.text"]
        let header = app.buttons["conversation.talkingTo"]
        let ready = NSPredicate { _, _ in
            guard field.exists, field.isHittable, header.exists, header.label.contains(viewing),
                field.value as? String == expected
            else { return false }
            let keyboard = app.keyboards.firstMatch
            let window = app.frame
            let top = app.segmentedControls["conversation.zoom"]
            let bounds = CGRect(
                x: window.minX, y: top.exists ? top.frame.maxY : window.minY, width: window.width,
                height: (keyboard.exists ? keyboard.frame.minY : window.maxY) - (top.exists ? top.frame.maxY : window.minY))
            return bounds.contains(field.frame)
        }
        let result = XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: ready, object: nil)], timeout: 10)
        let facts = XCTAttachment(
            string: """
                expected=\(expected) viewing=\(viewing) uptime=\(ProcessInfo.processInfo.systemUptime)
                window=\(app.frame) header=\(header.exists ? header.label : "absent")
                field exists=\(field.exists) value=\(field.exists ? String(describing: field.value) : "absent")
                field frame=\(field.exists ? field.frame : .zero) hittable=\(field.exists && field.isHittable)
                keyboard exists=\(app.keyboards.firstMatch.exists) frame=\(app.keyboards.firstMatch.exists ? app.keyboards.firstMatch.frame : .zero)
                """
        )
        facts.name = "Draft ownership sequential observations"
        facts.lifetime = .keepAlways
        add(facts)
        let screen = XCTAttachment(screenshot: app.screenshot())
        screen.name = "Draft for \(viewing)"
        screen.lifetime = .keepAlways
        add(screen)
        XCTAssertEqual(result, .completed, "The visible input must show the selected peer's own saved text")
    }
}
