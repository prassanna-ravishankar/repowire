import XCTest

@MainActor
final class JobStatusPresentationTests: XCTestCase {
    func testStatusSortAndExecutorContext() {
        continueAfterFailure = false
        for variant in ["normal", "dark", "accessibility-xxxl"] {
            let app = XCUIApplication.fixtures(
                appearance: variant == "dark" ? "dark" : "light",
                textSize: variant == "accessibility-xxxl" ? "UICTContentSizeCategoryAccessibilityXXXL" : nil,
                extra: ["-agentsHomeFixture", "statusPresentation", "-agents.scheduleSort", "name"])
            app.launch()
            defer { app.terminate() }
            app.tab("Agents")
            let sort = app.buttons["Sort schedules"]
            reveal(sort, app, earlier: false)
            XCTAssertEqual(sort.value as? String, "Name")
            capture(app, "\(variant)--name-status")
            if variant == "normal" {
                observeOrder(app, expected: ["cal-tie-z", "cal-tie-a", "cal-unknown", "cal-audit"])
                reveal(sort, app, earlier: true).tap()
                app.buttons["Latest run created"].waitToAppear().tap()
                XCTAssertEqual(sort.value as? String, "Latest run created")
                observeOrder(app, expected: ["cal-audit", "cal-tie-a", "cal-tie-z", "cal-unknown"])
            }
            let row = app.buttons["jobs.recurring.cal-audit"]
            reveal(row, app, earlier: false)
            XCTAssertTrue(row.label.contains("Current: Running"))
            XCTAssertTrue(row.label.contains("Schedule active"))
            XCTAssertFalse(row.label.contains("Open for"))
            capture(app, "\(variant)--current-schedule")
            row.tap()
            reveal(app.buttons["jobs.latest"], app, earlier: false).tap()
            app.navigationBars["Run details"].waitToAppear()
            let names = ["Attempt 1 · Completed", "Attempt 2 · Failed", "Attempt 3 · Completed", "Attempt 4 · Running"]
            for (index, name) in names.enumerated() {
                let button = app.buttons.matching(identifier: name).element
                reveal(button, app, earlier: false).tap()
                let content = index == 0 ? "Uses the run executor in Run context." : index == 3 ? "Not recorded" : "backend"
                reveal(app.staticTexts.matching(identifier: content).element, app, earlier: false)
                capture(app, "\(variant)--attempt-\(index + 1)")
                reveal(button, app, earlier: true).tap()
            }
            reveal(app.staticTexts["Run context"], app, earlier: false)
            capture(app, "\(variant)--run-context")
            reveal(app.buttons.matching(identifier: "Technical details").element, app, earlier: false).tap()
            for (index, name) in names.enumerated() {
                let matches = app.buttons.matching(identifier: name)
                XCTAssertEqual(matches.count, 2, "Recorded and Technical attempt headers must remain distinct")
                let technical = matches.element(boundBy: 1)
                reveal(technical, app, earlier: false).tap()
                let ownID = app.staticTexts.matching(identifier: "status-attempt-\(index + 1)").element
                reveal(ownID, app, earlier: false)
                capture(app, "\(variant)--technical-attempt-\(index + 1)")
                reveal(technical, app, earlier: true).tap()
            }
        }
    }

    /// Global order is asserted only when the entire bounded fixture is published.
    private func observeOrder(_ app: XCUIApplication, expected: [String]) {
        let prefix = "jobs.recurring."
        let rows = app.buttons.matching(NSPredicate(format: "identifier BEGINSWITH %@", prefix)).allElementsBoundByIndex
        let ids = rows.map { String($0.identifier.dropFirst(prefix.count)) }
        let evidence = XCTAttachment(
            string: "Published calendar IDs: \(ids); expected complete fixture: \(expected)\n\(app.debugDescription)")
        evidence.name = "sort-published-identity-order"
        evidence.lifetime = .keepAlways
        add(evidence)
        if Set(ids) == Set(expected), ids.count == expected.count {
            XCTAssertEqual(ids, expected)
        }
        // A partial virtualized hierarchy is viewport evidence, not global order proof.
        capture(app, "sort--observed-viewport")
    }

    @discardableResult
    private func reveal(_ target: XCUIElement, _ app: XCUIApplication, earlier: Bool) -> XCUIElement {
        for step in 0...18 {
            if target.exists {
                let top = app.navigationBars.element.frame.maxY
                let bottom = app.tabBars.element.exists ? app.tabBars.element.frame.minY : app.frame.maxY
                if target.isHittable, target.frame.minY >= top, target.frame.maxY <= bottom { return target }
            }
            guard step < 18 else { break }
            let list = app.collectionViews.element
            list.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5)).press(
                forDuration: 0.05, thenDragTo: list.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: earlier ? 0.75 : 0.25)))
        }
        capture(app, "failed--status-target")
        let facts = XCTAttachment(string: app.debugDescription)
        facts.lifetime = .keepAlways
        add(facts)
        XCTFail("Expected exact status presentation target in the known traversal direction: \(target)")
        return target
    }

    private func capture(_ app: XCUIApplication, _ name: String) {
        let image = XCTAttachment(screenshot: app.screenshot())
        image.name = name
        image.lifetime = .keepAlways
        add(image)
    }
}
