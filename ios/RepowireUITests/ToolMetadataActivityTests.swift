import XCTest

@MainActor
final class ToolMetadataActivityTests: XCTestCase {
    override func setUp() {
        super.setUp()
        continueAfterFailure = false
    }

    func testMixedMetadataShowsProvidedLabelsAndExplicitlyOmittedBodies() {
        let app = open()
        guard action(app, id: "activity.command.cmd-fixture", status: "Ended · succeeded") != nil,
            let mcp = action(app, id: "activity.mcp.mcp-fixture", status: "Ended · outcome unknown")
        else { return }
        mcp.tap()
        let tool = app.staticTexts["Tool: lookup_" + String(repeating: "界", count: 40)]
        let appeared = tool.waitForExistence(timeout: 5)
        capture(app, "Expanded MCP source labels and explicit body omission")
        XCTAssertTrue(appeared)
        XCTAssertTrue(app.staticTexts["Arguments, result text and error text were not captured."].exists)
        XCTAssertTrue(app.staticTexts["Source labels were shortened."].exists)
        guard let collapse = action(app, id: "activity.mcp.mcp-fixture", status: "Ended · outcome unknown", expanded: true) else { return }
        collapse.tap()
        guard let dynamic = action(app, id: "activity.dynamic.dynamic-fixture", status: "Ended · tool reported success") else { return }
        dynamic.tap()
        let success = app.staticTexts["Provider-reported success: Yes"].waitForExistence(timeout: 5)
        capture(app, "Dynamic success is source reported with no result body")
        XCTAssertTrue(success)
        XCTAssertTrue(app.staticTexts["Arguments, result text and error text were not captured."].exists)
        XCTAssertEqual(app.otherElements["activity.dynamic.dynamic-fixture"].value as? String, "Expanded")
    }

    func testMetadataSourceInconsistencyStaysUnknownAtAccessibilityLarge() {
        let app = open(large: true)
        guard let mcp = action(app, id: "activity.mcp.mcp-fixture", status: "Ended · outcome unknown") else { return }
        capture(app, "Metadata labels at Accessibility Large retain unknown MCP outcome")
        // One real reading gesture on a verified visible row, without a query held across it.
        mcp.swipeUp()
        guard
            let inconsistent = action(
                app, id: "activity.dynamic.inconsistent-fixture", status: "Ended · outcome unknown · inconsistent source facts")
        else { return }
        inconsistent.tap()
        let note = app.staticTexts["Source facts are inconsistent. Outcome is unknown."].waitForExistence(timeout: 5)
        capture(app, "Inconsistent source facts remain distinct from journal conflict")
        XCTAssertTrue(note)
        XCTAssertFalse(app.staticTexts["Conflicting observations. Outcome is unknown."].exists)
        XCTAssertEqual(app.otherElements["activity.dynamic.inconsistent-fixture"].value as? String, "Expanded")
    }

    private func open(large: Bool = false) -> XCUIApplication {
        let app = XCUIApplication.fixtures(
            appearance: large ? "dark" : "light", textSize: large ? "UICTContentSizeCategoryAccessibilityL" : nil,
            extra: ["-commandActivityFixture", "metadata"])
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
            capture(app, "Metadata semantic owner missing or ambiguous; no action")
            XCTFail("Expected one metadata owner: \(id), count=\(count)")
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
        facts.name = "Metadata current owner and action operands (sequential)"
        facts.lifetime = .keepAlways
        add(facts)
        capture(app, "Metadata current owner before assertion or action")
        guard buttonCount == 1, label.contains(status), value == (expanded ? "Expanded" : "Collapsed"),
            finite, nav.count == 1, fields.count == 1, keyboards.count <= 1, assistants.count <= 1, tabs.count <= 1, zooms.count <= 1,
            hittable, usable.contains(ownerFrame), usable.contains(frame), ownerFrame.contains(frame), let button
        else {
            XCTFail("Metadata direct action must be unique, semantic and fully readable; no action")
            return nil
        }
        return button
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
