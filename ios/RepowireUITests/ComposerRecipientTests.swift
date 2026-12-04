import XCTest

@MainActor
final class ComposerRecipientTests: XCTestCase {
    override func setUp() {
        super.setUp()
        continueAfterFailure = false
    }

    func testAggregateRecipientPersistsWhileTypingAndAllRemainsReadOnly() {
        let app = launch()
        let destination = expectDestination(app, prefix: "To Orchestrator")
        let field = app.textViews["composer.text"]
        XCTAssertEqual(field.value as? String, "Orchestrator saved draft")
        field.tap()
        field.typeText(" with a typed continuation")
        capture(app, "Aggregate typed destination")
        XCTAssertTrue(destination.label.hasPrefix("To Orchestrator"))
        XCTAssertTrue(app.buttons["conversation.talkingTo"].label.contains("Every agent"))
        XCTAssertLessThanOrEqual(destination.frame.maxY, field.frame.minY)
        app.segmentedControls["conversation.zoom"].buttons["All"].tap()
        capture(app, "All zoom has no composer")
        XCTAssertFalse(app.staticTexts["composer.destination"].exists)
        XCTAssertFalse(field.exists)
        XCTAssertFalse(app.staticTexts["composer.unavailable"].exists)
    }

    func testWrittenQuestionAndFilesUseOneEffectiveDestination() {
        let app = launch()
        openPeer("infra", app: app)
        expectDestination(app, prefix: "Reply to Infra")
        let field = app.textViews["composer.text"]
        field.tap()
        field.typeText("Keep the old staging relay for now")
        capture(app, "Written question answer")
        app.buttons["composer.reply.dismiss"].tap()
        expectDestination(app, prefix: "To Infra")
        XCTAssertEqual(field.value as? String, "Keep the old staging relay for now")
        app.terminate()

        let files = launch(extra: ["-recipientSampleAttachment"])
        openPeer("infra", app: files)
        expectDestination(files, prefix: "To Infra")
        capture(files, "Files use message destination")
        XCTAssertTrue(files.element("composer.attachment").exists)
        files.buttons["Remove recipient-fixture.txt"].waitToAppear().tap()
        expectDestination(files, prefix: "Reply to Infra")
        capture(files, "Removing files restores written-answer context")
    }

    func testRemoteQuotedReplyKeepsFullDestinationAtLargestText() {
        let app = launch(extra: ["-rowSamples"], textSize: "UICTContentSizeCategoryAccessibilityXXXL", appearance: "dark")
        openPeer("gpu-runner", app: app)
        let identity = expectDestination(app, prefix: "To GPU performance and compatibility verification on build-box")
        capture(app, "Remote full identity before reply")
        XCTAssertTrue(identity.label.hasSuffix("· build-box"))
        XCTAssertGreaterThanOrEqual(identity.frame.minX, app.frame.minX)
        XCTAssertLessThanOrEqual(identity.frame.maxX, app.frame.maxX)
        let original = app.bubble("The remote report is ready for review.")
        app.reveal(original).press(forDuration: 1)
        app.buttons["Reply"].waitToAppear().tap()
        app.element("reply.original").waitToAppear()
        expectDestination(app, prefix: "To GPU performance and compatibility verification on build-box")
        app.textViews["composer.text"].tap()
        app.textViews["composer.text"].typeText("I will review the report")
        capture(app, "Remote quoted reply while typing")
        XCTAssertEqual(app.staticTexts.matching(identifier: "composer.destination").count, 1)
    }

    func testOfflineAndLoadedUnavailableRecipientStayHonest() {
        let app = launch()
        openPeer("reviewer", app: app)
        expectDestination(app, prefix: "To Reviewer")
        app.staticTexts["composer.waits"].waitToAppear()
        capture(app, "Offline destination retains waiting context")
        app.terminate()

        let none = launch(extra: ["-withoutOrchestrator"])
        let unavailable = none.staticTexts["composer.unavailable"]
        unavailable.waitToAppear()
        capture(none, "Loaded roster without orchestrator")
        XCTAssertTrue(unavailable.label.contains("No orchestrator available"))
        XCTAssertFalse(none.textViews["composer.text"].exists)
        XCTAssertFalse(none.buttons["composer.send"].exists)
        none.segmentedControls["conversation.zoom"].buttons["All"].tap()
        capture(none, "All is read-only without orchestrator too")
        XCTAssertFalse(unavailable.exists)
        none.segmentedControls["conversation.zoom"].buttons["Direct"].tap()
        none.buttons["conversation.talkingTo"].tap()
        none.buttons["picker.docs"].waitToAppear().tap()
        expectDestination(none, prefix: "To Docs")
    }

