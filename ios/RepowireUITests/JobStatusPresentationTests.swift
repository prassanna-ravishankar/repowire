import XCTest

@MainActor
final class JobStatusPresentationTests: XCTestCase {
    func testStatusSortAndExecutorContext() {
        statusPresentation(residual: false)
    }

    func testRemainingExecutorAndPresentation() {
        statusPresentation(residual: true)
    }

    private func statusPresentation(residual: Bool) {
        continueAfterFailure = false
        for variant in ["normal", "dark", "accessibility-xxxl"] {
            let app = XCUIApplication.fixtures(
                appearance: variant == "dark" ? "dark" : "light",
                textSize: variant == "accessibility-xxxl" ? "UICTContentSizeCategoryAccessibilityXXXL" : nil,
                extra: ["-agentsHomeFixture", "statusPresentation"])
            app.launch()
            defer { app.terminate() }
            app.tab("Agents")
            let sort = app.buttons["Sort schedules"]
            reveal(sort, app, earlier: false)
            let priorSort = sort.value as? String
            XCTAssertTrue(priorSort == "Name" || priorSort == "Latest run created")
            selectSort("Name", sort: sort, app: app)
            XCTAssertEqual(sort.value as? String, "Name")
            capture(app, "\(variant)--name-status")
            if variant == "normal", !residual {
                observeOrder(app, expected: ["cal-tie-z", "cal-tie-a", "cal-unknown", "cal-audit"])
                selectSort("Latest run created", sort: sort, app: app)
                XCTAssertEqual(sort.value as? String, "Latest run created")
                observeOrder(app, expected: ["cal-audit", "cal-tie-a", "cal-tie-z", "cal-unknown"])
            }
            let row = app.buttons["jobs.recurring.cal-audit"]
            reveal(row, app, earlier: false)
            if !residual {
                XCTAssertTrue(row.label.contains("Current: Running"))
                XCTAssertTrue(row.label.contains("Schedule active"))
                XCTAssertFalse(row.label.contains("Open for"))
            }
            capture(app, "\(variant)--current-schedule")
            row.tap()
            reveal(app.buttons["jobs.latest"], app, earlier: false).tap()
            app.navigationBars["Run details"].waitToAppear()
            if !residual || variant != "normal" {
                for index in (residual ? 2 : 1)...4 {
                    let id = "status-attempt-\(index)"
                    let header = app.buttons.matching(identifier: "jobs.attempt.\(id).header").element
                    reveal(header, app, earlier: false)
                    XCTAssertEqual(app.buttons.matching(identifier: "jobs.attempt.\(id).header").count, 1)
                    let value = app.staticTexts.matching(identifier: "jobs.attempt.\(id).executor").element
                    if variant == "normal" { XCTAssertFalse(value.exists) }
                    header.tap()
                    reveal(value, app, earlier: false)
                    if variant == "normal" {
                        XCTAssertEqual(
                            value.label,
                            index == 1 ? "Uses the run executor in Run context." : index == 4 ? "Agent, Not recorded" : "Agent, Backend")
                    }
                    capture(app, "\(variant)--attempt-\(index)")
                    reveal(header, app, earlier: true).tap()
                    if variant == "normal" { XCTAssertFalse(value.exists) }
                }
            }
            reveal(app.staticTexts["Run context"], app, earlier: false)
            capture(app, "\(variant)--run-context")
            if variant == "normal" {
                reveal(app.buttons.matching(identifier: "Technical details").element, app, earlier: false).tap()
                for index in 1...4 {
                    let id = "status-attempt-\(index)"
                    let header = app.buttons.matching(identifier: "jobs.technical.\(id).header").element
                    reveal(header, app, earlier: false)
                    XCTAssertEqual(app.buttons.matching(identifier: "jobs.technical.\(id).header").count, 1)
                    let ownID = app.staticTexts.matching(identifier: "jobs.technical.\(id).id").element
                    XCTAssertFalse(ownID.exists)
                    header.tap()
                    reveal(ownID, app, earlier: false)
                    XCTAssertEqual(ownID.label, "Attempt ID, \(id)")
                    capture(app, "normal--technical-attempt-\(index)")
                    reveal(header, app, earlier: true).tap()
                    XCTAssertFalse(ownID.exists)
                }
            }

            app.navigationBars.buttons.element.tap()
            app.navigationBars["Recurring job"].waitToAppear()
            app.navigationBars.buttons.element.tap()
            app.navigationBars["Agents"].waitToAppear()
            if let priorSort { selectSort(priorSort, sort: sort, app: app) }

        }
    }

    private func selectSort(_ name: String, sort: XCUIElement, app: XCUIApplication) {
        reveal(sort, app, earlier: true)
        if sort.value as? String == name { return }
        sort.tap()
        app.buttons.matching(identifier: name).element.waitToAppear().tap()
        let selected = expectation(for: NSPredicate(format: "value == %@", name), evaluatedWith: sort)
        wait(for: [selected], timeout: 5)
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
        let complete = Set(ids) == Set(expected) && ids.count == expected.count
        let proof = XCTAttachment(
            string: complete
                ? "COMPLETE native order proof"
                : "INCOMPLETE native order proof: model order and viewport evidence only; method PASS does not establish global order")
        proof.name = "sort-proof-completeness"
        proof.lifetime = .keepAlways
        add(proof)
        if complete {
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
