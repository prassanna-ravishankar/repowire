import XCTest

@MainActor
final class FilesMetadataTests: XCTestCase {
    override func setUp() {
        super.setUp()
        continueAfterFailure = false
    }

    func testLoadedFilesMetadataAndExactSourceStayHonest() {
        let complete = open(mode: "complete")
        let entry = complete.buttons.matching(identifier: "Files in this message")
        _ = entry.element.waitToAppear()
        requireControl(entry.element, in: complete)
        XCTAssertEqual(entry.count, 1)
        entry.element.tap()
        XCTAssertTrue(complete.staticTexts["release-notes.txt"].waitToAppear().exists)
        XCTAssertTrue(complete.staticTexts["Storage origin is not verified. File opening and downloading are unavailable."].exists)
        XCTAssertFalse(complete.buttons["Open"].exists)
        XCTAssertFalse(complete.buttons["Download"].exists)
        capture(complete, "Complete loaded metadata and unknown storage origin")
        let source = complete.buttons.matching(identifier: "Show source")
        XCTAssertEqual(source.count, 1)
        requireControl(source.element, in: complete)
        source.element.tap()
        capture(complete, "After Show source before dismissal and destination assertions")
        let filesDismissed = complete.navigationBars["Files"].waitForNonExistence(timeout: 5)
        let sourceActionsGone = complete.buttons["Show source"].waitForNonExistence(timeout: 5)
        let originals = complete.staticTexts.matching(identifier: "Orchestrator: Files fixture original source message.")
        let originalAppeared = originals.element.waitForExistence(timeout: 5)
        let originalCount = originals.count
        capture(complete, "Returned source combined sender and text after Files dismissal")
        XCTAssertTrue(filesDismissed && sourceActionsGone)
        XCTAssertTrue(originalAppeared)
        XCTAssertEqual(originalCount, 1)
        requireControl(originals.element, in: complete)
        // Native pixels/label prove this one fixture's destination. Canonical
        // source tuple, reference and connection scope are separate model tests.
        XCTAssertTrue(complete.buttons["Files in this message"].exists)
        complete.terminate()

        let limited = open(mode: "limited", dark: true)
        let limitedEntry = limited.buttons["Files in this message"].waitToAppear()
        requireControl(limitedEntry, in: limited)
        limitedEntry.tap()
        XCTAssertTrue(limited.staticTexts["Some loaded messages have incomplete or unavailable file metadata."].waitToAppear().exists)
        XCTAssertTrue(limited.staticTexts["release-notes.txt"].exists)
        capture(limited, "Dark limited metadata is not a complete file history")
        limited.terminate()

        unsupportedInspection()
    }

    func testUnsupportedFilesMetadataAtAccessibilityXXXL() {
        unsupportedInspection()
    }

    private func unsupportedInspection() {
        let app = open(mode: "unsupported", large: true)
        XCTAssertFalse(app.buttons["Files in this message"].exists)
        let picker = app.buttons["conversation.talkingTo"].waitToAppear()
        requireControl(picker, in: app)
        picker.tap()
        let agent = app.buttons["picker.orchestrator"].waitToAppear()
        requireControl(agent, in: app)
        agent.tap()
        let info = app.buttons["conversation.info"].waitToAppear()
        requireControl(info, in: app)
        info.tap()
        app.swipeUp()  // Expand the existing medium About sheet.
        let machines = app.staticTexts.matching(identifier: "info.machine")
        let appeared = machines.element.waitForExistence(timeout: 5)
        capture(app, "Unsupported About canonical route before reading")
        guard appeared, machines.count == 1, machines.element.label == "Machine, studio (home)" else {
            XCTFail("Expected the recorded canonical home machine label; no gesture")
            return
        }
        // The partly visible machine row is NOT a gesture target. The observed
        // Focus row is fully readable; Files follows the known reference sections.
        guard
            let files = readFilesListTarget(
                app, title: "Orchestrator",
                anchor: "Focus, Coordinating the iOS redesign and the relay fix rollout",
                targetIdentifier: "info.files", control: true, name: "About Files entry")
        else { return }
        requireControl(files, in: app)
        files.tap()
        guard
            let unavailable = readFilesListTarget(
                app, title: "Files", anchor: "Orchestrator · loaded Direct messages",
                targetIdentifier: "File metadata is unavailable on this connection.", control: false,
                name: "Unsupported metadata explanation")
        else { return }
        XCTAssertTrue(unavailable.exists)
        XCTAssertFalse(app.staticTexts["release-notes.txt"].exists)
        capture(app, "Named Accessibility XXXL unsupported metadata readable portion")
    }

