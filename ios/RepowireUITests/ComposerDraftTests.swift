import XCTest

/// Each agent's chat keeps its own draft, across switches and relaunches.
@MainActor
final class ComposerDraftTests: XCTestCase {
    override func setUpWithError() throws { continueAfterFailure = false }

    func testEachAgentKeepsItsOwnDraftAcrossRelaunch() {
        let app = XCUIApplication.fixtures(extra: ["-draftOwnershipSeed"])
        app.launch()
        expectDraft(app, "Orchestrator saved draft", viewing: "orchestrator")
        append(" edited A", in: app)
        expectDraft(app, "Orchestrator saved draft edited A", viewing: "orchestrator")
        app.chat(with: "docs")
        expectDraft(app, "Docs saved draft", viewing: "docs")
        append(" edited B", in: app)
        expectDraft(app, "Docs saved draft edited B", viewing: "docs")
        app.chat(with: "orchestrator")
        expectDraft(app, "Orchestrator saved draft edited A", viewing: "orchestrator")

        app.terminate()
        // No seed: these values come from the edits the first process persisted.
        app.launchArguments = XCUIApplication.fixtures(extra: ["-keepDrafts"]).launchArguments
        app.launch()
        expectDraft(app, "Orchestrator saved draft edited A", viewing: "orchestrator")
        app.chat(with: "docs")
        expectDraft(app, "Docs saved draft edited B", viewing: "docs")
    }

    private func append(_ suffix: String, in app: XCUIApplication) {
        let field = app.textViews["composer.text"]
        // A one-line seeded draft: tap its trailing space so typing appends.
        field.coordinate(withNormalizedOffset: CGVector(dx: 0.95, dy: 0.5)).tap()
        field.typeText(suffix)
    }

    private func expectDraft(_ app: XCUIApplication, _ expected: String, viewing: String) {
        let field = app.textViews["composer.text"]
        let header = app.buttons["chat.switcher"]
        let ready = NSPredicate { _, _ in
            field.exists && field.isHittable && header.exists && header.label.localizedCaseInsensitiveContains(viewing)
                && field.value as? String == expected
        }
        let result = XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: ready, object: nil)], timeout: 10)
        XCTAssertEqual(
            result, .completed,
            "Expected '\(expected)' for \(viewing); header '\(header.exists ? header.label : "absent")', field '\(String(describing: field.value))'"
        )
    }
}
