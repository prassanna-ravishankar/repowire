import XCTest

@MainActor
final class ComposerRecipientTests: XCTestCase {
    override func setUp() {
        super.setUp()
        continueAfterFailure = false
        XCUIDevice.shared.orientation = .portrait
    }

    override func tearDown() {
        XCUIDevice.shared.orientation = .portrait
        super.tearDown()
    }

    func testReplyComposerGrowsNaturallyAtOrdinaryText() {
        let app = launch()
        let prefix = "To Gpu runner on build-box"
        let sheet = openRemoteReply(app, prefix: prefix)
        expectDestination(app, prefix: prefix)
        let field = sheet.textViews["composer.text"]
        let initialHeight = field.frame.height
        let message = "Line one\nLine two\nEND929"
        field.tap()
        field.typeText(message)
        expectDestination(app, prefix: prefix)
        checkReplyLayout(app, sheet: sheet, name: "Ordinary natural growth and visible END929 caret") {
            field.value as? String == message && field.frame.height > initialHeight
        }
    }

    func testComponentReplyGrowsNaturallyAtOrdinaryText() {
        let app = launch(extra: ["-replyComponentFixture"])
        let prefix = "To Gpu runner on build-box"
        let sheet = componentReply(app)
        expectDestination(app, prefix: prefix)
        let field = sheet.textViews["composer.text"]
        let initialHeight = field.frame.height
        let message = "Line one\nLine two\nEND929"
        field.tap()
        field.typeText(message)
        expectDestination(app, prefix: prefix)
        checkReplyLayout(app, sheet: sheet, name: "Ordinary natural growth and visible END929 caret") {
            field.value as? String == message && field.frame.height > initialHeight
        }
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
        let prefix = "To GPU performance and compatibility verification on build-box"
        let sheet = openRemoteReply(app, prefix: prefix)
        expectDestination(app, prefix: prefix)
        let field = sheet.textViews["composer.text"]
        field.tap()
        field.typeText("I will review the report")
        expectDestination(app, prefix: prefix)
        captureReplyLayout(app, sheet: sheet, name: "Known-fit caption after original typing")
        let continuation = "\nFirst check\nSecond check\nEND929"
        field.typeText(continuation)
        expectDestination(app, prefix: prefix)
        checkReplyLayout(app, sheet: sheet, name: "Known-fit internal input scroll and visible END929 caret") {
            field.value as? String == "I will review the report" + continuation
        }
        XCTAssertEqual(sheet.staticTexts.matching(identifier: "composer.destination").count, 1)
    }

    func testComponentReplyKeepsFullDestinationAtLargestText() {
        let app = launch(
            extra: ["-rowSamples", "-replyComponentFixture"], textSize: "UICTContentSizeCategoryAccessibilityXXXL", appearance: "dark")
        let prefix = "To GPU performance and compatibility verification on build-box"
        let sheet = componentReply(app)
        expectDestination(app, prefix: prefix)
        let field = sheet.textViews["composer.text"]
        field.tap()
        field.typeText("I will review the report")
        expectDestination(app, prefix: prefix)
        captureReplyLayout(app, sheet: sheet, name: "Known-fit caption after original typing")
        let continuation = "\nFirst check\nSecond check\nEND929"
        field.typeText(continuation)
        expectDestination(app, prefix: prefix)
        checkReplyLayout(app, sheet: sheet, name: "Known-fit internal input scroll and visible END929 caret") {
            field.value as? String == "I will review the report" + continuation
        }
        XCTAssertEqual(sheet.staticTexts.matching(identifier: "composer.destination").count, 1)
    }