    /// Local to the two Files inspection lists. Direction is established by
    /// their source order; this is bounded reading, never a tap retry/fallback.
    private func readFilesListTarget(
        _ app: XCUIApplication, title: String, anchor: String, targetIdentifier: String, control: Bool, name: String
    ) -> XCUIElement? {
        let anchors = app.staticTexts.matching(identifier: anchor)
        let anchorAppeared = anchors.element.waitForExistence(timeout: 5)
        let initialOwners = app.collectionViews.containing(.staticText, identifier: anchor)
        let bars = app.navigationBars.matching(identifier: title)
        capture(app, name + " initial owner before assertions")
        guard anchorAppeared, anchors.count == 1, initialOwners.count == 1, bars.count == 1 else {
            XCTFail("Expected one exact Files inspection anchor/list/navigation owner")
            return nil
        }
        let initialOwnerFrame = initialOwners.element.frame
        let firstAnchor = anchors.element
        var previousProgress: Double?
        for landing in 0...3 {
            let currentBars = app.navigationBars.matching(identifier: title)
            // Current canonical route + unique list establish ownership.
            // Geometry from another AX sample is diagnostic, not identity.
            let owners = app.collectionViews.allElementsBoundByIndex
            let ownerFrames = owners.map { $0.frame }
            let ownerFrame = ownerFrames.count == 1 ? ownerFrames[0] : .zero
            let closeCount = currentBars.count == 1 ? currentBars.element.buttons.matching(identifier: "Close").count : 0
            let keyboards = app.keyboards.allElementsBoundByIndex.map { $0.frame }
            let assistants = app.otherElements.matching(identifier: "SystemInputAssistantView")
            let assistantFrames = assistants.allElementsBoundByIndex.map { $0.frame }
            let window = app.windows.element(boundBy: 0).frame
            let top = currentBars.count == 1 ? currentBars.element.frame.maxY : window.maxY
            let bottom = min(window.maxY, (keyboards + assistantFrames).map { $0.minY }.min() ?? window.maxY)
            let readable = CGRect(x: window.minX, y: top, width: window.width, height: max(0, bottom - top))
                .intersection(ownerFrame)
            let targets =
                owners.count == 1
                ? owners[0].descendants(matching: control ? .button : .staticText).matching(identifier: targetIdentifier) : nil
            let count = targets?.count ?? 0
            let item = count == 1 ? targets?.element : nil
            let frame = item?.frame ?? .zero
            let hit = item?.isHittable ?? false
            let progressStrings: Set<String> =
                owners.count == 1
                ? Set(
                    owners[0].otherElements.matching(NSPredicate(format: "label BEGINSWITH %@", "Vertical scroll bar"))
                        .allElementsBoundByIndex.compactMap { $0.value as? String })
                : []
            let progress =
                progressStrings.count == 1
                ? progressStrings.first.flatMap { Double($0.replacingOccurrences(of: "%", with: "")) } : nil
            let finite = [
                ownerFrame.minX, ownerFrame.minY, ownerFrame.width, ownerFrame.height,
                readable.minX, readable.minY, readable.width, readable.height,
                frame.minX, frame.minY, frame.width, frame.height,
            ].allSatisfy { $0.isFinite }
            let facts = XCTAttachment(
                string:
                    "landing=\(landing) title=\(title) bars=\(currentBars.count) close=\(closeCount) owners=\(owners.count) allOwnerFrames=\(ownerFrames) initialOwner=\(initialOwnerFrame) owner=\(ownerFrame) readable=\(readable) targetCount=\(count) target=\(frame) hit=\(hit) progress=\(progressStrings) assistants=\(assistantFrames) keyboard=\(keyboards)"
            )
            facts.name = name + " sequential reading operands"
            facts.lifetime = .keepAlways
            add(facts)
            capture(app, name + " landing \(landing) before action/assertions")
            guard
                FilesInspectionGuard.validOwner(
                    canonicalRoute: currentBars.count == 1 && closeCount == 1,
                    frames: ownerFrames, readable: readable),
                assistants.count <= 1, finite, let progress
            else {
                XCTFail("Files inspection owner or progress is unavailable; stop")
                return nil
            }
            if let item,
                FilesInspectionGuard.readableTarget(
                    frame, in: readable, control: control, hittable: hit)
            {
                // Semantic text may span a viewport; the captured readable
                // portion is manual evidence, not full paragraph containment.
                return item
            }
            if let previousProgress, progress <= previousProgress {
                XCTFail("Files reading made no measurable progress; stop")
                return nil
            }
            guard landing < 3 else {
                XCTFail("Files entry/text did not become readable within three known-order readings")
                return nil
            }
            previousProgress = progress
            if landing == 0 {
                guard firstAnchor.exists else {
                    XCTFail("Exact initial Files reading anchor disappeared; stop")
                    return nil
                }
                let anchorFrame = firstAnchor.frame
                guard firstAnchor.isHittable, ownerFrame.contains(anchorFrame),
                    readable.contains(anchorFrame),
                    [anchorFrame.minX, anchorFrame.minY, anchorFrame.width, anchorFrame.height].allSatisfy({ $0.isFinite })
                else {
                    XCTFail("Exact initial Files reading anchor is not fully readable")
                    return nil
                }
                firstAnchor.swipeUp()
            } else {
                guard readable.height > 160 else {
                    XCTFail("No safe native page-reading gesture extent")
                    return nil
                }
                let origin = owners[0].coordinate(withNormalizedOffset: .zero)
                let start = origin.withOffset(CGVector(dx: readable.midX - ownerFrame.minX, dy: readable.maxY - 40 - ownerFrame.minY))
                let end = origin.withOffset(CGVector(dx: readable.midX - ownerFrame.minX, dy: readable.minY + 40 - ownerFrame.minY))
                start.press(forDuration: 0.05, thenDragTo: end, withVelocity: .fast, thenHoldForDuration: 0)
            }
        }
        return nil
    }

