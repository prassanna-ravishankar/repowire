import XCTest

@MainActor
final class ComposerRecipientTests: XCTestCase {
    override func setUp() {
        super.setUp()
        continueAfterFailure = false
    }

    func testAggregateRecipientPersistsWhileTypingAndAllRemainsReadOnly() {
        let app = launch(extra: ["-draftOwnershipSeed"])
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
        XCTAssertTrue(identity.label.hasSuffix("· build-box"))
        XCTAssertGreaterThanOrEqual(identity.frame.minX, app.frame.minX)
        XCTAssertLessThanOrEqual(identity.frame.maxX, app.frame.maxX)
        let original = remoteBody(app)
        original.press(forDuration: 1)
        let reply = app.buttons["Reply"]
        let appeared = reply.waitForExistence(timeout: 5)
        if !appeared {
            captureRemoteBody(app, "Reply menu absent after the sole body press", hierarchy: true)
        }
        XCTAssertTrue(appeared, "Reply must appear after one press; do not retry or substitute a target")
        reply.tap()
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

    private static let remoteNote = "The remote report is ready for review."

    private func remoteBody(_ app: XCUIApplication) -> XCUIElement {
        let bodies = app.staticTexts.matching(NSPredicate(format: "label == %@", Self.remoteNote))
        let ready = NSPredicate { _, _ in
            guard bodies.count == 1 else { return false }
            let body = bodies.element(boundBy: 0)
            guard body.exists, body.isHittable else { return false }
            return self.remoteBodyBounds(app).contains(body.frame)
        }
        let result = XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: ready, object: nil)], timeout: 10)
        captureRemoteBody(app, "Exact remote body before the sole press", hierarchy: result != .completed)
        XCTAssertEqual(result, .completed, "One exact, fully visible body is required; no parent or firstMatch fallback")
        return bodies.element(boundBy: 0)
    }

    private func remoteBodyBounds(_ app: XCUIApplication) -> CGRect {
        let usable = usableBounds(app, scope: app)
        let destinations = app.staticTexts.matching(identifier: "composer.destination")
        guard destinations.count == 1 else { return .zero }
        let destination = destinations.element(boundBy: 0)
        guard destination.exists, destination.frame.minY > usable.minY else { return .zero }
        return CGRect(x: usable.minX, y: usable.minY, width: usable.width, height: destination.frame.minY - usable.minY)
            .intersection(usable)
    }

    private func captureRemoteBody(_ app: XCUIApplication, _ name: String, hierarchy: Bool) {
        let leaves = app.staticTexts.matching(NSPredicate(format: "label == %@", Self.remoteNote)).allElementsBoundByIndex
        let groups = app.staticTexts.matching(NSPredicate(format: "label CONTAINS %@ AND label != %@", Self.remoteNote, Self.remoteNote))
            .allElementsBoundByIndex
        let destinations = app.staticTexts.matching(identifier: "composer.destination").allElementsBoundByIndex
        let facts = XCTAttachment(
            string: """
                uptime=\(ProcessInfo.processInfo.systemUptime) window=\(app.frame) readable=\(remoteBodyBounds(app))
                keyboard \(sample(app.keyboards.firstMatch))
                navigation \(sample(app.navigationBars.firstMatch))
                destination count=\(destinations.count) samples=\(destinations.prefix(10).map(sample))
                body count=\(leaves.count) samples=\(leaves.prefix(10).map(sample))
                parent/group count=\(groups.count) samples=\(groups.prefix(10).map(sample))
                \(hierarchy ? app.debugDescription : "")
                """
        )
        facts.name = "\(name) sequential observations"
        facts.lifetime = .keepAlways
        add(facts)
        let screen = XCTAttachment(screenshot: app.screenshot())
        screen.name = name
        screen.lifetime = .keepAlways
        add(screen)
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