    /// This is a separate ownership gate, not a claim that the recipient label
    /// fixes draft migration. A failure must be classified against the baseline;
    /// do not change draft/attachment state in this presentation-only feature.
    func testChangingViewingScopeRestoresTheDestinationBoundDraft() {
        let app = launch(extra: ["-recipientSampleAttachment"])
        expectDestination(app, prefix: "To Orchestrator")
        XCTAssertEqual(app.textViews["composer.text"].value as? String, "Orchestrator saved draft")
        app.buttons["conversation.talkingTo"].tap()
        app.buttons["picker.docs"].waitToAppear().tap()
        expectDestination(app, prefix: "To Docs")
        capture(app, "Per-peer saved draft transition ownership gate")
        // Fixture seeds both distinct saved drafts. Retaining the old text or
        // file under a new destination is evidence, never silently repaired here.
        XCTAssertEqual(app.textViews["composer.text"].value as? String, "Docs saved draft")
        XCTAssertFalse(app.element("composer.attachment").exists, "An old destination's file must not be silently retargeted")
    }

    private func launch(extra: [String] = [], textSize: String? = nil, appearance: String = "light") -> XCUIApplication {
        let app = XCUIApplication.fixtures(appearance: appearance, textSize: textSize, extra: ["-recipientSamples"] + extra)
        app.launch()
        return app
    }

    private func openPeer(_ name: String, app: XCUIApplication) {
        app.tab("Agents")
        let search = app.searchFields.firstMatch.waitToAppear()
        search.tap()
        search.typeText(name + "\n")
        app.buttons["peer.\(name)"].waitToAppear().tap()
    }

    @discardableResult
    private func expectDestination(_ app: XCUIApplication, prefix: String) -> XCUIElement {
        let text = app.staticTexts["composer.destination"]
        let ready = NSPredicate { _, _ in
            guard text.exists, text.label.hasPrefix(prefix), text.isHittable, app.textViews["composer.text"].exists else { return false }
            let frame = text.frame
            let window = app.frame
            return frame.minX >= window.minX && frame.maxX <= window.maxX && frame.minY >= window.minY
                && frame.maxY <= app.textViews["composer.text"].frame.minY
        }
        let result = XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: ready, object: nil)], timeout: 10)
        capture(app, prefix)
        XCTAssertEqual(result, .completed)
        XCTAssertEqual(
            app.staticTexts.matching(identifier: "composer.destination").count, 1, "One identity line, not duplicate reply context")
        return text
    }

    private func capture(_ app: XCUIApplication, _ name: String) {
        let facts = XCTAttachment(
            string: """
                uptime=\(ProcessInfo.processInfo.systemUptime)
                destination \(sample(app.staticTexts["composer.destination"]))
                composer \(sample(app.textViews["composer.text"]))
                viewing \(sample(app.buttons["conversation.talkingTo"]))
                attachments \(sample(app.element("composer.attachment")))
                unavailable \(sample(app.staticTexts["composer.unavailable"]))
                """
        )
        facts.name = "\(name) sequential observations"
        facts.lifetime = .keepAlways
        add(facts)
        let pixels = XCTAttachment(screenshot: app.screenshot())
        pixels.name = name
        pixels.lifetime = .keepAlways
        add(pixels)
    }

    private func sample(_ element: XCUIElement) -> String {
        guard element.exists else { return "exists=false" }
        return
            "exists=true label=\(element.label) value=\(String(describing: element.value)) frame=\(element.frame) hittable=\(element.isHittable)"
    }
}