    func testOverflowingReplyContextAndExtremeCanvasStayReachable() {
        let app = launch(
            extra: ["-rowSamples", "-recipientOverflowSamples", "-recipientSampleAttachment"],
            textSize: "UICTContentSizeCategoryAccessibilityXXXL", appearance: "dark")
        let prefix = "To GPU performance and compatibility verification on build-box and archived report review"
        let sheet = openRemoteReply(app, prefix: prefix, note: "Ready.")
        let field = sheet.textViews["composer.text"]
        let destination = sheet.staticTexts["composer.destination"]
        let context = sheet.scrollViews["composer.context.scroll"]
        let whole = sheet.scrollViews["composer.scroll"]
        let contentCandidates = replyContent(in: sheet)
        let content = contentCandidates.element(boundBy: 0)
        let attach = sheet.buttons["composer.attach"]
        let send = sheet.buttons["composer.send"]
        checkReplyLayout(app, sheet: sheet, name: "Portrait context overflow with genuinely fitting outer content") {
            guard context.exists, whole.exists, contentCandidates.count == 1, content.exists, field.exists, destination.exists,
                attach.exists, send.exists, app.keyboards.firstMatch.exists,
                sheet.descendants(matching: .any)["composer.attachment"].exists
            else { return false }
            return destination.label == prefix + " · build-box"
                && destination.frame.height > context.frame.height
                && whole.frame.contains(content.frame) && whole.frame.contains(field.frame)
                && self.usableBounds(app, scope: sheet).contains(whole.frame)
                && field.isHittable && attach.isHittable && send.isHittable
        }
        let pinnedInput = field.frame
        context.swipeUp()
        checkReplyLayout(app, sheet: sheet, name: "User scrolled context to machine suffix; input stayed pinned") {
            let end = destination.frame.maxY
            return contentCandidates.count == 1 && end <= context.frame.maxY && end > context.frame.minY
                && field.frame == pinnedInput && whole.frame.contains(content.frame)
                && field.isHittable && attach.isHittable && send.isHittable
        }

        XCUIDevice.shared.orientation = .landscapeLeft
        checkReplyLayout(app, sheet: sheet, name: "Actual landscape canvas below usable input plus context minimum") {
            guard app.frame.width > app.frame.height, app.keyboards.firstMatch.exists,
                whole.exists, contentCandidates.count == 1, content.exists, context.exists, field.exists, attach.exists, send.exists,
                field.value as? String == ""
            else { return false }
            // The empty field is this landscape's actual usable line, not a
            // portrait-font assumption. Controls share its HStack, not an
            // additional height. The remaining chrome is observed, not guessed.
            let chrome = max(0, content.frame.height - context.frame.height - field.frame.height)
            let usableContext = max(attach.frame.height, send.frame.height)
            return content.frame.height > whole.frame.height
                && whole.frame.height < chrome + field.frame.height + usableContext
                && self.usableBounds(app, scope: sheet).contains(whole.frame)
        }
        whole.swipeDown()
        whole.swipeDown()
        checkReplyLayout(app, sheet: sheet, name: "Whole composition user scroll: identity beginning") {
            contentCandidates.count == 1 && destination.frame.minY >= whole.frame.minY && destination.frame.minY < whole.frame.maxY
                && destination.label == prefix + " · build-box"
        }
        // A slow half-viewport reading drag, rather than an offset write or a
        // fling that could skip the identity's final line.
        let start = whole.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.75))
        let end = whole.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.25))
        start.press(forDuration: 0.05, thenDragTo: end, withVelocity: .slow, thenHoldForDuration: 0.1)
        checkReplyLayout(app, sheet: sheet, name: "Whole composition user reading: machine suffix") {
            contentCandidates.count == 1 && destination.frame.maxY <= whole.frame.maxY && destination.frame.maxY > whole.frame.minY
        }
        whole.swipeUp()
        whole.swipeUp()
        checkReplyLayout(app, sheet: sheet, name: "Landscape keyboard, focus and empty caret BEFORE append") {
            app.keyboards.firstMatch.exists && field.value as? String == ""
                && whole.frame.contains(field.frame) && whole.frame.contains(attach.frame) && whole.frame.contains(send.frame)
                && field.isHittable && attach.isHittable && send.isHittable
        }
        // No tap/refocus: the preceding capture, not this append, is the
        // evidence of observed focus/caret after rotation. typeText may act implicitly.
        field.typeText("END929")
        checkReplyLayout(app, sheet: sheet, name: "Extreme canvas: reachable input and visible END929 caret") {
            field.value as? String == "END929" && whole.frame.contains(field.frame)
                && whole.frame.contains(attach.frame) && whole.frame.contains(send.frame)
                && field.isHittable && attach.isHittable && send.isHittable
        }
    }

    func testComponentOverflowContextAndExtremeCanvasStayReachable() throws {
        let app = launch(
            extra: ["-rowSamples", "-recipientOverflowSamples", "-replyComponentFixture"],
            textSize: "UICTContentSizeCategoryAccessibilityXXXL", appearance: "dark")
        let prefix = "To GPU performance and compatibility verification on build-box and archived report review"
        let sheet = componentReply(app)
        let field = sheet.textViews["composer.text"]
        let destination = sheet.staticTexts["composer.destination"]
        let context = sheet.scrollViews["composer.context.scroll"]
        let whole = sheet.scrollViews["composer.scroll"]
        let contentCandidates = replyContent(in: sheet)
        let content = contentCandidates.element(boundBy: 0)
        let attach = sheet.buttons["composer.attach"]
        let send = sheet.buttons["composer.send"]
        try prepareNativeKeyboardOnboarding(app, sheet: sheet)
        checkReplyLayout(app, sheet: sheet, name: "Portrait context overflow with genuinely fitting outer content") {
            guard context.exists, whole.exists, contentCandidates.count == 1, content.exists, field.exists, destination.exists,
                attach.exists, send.exists, app.keyboards.firstMatch.exists,
                let viewport = self.viewportSnapshot(app, sheet: sheet, content: content)
            else { return false }
            let readable = self.usableBounds(app, scope: sheet)
            return destination.label == prefix + " · build-box"
                && destination.frame.height > context.frame.height
                && content.frame.height <= viewport.height && content.frame.width == viewport.width
                && readable.contains(content.frame) && content.frame.contains(context.frame)
                && readable.contains(field.frame) && readable.contains(attach.frame) && readable.contains(send.frame)
                && context.frame.maxY <= field.frame.minY
                && field.isHittable && attach.isHittable && send.isHittable
        }
        let portrait = try XCTUnwrap(viewportSnapshot(app, sheet: sheet, content: content))
        let pinnedInput = field.frame
        context.swipeUp()
        checkReplyLayout(app, sheet: sheet, name: "User scrolled context to machine suffix; input stayed pinned") {
            let end = destination.frame.maxY
            return contentCandidates.count == 1 && end <= context.frame.maxY && end > context.frame.minY
                && field.frame == pinnedInput && self.usableBounds(app, scope: sheet).contains(content.frame)
                && field.isHittable && attach.isHittable && send.isHittable
        }

        XCUIDevice.shared.orientation = .landscapeLeft
        checkReplyLayout(app, sheet: sheet, name: "Actual landscape canvas below usable input plus context minimum") {
            guard app.frame.width > app.frame.height, app.keyboards.firstMatch.exists,
                whole.exists, contentCandidates.count == 1, content.exists, context.exists, field.exists, attach.exists, send.exists,
                field.value as? String == "",
                let viewport = self.viewportSnapshot(app, sheet: sheet, content: content),
                viewport.presentation == portrait.presentation, viewport.category == portrait.category
            else { return false }
            // The empty field is this landscape's actual usable line, not a
            // portrait-font assumption. Controls share its HStack, not an
            // additional height. The remaining chrome is observed, not guessed.
            let chrome = max(0, content.frame.height - context.frame.height - field.frame.height)
            let usableContext = max(attach.frame.height, send.frame.height)
            return content.frame.height > viewport.height
                && viewport.canvasHeight < chrome + field.frame.height + usableContext
                && viewport.height <= viewport.canvasHeight
                && viewport.height <= self.usableBounds(app, scope: sheet).height
        }
        dragReplyReadingArea(app, sheet: sheet, upwards: false)
        dragReplyReadingArea(app, sheet: sheet, upwards: false)
        checkReplyLayout(app, sheet: sheet, name: "Whole composition user scroll: identity beginning") {
            let readable = self.usableBounds(app, scope: sheet)
            return contentCandidates.count == 1 && destination.frame.minY >= readable.minY && destination.frame.minY < readable.maxY
                && destination.label == prefix + " · build-box"
        }
        // A slow half-viewport reading drag, rather than an offset write or a
        // fling that could skip the identity's final line.
        dragReplyReadingArea(app, sheet: sheet, upwards: true)
        checkReplyLayout(app, sheet: sheet, name: "Whole composition user reading: machine suffix") {
            let readable = self.usableBounds(app, scope: sheet)
            return contentCandidates.count == 1 && destination.frame.maxY <= readable.maxY && destination.frame.maxY > readable.minY
        }
        dragReplyReadingArea(app, sheet: sheet, upwards: true)
        dragReplyReadingArea(app, sheet: sheet, upwards: true)
        checkReplyLayout(app, sheet: sheet, name: "Landscape keyboard, focus and empty caret BEFORE append") {
            app.keyboards.firstMatch.exists && field.value as? String == ""
                && (field.value(forKey: "hasKeyboardFocus") as? Bool) == true
                && self.usableBounds(app, scope: sheet).contains(field.frame) && self.usableBounds(app, scope: sheet).contains(attach.frame)
                && self.usableBounds(app, scope: sheet).contains(send.frame)
                && field.isHittable && attach.isHittable && send.isHittable
        }
        // No tap/refocus: the preceding capture, not this append, is the
        // evidence of observed focus/caret after rotation. typeText may act implicitly.
        field.typeText("END929")
        checkReplyLayout(app, sheet: sheet, name: "Extreme canvas: reachable input and visible END929 caret") {
            field.value as? String == "END929" && self.usableBounds(app, scope: sheet).contains(field.frame)
                && self.usableBounds(app, scope: sheet).contains(attach.frame) && self.usableBounds(app, scope: sheet).contains(send.frame)
                && field.isHittable && attach.isHittable && send.isHittable
        }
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

    private struct ViewportSnapshot {
        let width: CGFloat
        let height: CGFloat
        let canvasHeight: CGFloat
        let presentation: String
        let category: String
    }

    private func viewportSnapshot(_ app: XCUIApplication, sheet: XCUIElement, content: XCUIElement) -> ViewportSnapshot? {
        let close = sheet.buttons.matching(identifier: "Close")
        guard close.count == 1, let value = close.element(boundBy: 0).value as? String,
            let data = value.data(using: .utf8), let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
            let width = object["width"] as? Double, let height = object["height"] as? Double,
            let canvasWidth = object["canvasWidth"] as? Double, let canvasHeight = object["canvasHeight"] as? Double,
            let orientation = object["orientation"] as? Int, let category = object["category"] as? String,
            let presentation = object["presentation"] as? String,
            let guideOrientation = object["guideOrientation"] as? Int,
            object["positivePhysicalCanvas"] as? Bool == true,
            let bounds = proofRectangle(object["containerBounds"]), let safe = proofRectangle(object["containerSafeArea"]),
            let guide = proofRectangle(object["keyboardGuide"]), let child = proofRectangle(object["childFrame"]),
            guideOrientation == orientation, bounds.width > 0, bounds.height > 0,
            child.minY == safe.minY, child.minX == safe.minX, child.maxX == safe.maxX,
            child.maxY == guide.minY, child.width == canvasWidth, child.height == canvasHeight,
            bounds.contains(child),
            [width, height, canvasWidth, canvasHeight].allSatisfy({ $0.isFinite && $0 > 0 }),
            orientation == XCUIDevice.shared.orientation.rawValue, canvasWidth >= width, canvasWidth <= app.frame.width,
            width == content.frame.width, !category.isEmpty, !presentation.isEmpty
        else { return nil }
        return ViewportSnapshot(width: width, height: height, canvasHeight: canvasHeight, presentation: presentation, category: category)
    }

    private func proofRectangle(_ value: Any?) -> CGRect? {
        guard let numbers = value as? [Double], numbers.count == 4, numbers.allSatisfy(\.isFinite),
            numbers[2] >= 0, numbers[3] >= 0
        else { return nil }
        return CGRect(x: numbers[0], y: numbers[1], width: numbers[2], height: numbers[3])
    }

    /// Physical reading gestures use the independently readable window, never
    /// an origin synthesized for the size-only viewport observation.
    private func dragReplyReadingArea(_ app: XCUIApplication, sheet: XCUIElement, upwards: Bool) {
        let readable = usableBounds(app, scope: sheet)
        let origin = app.coordinate(withNormalizedOffset: .zero)
        let lower = origin.withOffset(CGVector(dx: readable.midX, dy: readable.minY + readable.height * 0.75))
        let upper = origin.withOffset(CGVector(dx: readable.midX, dy: readable.minY + readable.height * 0.25))
        (upwards ? lower : upper).press(
            forDuration: 0.05, thenDragTo: upwards ? upper : lower, withVelocity: .slow, thenHoldForDuration: 0.1)
    }

    /// Explicit simulator environment preparation, separate from the layout proof.
    /// Only the observed native keyboard tutorial may receive one Continue tap.
    private func prepareNativeKeyboardOnboarding(_ app: XCUIApplication, sheet: XCUIElement) throws {
        let sentence = "Speed up your typing by sliding your finger across the letters to compose a word."
        let tutorials = app.staticTexts.matching(NSPredicate(format: "label == %@", sentence))
        let continues = app.buttons.matching(NSPredicate(format: "label == %@", "Continue"))
        captureKeyboardSetup(app, sheet: sheet, name: "Keyboard onboarding environment BEFORE setup")
        XCTAssertEqual(app.alerts.count, 0, "Unexpected alert blocks keyboard environment setup")
        if tutorials.count == 0 && continues.count == 0 {
            captureKeyboardSetup(app, sheet: sheet, name: "Keyboard onboarding absent; environment setup NO-OP")
            return
        }
        let ownerID = "UIContinuousPathIntroductionView"
        let owners = app.otherElements.matching(identifier: ownerID)
        let windows = app.windows.containing(.other, identifier: ownerID).containing(.keyboard, identifier: nil)
        XCTAssertEqual(tutorials.count, 1, "Unsupported keyboard tutorial identity; no action")
        XCTAssertEqual(continues.count, 1, "Ambiguous Continue; no action")
        XCTAssertEqual(app.keyboards.count, 1, "Keyboard ownership must be unique")
        XCTAssertEqual(owners.count, 1, "Observed native tutorial owner must be unique; no alternate container")
        XCTAssertEqual(windows.count, 1, "Tutorial owner and native Keyboard must share one actual AX window")
        let owner = owners.element(boundBy: 0)
        XCTAssertEqual(owner.staticTexts.matching(NSPredicate(format: "label == %@", sentence)).count, 1)
        let keyboard = app.keyboards.element(boundBy: 0)
        let button = owner.buttons.matching(NSPredicate(format: "label == %@", "Continue"))
        XCTAssertEqual(button.count, 1)
        XCTAssertTrue(button.element(boundBy: 0).isEnabled && button.element(boundBy: 0).isHittable)
        let destinations = sheet.staticTexts.matching(identifier: "composer.destination")
        let originals = sheet.descendants(matching: .any).matching(identifier: "reply.original")
        let content = replyContent(in: sheet)
        XCTAssertEqual(destinations.count, 1)
        XCTAssertEqual(originals.count, 1)
        XCTAssertEqual(content.count, 1)
        let destination = destinations.element(boundBy: 0).label
        let original = originals.element(boundBy: 0).label
        let before = try XCTUnwrap(viewportSnapshot(app, sheet: sheet, content: content.element(boundBy: 0)))
        let keyboardIdentifier = keyboard.identifier
        button.element(boundBy: 0).tap()  // Exactly one explicit environment action.
        let ready = NSPredicate { _, _ in
            guard tutorials.count == 0, continues.count == 0, sheet.exists, app.alerts.count == 0,
                app.keyboards.count == 1, destinations.count == 1, originals.count == 1, content.count == 1,
                app.keyboards.element(boundBy: 0).identifier == keyboardIdentifier,
                app.keyboards.element(boundBy: 0).isHittable,
                destinations.element(boundBy: 0).label == destination, originals.element(boundBy: 0).label == original,
                let after = self.viewportSnapshot(app, sheet: sheet, content: content.element(boundBy: 0))
            else { return false }
            return after.presentation == before.presentation && after.category == before.category
        }
        let result = XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: ready, object: nil)], timeout: 10)
        captureKeyboardSetup(app, sheet: sheet, name: "Keyboard onboarding environment AFTER sole Continue")
        XCTAssertEqual(result, .completed, "Keyboard onboarding must finish without changing the reply; no second tap or retry")
    }

    private func captureKeyboardSetup(_ app: XCUIApplication, sheet: XCUIElement, name: String) {
        captureReplyLayout(app, sheet: sheet, name: name)
        let hierarchy = XCTAttachment(string: "APP\n" + app.debugDescription + "\nSHEET\n" + sheet.debugDescription)
        hierarchy.name = name + " complete hierarchy"
        hierarchy.lifetime = .keepAlways
        add(hierarchy)
    }

    private func componentReply(_ app: XCUIApplication) -> XCUIElement {
        let sheet = app.otherElements["reply.sheet"].waitToAppear()
        captureReplyLayout(app, sheet: sheet, name: "Direct real component before strict leaf contract")
        XCTAssertEqual(sheet.textViews.matching(identifier: "composer.text").count, 1)
        XCTAssertEqual(sheet.scrollViews.matching(identifier: "composer.context.scroll").count, 1)
        XCTAssertEqual(sheet.buttons.matching(identifier: "composer.attach").count, 1)
        XCTAssertEqual(sheet.buttons.matching(identifier: "composer.send").count, 1)
        XCTAssertEqual(replyContent(in: sheet).count, 1)
        checkReplyLayout(app, sheet: sheet, name: "Current physical keyboard guide and child agreement before typing") { true }
        return sheet
    }

    private func openPeer(_ name: String, app: XCUIApplication) {
        app.tab("Agents")
        let search = app.searchFields.firstMatch.waitToAppear()
        search.tap()
        search.typeText(name + "\n")
        app.buttons["peer.\(name)"].waitToAppear().tap()
    }

    private func openRemoteReply(
        _ app: XCUIApplication, prefix: String, note: String = "The remote report is ready for review."
    ) -> XCUIElement {
        openPeer("gpu-runner", app: app)
        let identity = expectDestination(app, prefix: prefix)
        XCTAssertTrue(identity.label.hasSuffix("· build-box"))
        let original = remoteBody(app, note: note)
        original.press(forDuration: 1)
        let reply = app.buttons["Reply"]
        let appeared = reply.waitForExistence(timeout: 5)
        if !appeared {
            captureRemoteBody(app, "Reply menu absent after the sole body press", note: note, hierarchy: true)
        }
        XCTAssertTrue(appeared, "Reply must appear after one press; do not retry or substitute a target")
        reply.tap()
        let sheet = app.otherElements["reply.sheet"].waitToAppear()
        sheet.descendants(matching: .any)["reply.original"].waitToAppear()
        return sheet
    }

    private func checkReplyLayout(_ app: XCUIApplication, sheet: XCUIElement, name: String, condition: @escaping () -> Bool) {
        let ready = NSPredicate { _, _ in
            let content = self.replyContent(in: sheet)
            guard content.count == 1 else { return false }
            if app.launchArguments.contains("-replyComponentFixture"),
                self.viewportSnapshot(app, sheet: sheet, content: content.element(boundBy: 0)) == nil
            {
                return false
            }
            return condition()
        }
        let result = XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: ready, object: nil)], timeout: 10)
        captureReplyLayout(app, sheet: sheet, name: name)
        XCTAssertEqual(result, .completed, name)
    }

    /// Observe the native content owner, never give a layout-only ancestor an
    /// identifier that can override its accessible descendants. No interaction
    /// uses this query; conditions require its direct container to be unique.
    private func replyContent(in sheet: XCUIElement) -> XCUIElementQuery {
        sheet.scrollViews["composer.scroll"].children(matching: .other).containing(.textView, identifier: "composer.text")
    }

    private func captureReplyLayout(_ app: XCUIApplication, sheet: XCUIElement, name: String) {
        let field = sheet.textViews["composer.text"]
        let containers = replyContent(in: sheet).allElementsBoundByIndex
        let facts = XCTAttachment(
            string: """
                uptime=\(ProcessInfo.processInfo.systemUptime) orientation=\(XCUIDevice.shared.orientation.rawValue)
                window=\(app.frame) sheet=\(sheet.frame) usable=\(usableBounds(app, scope: sheet))
                context \(sample(sheet.scrollViews["composer.context.scroll"]))
                outer \(sample(sheet.scrollViews["composer.scroll"]))
                viewport close-leaf count=\(sheet.buttons.matching(identifier: "Close").count) samples=\(sheet.buttons.matching(identifier: "Close").allElementsBoundByIndex.map(sample))
                content direct-container count=\(containers.count) samples=\(containers.map(sample))
                attach \(sample(sheet.buttons["composer.attach"]))
                send \(sample(sheet.buttons["composer.send"]))
                field focus/caret snapshot BEFORE any subsequent action:
                \(field.exists ? field.debugDescription : "absent")
                """
        )
        facts.name = "\(name) layout and focus sequential observations"
        facts.lifetime = .keepAlways
        add(facts)
        capture(app, name)
    }

    private func remoteBody(_ app: XCUIApplication, note: String) -> XCUIElement {
        let bodies = app.staticTexts.matching(NSPredicate(format: "label == %@", note))
        let ready = NSPredicate { _, _ in
            guard bodies.count == 1 else { return false }
            let body = bodies.element(boundBy: 0)
            guard body.exists, body.isHittable else { return false }
            return self.remoteBodyBounds(app).contains(body.frame)
        }
        let result = XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: ready, object: nil)], timeout: 10)
        captureRemoteBody(app, "Exact remote body before the sole press", note: note, hierarchy: result != .completed)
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

    private func captureRemoteBody(_ app: XCUIApplication, _ name: String, note: String, hierarchy: Bool) {
        let leaves = app.staticTexts.matching(NSPredicate(format: "label == %@", note)).allElementsBoundByIndex
        let groups = app.staticTexts.matching(NSPredicate(format: "label CONTAINS %@ AND label != %@", note, note))
            .allElementsBoundByIndex
        let destinations = app.staticTexts.matching(identifier: "composer.destination").allElementsBoundByIndex
        let facts = XCTAttachment(
            string: """
                uptime=\(ProcessInfo.processInfo.systemUptime) window=\(app.frame) readable=\(remoteBodyBounds(app))
                keyboard \(sample(app.keyboards.firstMatch))
                assistant count=\(app.otherElements.matching(identifier: "SystemInputAssistantView").count) samples=\(app.otherElements.matching(identifier: "SystemInputAssistantView").allElementsBoundByIndex.map(sample))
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
                assistant count=\(app.otherElements.matching(identifier: "SystemInputAssistantView").count) samples=\(app.otherElements.matching(identifier: "SystemInputAssistantView").allElementsBoundByIndex.map(sample))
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
        var bottom = min(window.maxY, keyboard.exists ? keyboard.frame.minY : window.maxY)
        if scope.identifier == "reply.sheet", keyboard.exists {
            let assistant = app.otherElements.matching(identifier: "SystemInputAssistantView")
            guard assistant.count <= 1 else { return .zero }
            if assistant.count == 1 {
                let frame = assistant.element(boundBy: 0).frame
                if frame.height > 0 { bottom = min(bottom, frame.minY) }
            }
        }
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
