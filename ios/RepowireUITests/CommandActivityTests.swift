import XCTest

@MainActor
final class CommandActivityTests: XCTestCase {
    override func setUp() {
        super.setUp()
        continueAfterFailure = false
    }

    func testToolOnlyCommandShowsProvidedPreviewAndOutcome() {
        let app = open(mode: "completed")
        guard let (row, action) = command(app, status: "Ended · succeeded") else { return }
        action.tap()
        XCTAssertTrue(app.staticTexts["Output preview truncated"].waitToAppear().exists)
        XCTAssertTrue(app.staticTexts["Recorded exit: 0"].exists)
        XCTAssertEqual(row.value as? String, "Expanded")
        capture(app, "Expanded bounded provided command and output")
    }

    func testLastObservedRunningAndConflictRemainDistinctAtLargeText() {
        let running = open(mode: "running", large: true)
        guard command(running, status: "Last observed running · outcome unknown") != nil else { return }
        capture(running, "Last observed running has no success claim")
        running.terminate()
        let conflicted = open(mode: "conflict", large: true)
        guard let (conflict, action) = command(conflicted, status: "Ended · outcome unknown · conflict") else { return }
        action.tap()
        XCTAssertTrue(conflicted.staticTexts["Conflicting observations. Outcome is unknown."].waitToAppear().exists)
        XCTAssertEqual(conflict.value as? String, "Expanded")
        capture(conflicted, "Conflict stays unknown with retained preview")
    }

    func testRetainedReadFailureOffersExplicitRetryWithoutExecution() {
        let app = open(mode: "readUnavailable")
        let error = app.staticTexts["activity.readError"].waitToAppear()
        capture(app, "Retained read unavailable is not silent pending")
        XCTAssertTrue(error.label.contains("could not be read"))
        let retry = app.buttons["activity.retry"]
        XCTAssertTrue(retry.isHittable)
        retry.tap()
        guard let (row, action) = command(app, status: "Ended · succeeded") else { return }
        XCTAssertFalse(error.exists)
        action.tap()
        XCTAssertTrue(app.staticTexts["Output preview truncated"].waitToAppear().exists)
        XCTAssertTrue(app.staticTexts["Recorded exit: 0"].exists)
        XCTAssertEqual(row.value as? String, "Expanded")
        capture(app, "Explicit read-only retry restores retained snapshot")
    }

    private func command(_ app: XCUIApplication, status: String) -> (XCUIElement, XCUIElement)? {
        let wrappers = app.otherElements.matching(identifier: "activity.command.cmd-fixture")
        let appeared = wrappers.element(boundBy: 0).waitForExistence(timeout: 5)
        let count = wrappers.count
        guard appeared, count == 1 else {
            capture(app, "Command semantic owner missing or ambiguous; no action")
            XCTFail("Expected one command semantic owner; appeared=\(appeared) count=\(count)")
            return nil
        }
        let row = wrappers.element(boundBy: 0)
        let children = row.children(matching: .button)
        let childCount = children.count
        let action = childCount == 1 ? children.element(boundBy: 0) : nil
        let label = row.label
        let value = row.value as? String
        let rowFrame = row.frame
        let actionFrame = action?.frame ?? .zero
        let actionHit = action?.isHittable ?? false
        let window = app.frame
        let bars = app.navigationBars.allElementsBoundByIndex.map { $0.frame }
        let keyboards = app.keyboards.allElementsBoundByIndex.map { $0.frame }
        let assistants = app.otherElements.matching(identifier: "SystemInputAssistantView").allElementsBoundByIndex.map { $0.frame }
        let tabs = app.tabBars.allElementsBoundByIndex.map { $0.frame }
        let top = max(window.minY, bars.map { $0.maxY }.max() ?? window.minY)
        let bottom = ([window.maxY] + keyboards.map { $0.minY } + assistants.map { $0.minY } + tabs.map { $0.minY }).min() ?? window.maxY
        let usable = CGRect(x: window.minX, y: top, width: window.width, height: max(0, bottom - top))
        let finite = (bars + keyboards + assistants + tabs + [window, rowFrame, actionFrame, usable]).allSatisfy {
            [$0.minX, $0.minY, $0.width, $0.height].allSatisfy { $0.isFinite } && $0.width > 0 && $0.height > 0
        }
        let facts = XCTAttachment(
            string:
                "count=\(count) label=\(label) value=\(value ?? "missing") directButtons=\(childCount) row=\(rowFrame) action=\(actionFrame) actionHit=\(actionHit) window=\(window) nav=\(bars) keyboard=\(keyboards) assistant=\(assistants) tab=\(tabs) usable=\(usable)"
        )
        facts.name = "Command semantic owner and direct action operands (sequential)"
        facts.lifetime = .keepAlways
        add(facts)
        capture(app, "Command semantic owner before assertion or action")
        guard label == "Observed command. printf fixture. \(status). Partial coverage.", value == "Collapsed",
            childCount == 1, finite, assistants.count <= 1, actionHit, rowFrame == actionFrame,
            usable.contains(rowFrame), usable.contains(actionFrame), let action
        else {
            XCTFail("Command owner/direct action must have exact semantics and full readable hittable bounds; no action")
            return nil
        }
        return (row, action)
    }

    private func open(mode: String, large: Bool = false) -> XCUIApplication {
        let app = XCUIApplication.fixtures(
            appearance: large ? "dark" : "light", textSize: large ? "UICTContentSizeCategoryAccessibilityL" : nil,
            extra: ["-commandActivityFixture", mode])
        app.launch()
        app.tab("Agents")
        let peer = app.buttons["peer.orchestrator"].waitToAppear()
        XCTAssertTrue(peer.isHittable)
        peer.tap()
        return app
    }

    private func capture(_ app: XCUIApplication, _ name: String) {
        let facts = XCTAttachment(string: app.debugDescription)
        facts.name = name + " synthetic fixture hierarchy"
        facts.lifetime = .keepAlways
        add(facts)
        let pixels = XCTAttachment(screenshot: app.screenshot())
        pixels.name = name
        pixels.lifetime = .keepAlways
        add(pixels)
    }
}
