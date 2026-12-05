import XCTest

@MainActor
final class ToolResultActivityTests: XCTestCase {
    override func setUp() {
        super.setUp()
        continueAfterFailure = false
    }

    func testPrivateResultPreviewUsesLiteralTextAndDistinguishesEmptyResult() {
        let app = open()
        guard action(app, id: "activity.command.cmd-fixture", status: "Ended · succeeded") != nil,
            let mcp = action(app, id: "activity.mcp.result-mcp", status: "Ended · outcome unknown")
        else { return }
        mcp.tap()
        let literal = "Literal **not Markdown** https://example.invalid {\"fixture\":true} PRIVATE_FIXTURE_TEXT RESULT_END"
        let appeared = app.staticTexts.matching(NSPredicate(format: "label == %@", literal)).element(boundBy: 0).waitForExistence(
            timeout: 5)
        capture(app, "Literal private result text and explicit scan and text limitations")
        XCTAssertTrue(appeared)
        XCTAssertTrue(app.staticTexts["Arguments and formal error text were not captured."].exists)
        XCTAssertTrue(app.staticTexts["This text preview was shortened."].exists)
        XCTAssertTrue(app.staticTexts["This is a limited preview."].exists)
        XCTAssertEqual(app.links.count, 0)
        guard let collapse = action(app, id: "activity.mcp.result-mcp", status: "Ended · outcome unknown", expanded: true) else { return }
        collapse.tap()
        guard let empty = action(app, id: "activity.dynamic.result-empty", status: "Ended · tool reported success") else { return }
        empty.tap()
        let emptyAppeared = app.staticTexts["The source provided an empty result array."].waitForExistence(timeout: 5)
        capture(app, "Available empty result is distinct from omitted or unavailable text")
        XCTAssertTrue(emptyAppeared)
        XCTAssertFalse(app.staticTexts["The source explicitly provided no result."].exists)
    }

    func testEligibleEndTextDoesNotClearInconsistentOutcomeAtAccessibilityLarge() {
        let app = open(large: true)
        guard let mcp = action(app, id: "activity.mcp.result-mcp", status: "Ended · outcome unknown") else { return }
        capture(app, "Result rows before one verified reading gesture")
        mcp.swipeUp()
        guard
            let inconsistent = action(
                app, id: "activity.dynamic.result-inconsistent", status: "Ended · outcome unknown · inconsistent source facts")
        else { return }
        inconsistent.tap()
        capture(app, "Expanded inconsistent row before staged result reading; output position not assumed")
        // Actual retained evidence lands on the output while the expanded header is offscreen.
        // The header remains semantic identity evidence; send no gesture to it.
        // One explicit user reading gesture; text queries are reacquired afterward.
        guard let readingText = readableText(app, label: "Eligible end text remains private. The row outcome stays unknown. RESULT_END")
        else { return }
        readingText.swipeUp()
        let end = app.staticTexts["Eligible end text remains private. The row outcome stays unknown. RESULT_END"]
        capture(app, "User-scrolled private result text at Accessibility Large")
        XCTAssertTrue(end.exists)
        XCTAssertTrue(app.staticTexts["Arguments and formal error text were not captured."].exists)
    }

    private func open(large: Bool = false) -> XCUIApplication {
        let app = XCUIApplication.fixtures(
            appearance: large ? "dark" : "light", textSize: large ? "UICTContentSizeCategoryAccessibilityL" : nil,
            extra: ["-commandActivityFixture", "results"])
        app.launch()
        app.tab("Agents")
        let peer = app.buttons["peer.orchestrator"].waitToAppear()
        XCTAssertTrue(peer.isHittable)
        peer.tap()
        return app
    }

    private func action(_ app: XCUIApplication, id: String, status: String, expanded: Bool = false) -> XCUIElement? {
        let wrappers = app.otherElements.matching(identifier: id)
        let appeared = wrappers.element(boundBy: 0).waitForExistence(timeout: 5)
        let count = wrappers.count
        guard appeared, count == 1 else {
            capture(app, "Result preview semantic owner missing or ambiguous; no action")
            XCTFail("Expected one result preview owner: \(id), count=\(count)")
            return nil
        }
        let owner = wrappers.element(boundBy: 0)
        let buttons = owner.children(matching: .button)
        let buttonCount = buttons.count
        let button = buttonCount == 1 ? buttons.element(boundBy: 0) : nil
        let ownerFrame = owner.frame
        let frame = button?.frame ?? .zero
        let hittable = button?.isHittable ?? false
        let label = owner.label
        let value = owner.value as? String
        let window = app.frame
        let nav = app.navigationBars.allElementsBoundByIndex.map { $0.frame }
        let fields = app.textViews.matching(identifier: "composer.text").allElementsBoundByIndex.map { $0.frame }
        let keyboards = app.keyboards.allElementsBoundByIndex.map { $0.frame }
        let assistants = app.otherElements.matching(identifier: "SystemInputAssistantView").allElementsBoundByIndex.map { $0.frame }
        let tabs = app.tabBars.allElementsBoundByIndex.map { $0.frame }
        let zooms = app.segmentedControls.matching(identifier: "conversation.zoom").allElementsBoundByIndex.map { $0.frame }
        let top = (nav + zooms).map { $0.maxY }.max() ?? window.maxY
        let bottom =
            ([window.maxY] + fields.map { $0.minY } + keyboards.map { $0.minY } + assistants.map { $0.minY } + tabs.map { $0.minY }).min()
            ?? window.maxY
        let usable = CGRect(x: window.minX, y: top, width: window.width, height: max(0, bottom - top))
        let finite = (nav + fields + keyboards + assistants + tabs + zooms + [window, ownerFrame, frame, usable]).allSatisfy {
            [$0.minX, $0.minY, $0.width, $0.height].allSatisfy { $0.isFinite } && $0.width > 0 && $0.height > 0
        }
        let facts = XCTAttachment(
            string:
                "id=\(id) count=\(count) directButtons=\(buttonCount) label=\(label) value=\(value ?? "missing") owner=\(ownerFrame) frame=\(frame) hit=\(hittable) nav=\(nav) fields=\(fields) keyboards=\(keyboards) assistants=\(assistants) tabs=\(tabs) zooms=\(zooms) usable=\(usable)"
        )
        facts.name = "Result preview current owner and action operands (sequential)"
        facts.lifetime = .keepAlways
        add(facts)
        capture(app, "Result preview current owner before assertion or action")
        guard buttonCount == 1, label.contains(status), value == (expanded ? "Expanded" : "Collapsed"),
            finite, nav.count == 1, fields.count == 1, keyboards.count <= 1, assistants.count <= 1, tabs.count <= 1, zooms.count <= 1,
            hittable, usable.contains(ownerFrame), usable.contains(frame), ownerFrame.contains(frame), let button
        else {
            XCTFail("Result preview direct action must be unique, semantic and fully readable; no action")
            return nil
        }
        return button
    }