    private func open(mode: String, dark: Bool = false, large: Bool = false) -> XCUIApplication {
        let app = XCUIApplication.fixtures(
            appearance: dark || large ? "dark" : "light",
            textSize: large ? "UICTContentSizeCategoryAccessibilityXXXL" : nil,
            extra: ["-filesMetadataFixture", mode])
        app.launch()
        app.tab("Conversation")
        app.segmentedControls["conversation.zoom"].buttons["Direct"].waitToAppear().tap()
        return app
    }

    private func requireControl(_ element: XCUIElement, in app: XCUIApplication) {
        let exists = element.exists
        let frame = exists ? element.frame : .zero
        let window = app.windows.element(boundBy: 0).frame
        let bars = app.navigationBars.allElementsBoundByIndex.filter { $0.isHittable }.map { $0.frame }
        let tabs = app.tabBars.allElementsBoundByIndex.filter { $0.isHittable }.map { $0.frame }
        let keyboards = app.keyboards.allElementsBoundByIndex.map { $0.frame }
        let assistantOwners = app.otherElements.matching(identifier: "SystemInputAssistantView")
        let assistantCount = assistantOwners.count
        let assistants = assistantOwners.allElementsBoundByIndex.map { $0.frame }
        let composers = app.textViews.matching(identifier: "composer.text").allElementsBoundByIndex.filter { $0.isHittable }.map {
            $0.frame
        }
        let zoom = app.segmentedControls["conversation.zoom"]
        let headerControl = ["conversation.info", "conversation.talkingTo"].contains(element.identifier)
        let zoomTop = !headerControl && zoom.exists && zoom.isHittable ? zoom.frame.maxY : window.minY
        let top = max(window.minY, bars.map { $0.maxY }.max() ?? window.minY, zoomTop)
        let bottom = min(window.maxY, (tabs + keyboards + assistants + composers).map { $0.minY }.min() ?? window.maxY)
        let usable = CGRect(x: window.minX, y: top, width: window.width, height: max(0, bottom - top))
        let finite = [frame.minX, frame.minY, frame.width, frame.height, usable.minX, usable.minY, usable.width, usable.height]
            .allSatisfy { $0.isFinite }
        let facts = XCTAttachment(
            string:
                "exists=\(exists) id=\(element.identifier) frame=\(frame) hit=\(exists && element.isHittable) usable=\(usable) nav=\(bars) tabs=\(tabs) keyboard=\(keyboards) assistant=\(assistants) composer=\(composers)"
        )
        facts.name = "Physical control operands"
        facts.lifetime = .keepAlways
        add(facts)
        capture(app, "Before physical control assertion")
        XCTAssertLessThanOrEqual(assistantCount, 1)
        XCTAssertTrue(exists)
        XCTAssertTrue(element.isHittable)
        XCTAssertTrue(finite && !frame.isEmpty && usable.contains(frame))
    }

    private func capture(_ app: XCUIApplication, _ name: String) {
        let facts = XCTAttachment(string: app.debugDescription)
        facts.name = name
        facts.lifetime = .keepAlways
        add(facts)
        let pixels = XCTAttachment(screenshot: app.screenshot())
        pixels.name = name
        pixels.lifetime = .keepAlways
        add(pixels)
    }
}

// Pure operands used by the actual native reading guard; exercised offline
// without launching the app. No cross-sample geometry equality is identity.
private enum FilesInspectionGuard {
    static func validOwner(canonicalRoute: Bool, frames: [CGRect], readable: CGRect) -> Bool {
        guard canonicalRoute, frames.count == 1 else { return false }
        return positiveFinite(frames[0]) && positiveFinite(readable) && frames[0].contains(readable)
    }

    static func readableTarget(_ frame: CGRect, in readable: CGRect, control: Bool, hittable: Bool) -> Bool {
        guard positiveFinite(frame), positiveFinite(readable) else { return false }
        return control ? hittable && readable.contains(frame) : !readable.intersection(frame).isEmpty
    }

    private static func positiveFinite(_ frame: CGRect) -> Bool {
        [frame.minX, frame.minY, frame.width, frame.height].allSatisfy { $0.isFinite }
            && frame.width > 0 && frame.height > 0
    }
}
