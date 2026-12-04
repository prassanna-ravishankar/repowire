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
        let sheet = app.otherElements["reply.sheet"].waitToAppear()
        sheet.descendants(matching: .any)["reply.original"].waitToAppear()
        expectDestination(app, prefix: "To GPU performance and compatibility verification on build-box")
        sheet.textViews["composer.text"].tap()
        sheet.textViews["composer.text"].typeText("I will review the report")
        expectDestination(app, prefix: "To GPU performance and compatibility verification on build-box")
        capture(app, "Remote quoted reply while typing")
        XCTAssertEqual(sheet.staticTexts.matching(identifier: "composer.destination").count, 1)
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
        // Launch-default seeds also work on the unchanged baseline. This probe
        // does not require the new destination text or an attachment debug hook;
        // files are observed if the candidate provides the opt-in sample.
        let app = XCUIApplication.fixtures(extra: [
            "-draft.p-orch", "Orchestrator saved draft", "-draft.p-docs", "Docs saved draft", "-recipientSampleAttachment",
        ])
        app.launch()
        app.textViews["composer.text"].waitToAppear()
        XCTAssertTrue(app.buttons["conversation.talkingTo"].label.contains("Every agent"))
        capture(app, "Draft A and selected files before viewing-scope change")
        XCTAssertEqual(app.textViews["composer.text"].value as? String, "Orchestrator saved draft")
        app.buttons["conversation.talkingTo"].tap()
        app.buttons["picker.docs"].waitToAppear().tap()
        XCTAssertTrue(app.buttons["conversation.talkingTo"].label.contains("Docs"))
        capture(app, "Per-peer saved draft transition ownership gate")
        // Saved draft B is the per-agent correctness gate. Selected files are
        // observation only: no new clear/transfer policy is asserted or applied.
        XCTAssertEqual(app.textViews["composer.text"].value as? String, "Docs saved draft")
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
        let scope = compositionScope(app)
        let text = scope.staticTexts["composer.destination"]
        let ready = NSPredicate { _, _ in
            let field = scope.textViews["composer.text"]
            guard text.exists, text.label.hasPrefix(prefix), text.isHittable, field.exists, field.isHittable else { return false }
            let frame = text.frame
            let input = field.frame
            let usable = self.usableBounds(app, scope: scope)
            return usable.contains(frame) && usable.contains(input) && frame.maxY <= input.minY
        }
        let result = XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: ready, object: nil)], timeout: 10)
        capture(app, prefix)
        XCTAssertEqual(result, .completed)
        XCTAssertEqual(
            scope.staticTexts.matching(identifier: "composer.destination").count, 1, "One identity line in the active composer")
        return text
    }

    private func capture(_ app: XCUIApplication, _ name: String) {
        let scope = compositionScope(app)
        let facts = XCTAttachment(
            string: """
                uptime=\(ProcessInfo.processInfo.systemUptime)
                window=\(app.frame) presentation=\(scope.identifier) bounds=\(scope.frame) usableBounds=\(usableBounds(app, scope: scope))
                keyboard \(sample(app.keyboards.firstMatch))
                navigation \(sample(scope.navigationBars.firstMatch))
                zoom \(sample(scope.segmentedControls["conversation.zoom"]))
                destination \(sample(scope.staticTexts["composer.destination"]))
                composer \(sample(scope.textViews["composer.text"]))
                viewing \(sample(scope.buttons["conversation.talkingTo"]))
                attachments \(sample(scope.descendants(matching: .any)["composer.attachment"]))
                unavailable \(sample(scope.staticTexts["composer.unavailable"]))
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

    private func usableBounds(_ app: XCUIApplication, scope: XCUIElement) -> CGRect {
        let window = app.frame.intersection(scope.frame)
        let nav = scope.navigationBars.firstMatch
        let zoom = scope.segmentedControls["conversation.zoom"]
        let keyboard = app.keyboards.firstMatch
        let top = max(window.minY, nav.exists ? nav.frame.maxY : window.minY, zoom.exists ? zoom.frame.maxY : window.minY)
        let bottom = min(window.maxY, keyboard.exists ? keyboard.frame.minY : window.maxY)
        guard bottom > top else { return .zero }
        return CGRect(x: window.minX, y: top, width: window.width, height: bottom - top)
    }

    /// A sheet and its underlying conversation legitimately keep separate
    /// composers. Query the active presentation, never firstMatch a destination.
    private func compositionScope(_ app: XCUIApplication) -> XCUIElement {
        let sheet = app.otherElements["reply.sheet"]
        return sheet.exists ? sheet : app
    }
}