    private func readableText(_ app: XCUIApplication, label: String) -> XCUIElement? {
        let id = "activity.dynamic.result-inconsistent"
        let markers = app.otherElements.matching(identifier: id)
        let markerCount = markers.count
        let candidates = app.otherElements.containing(.other, identifier: id).allElementsBoundByIndex.filter {
            $0.children(matching: .other).matching(identifier: id).count == 1
                && $0.children(matching: .staticText).matching(NSPredicate(format: "label == %@", label)).count == 1
        }
        let ownerCount = candidates.count
        guard markerCount == 1, ownerCount == 1 else {
            capture(app, "Private result expanded marker or direct content owner missing or ambiguous; no gesture")
            XCTFail("Expected one canonical expanded row and its direct content owner")
            return nil
        }
        let owner = candidates[0]
        let marker = markers.element(boundBy: 0)
        let markerLabel = marker.label
        let markerValue = marker.value as? String
        let ownerFrame = owner.frame
        let texts = owner.children(matching: .staticText).matching(NSPredicate(format: "label == %@", label))
        let count = texts.count
        guard count == 1 else {
            capture(app, "Private result exact owned output missing or ambiguous; no gesture")
            XCTFail("Expected one exact owned result reading leaf")
            return nil
        }
        let text = texts.element(boundBy: 0)
        let outputLabel = text.label
        let frame = text.frame
        let hit = text.isHittable
        let window = app.frame
        let nav = app.navigationBars.allElementsBoundByIndex.map { $0.frame }
        let fields = app.textViews.matching(identifier: "composer.text").allElementsBoundByIndex.map { $0.frame }
        let keyboards = app.keyboards.allElementsBoundByIndex.map { $0.frame }
        let assistants = app.otherElements.matching(identifier: "SystemInputAssistantView").allElementsBoundByIndex.map { $0.frame }
        let tabs = app.tabBars.allElementsBoundByIndex.map { $0.frame }
        let zooms = app.segmentedControls.matching(identifier: "conversation.zoom").allElementsBoundByIndex.map { $0.frame }
        let top = (nav + zooms).map { $0.maxY }.max() ?? window.maxY
        let bottom =
            ([window.maxY] + fields.map { $0.minY } + keyboards.map { $0.minY } + assistants.map { $0.minY } + tabs.map { $0.minY }).min()
            ?? window.maxY
        let usable = CGRect(x: window.minX, y: top, width: window.width, height: max(0, bottom - top))
        let finite = (nav + fields + keyboards + assistants + tabs + zooms + [window, frame, usable]).allSatisfy {
            [$0.minX, $0.minY, $0.width, $0.height].allSatisfy { $0.isFinite } && $0.width > 0 && $0.height > 0
        }
        let facts = XCTAttachment(
            string:
                "markerCount=\(markerCount) ownerCount=\(ownerCount) outputCount=\(count) markerLabel=\(markerLabel) markerValue=\(markerValue ?? "missing") owner=\(ownerFrame) text=\(frame) hit=\(hit) nav=\(nav) fields=\(fields) keyboards=\(keyboards) assistants=\(assistants) tabs=\(tabs) zooms=\(zooms) usable=\(usable)"
        )
        facts.name = "Private result reading operands (sequential)"
        facts.lifetime = .keepAlways
        add(facts)
        capture(app, "Private result before reading gesture assertion")
        let sampled = ToolResultReadingGuard(
            markerCount: markerCount, ownerCount: ownerCount, outputCount: count, markerLabel: markerLabel,
            markerValue: markerValue, outputLabel: outputLabel, hittable: hit, owner: ownerFrame, output: frame, readable: usable)
        guard finite, nav.count == 1, fields.count == 1, keyboards.count <= 1, assistants.count <= 1,
            tabs.count <= 1, zooms.count <= 1, sampled.permitsReading
        else {
            XCTFail("Reading leaf must be unique and fully readable; no gesture")
            return nil
        }
        return text
    }

    private func capture(_ app: XCUIApplication, _ name: String) {
        let hierarchy = XCTAttachment(string: app.debugDescription)
        hierarchy.name = name + " synthetic fixture hierarchy"
        hierarchy.lifetime = .keepAlways
        add(hierarchy)
        let pixels = XCTAttachment(screenshot: app.screenshot())
        pixels.name = name
        pixels.lifetime = .keepAlways
        add(pixels)
    }
}
