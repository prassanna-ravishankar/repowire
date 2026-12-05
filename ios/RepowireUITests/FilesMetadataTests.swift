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

        let unsupported = open(mode: "unsupported", large: true)
        XCTAssertFalse(unsupported.buttons["Files in this message"].exists)
        let picker = unsupported.buttons["conversation.talkingTo"].waitToAppear()
        requireControl(picker, in: unsupported)
        picker.tap()
        let agent = unsupported.buttons["picker.orchestrator"].waitToAppear()
        requireControl(agent, in: unsupported)
        agent.tap()
        let info = unsupported.buttons["conversation.info"].waitToAppear()
        requireControl(info, in: unsupported)
        info.tap()
        unsupported.swipeUp()  // Expand the existing medium About sheet.
        let machines = unsupported.staticTexts.matching(identifier: "info.machine")
        let machine = machines.element.waitToAppear()
        capture(unsupported, "Unsupported metadata About entry before scoped reveal")
        guard machines.count == 1, machine.label == "Machine, studio" else {
            XCTFail("Expected the canonical studio machine leaf")
            return
        }
        let owners = unsupported.collectionViews.containing(.staticText, identifier: "info.machine")
        let ownerCount = owners.count
        let ownerFrame = ownerCount == 1 ? owners.element.frame : .zero
        let machineFrame = machine.frame
        let operands = XCTAttachment(string: "ownerCount=\(ownerCount) owner=\(ownerFrame) machine=\(machineFrame)")
        operands.name = "Canonical About machine owner operands"
        operands.lifetime = .keepAlways
        add(operands)
        guard ownerCount == 1, [ownerFrame.minX, ownerFrame.minY, ownerFrame.width, ownerFrame.height].allSatisfy({ $0.isFinite }),
            !ownerFrame.isEmpty, ownerFrame.contains(machineFrame)
        else {
            XCTFail("Expected one About list owning the canonical machine leaf")
            return
        }
        requireControl(machine, in: unsupported)
        machine.swipeUp()  // One scoped native list gesture; no row or direction fallback.
        let files = unsupported.buttons.matching(identifier: "info.files")
        _ = files.element.waitToAppear()
        capture(unsupported, "Files entry in canonical agent inspection")
        XCTAssertEqual(files.count, 1)
        requireControl(files.element, in: unsupported)
        files.element.tap()
        XCTAssertTrue(unsupported.staticTexts["File metadata is unavailable on this connection."].waitToAppear().exists)
        XCTAssertFalse(unsupported.staticTexts["release-notes.txt"].exists)
        capture(unsupported, "Named Accessibility XXXL unsupported metadata remains unavailable")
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
