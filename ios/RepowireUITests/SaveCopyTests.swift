import XCTest

/// First staged OS contract observation. This method never selects a destination
/// or claims a completed Save; it exercises the real picker and actual Cancel.
@MainActor
final class SaveCopyTests: XCTestCase {
    override func setUp() {
        super.setUp()
        continueAfterFailure = false
    }

    func testObserveRealExporterAccessibilityContractWithoutAction() throws {
        let app = XCUIApplication.fixtures(extra: ["-filesMetadataFixture", "saveCopy"])
        app.launch()
        app.tab("Conversation")
        let zooms = app.segmentedControls.matching(identifier: "conversation.zoom")
        let zoomAppeared = zooms.element(boundBy: 0).waitForExistence(timeout: 10)
        capture(app, "Fixture default Direct context")
        guard zoomAppeared, zooms.count == 1,
            zooms.element.buttons.matching(identifier: "Direct").count == 1,
            zooms.element.buttons["Direct"].isSelected
        else {
            XCTFail("Fixture must start in the exact Direct conversation context")
            return
        }

        let entries = app.buttons.matching(identifier: "Files in this message")
        let appeared = entries.element(boundBy: 0).waitForExistence(timeout: 10)
        capture(app, "Current exact source before Files entry")
        guard appeared, entries.count == 1,
            let entry = control(entries.element, count: entries.count, app: app, name: "Source-attached Files")
        else {
            XCTFail("Expected one current source-attached Files entry")
            return
        }
        entry.tap()
        let files = app.navigationBars.matching(identifier: "Files")
        let fileRouteAppeared = files.element(boundBy: 0).waitForExistence(timeout: 10)
        let owners = app.collectionViews
        capture(app, "Save Copy bound reference and candidate warning")
        guard fileRouteAppeared, files.count == 1, owners.count == 1 else {
            XCTFail("Expected one current Files route and list")
            return
        }
        let saveQueries = owners.element.buttons.matching(identifier: "Save a copy…")
        let saveAppeared = saveQueries.element(boundBy: 0).waitForExistence(timeout: 10)
        guard saveAppeared, saveQueries.count == 1,
            let save = control(saveQueries.element, count: saveQueries.count, app: app, name: "Exact bound Save a copy")
        else {
            capture(app, "Save Copy is unavailable; no fallback action")
            XCTFail("Expected one eligible Save a copy action in this Files list")
            return
        }
        save.tap()

        let pickers = app.otherElements.matching(identifier: "Browse View (Picker)")
        let pickerAppeared = pickers.element(boundBy: 0).waitForExistence(timeout: 15)
        let headers = app.navigationBars.matching(identifier: "FullDocumentManagerViewControllerNavigationBar")
        let names = app.textFields.matching(identifier: "DOCPicker.filenameTextField")
        capture(app, "System picker contract observation before assertions; no action")
        var facts: [String: Any] = [
            "action_executed": false, "cancel_accepted": false, "save_accepted": false,
            "cleanup_accepted": false, "readiness": false,
            "picker_count": pickers.count, "header_count": headers.count, "filename_count": names.count,
        ]
        if headers.count == 1 {
            let descendants = headers.element.descendants(matching: .any)
            let total = descendants.count
            facts["header_descendant_total"] = total
            facts["header_descendants_truncated"] = total > 128
            facts["header_descendants"] = (0..<min(total, 128)).map { index in
                let element = descendants.element(boundBy: index)
                return [
                    "type": String(describing: element.elementType), "identifier": element.identifier,
                    "label": element.label, "value": String(describing: element.value),
                    "frame": String(describing: element.frame), "hittable": String(element.isHittable),
                ]
            }
        }
        let windowCount = app.windows.count
        facts["window_total"] = windowCount
        facts["windows_truncated"] = windowCount > 16
        facts["window_frames"] = (0..<min(windowCount, 16)).map {
            String(describing: app.windows.element(boundBy: $0).frame)
        }
        let data = try JSONSerialization.data(withJSONObject: facts, options: [.prettyPrinted, .sortedKeys])
        let attachment = XCTAttachment(data: data, uniformTypeIdentifier: "public.json")
        attachment.name = "Observation only; all action and readiness acceptance flags false"
        attachment.lifetime = .keepAlways
        add(attachment)
        guard pickerAppeared, pickers.count == 1, headers.count == 1, names.count == 1,
            names.element.value as? String == "save-copy-fixture"
        else {
            XCTFail("Observed exact picker/header/fixture basename contract is unavailable; no action")
            return
        }
        // Diagnostic completion never certifies cancellation, Save, or cleanup.
        // Leave the actual picker and protected live lease intact; no action.
    }

    func testRealExporterPresentationAndCancel() {
        let app = XCUIApplication.fixtures(extra: ["-filesMetadataFixture", "saveCopy"])
        app.launch()
        app.tab("Conversation")
        let zooms = app.segmentedControls.matching(identifier: "conversation.zoom")
        let zoomAppeared = zooms.element(boundBy: 0).waitForExistence(timeout: 10)
        capture(app, "Fixture default Direct context")
        guard zoomAppeared, zooms.count == 1,
            zooms.element.buttons.matching(identifier: "Direct").count == 1,
            zooms.element.buttons["Direct"].isSelected
        else {
            XCTFail("Fixture must start in the exact Direct conversation context")
            return
        }

        let entries = app.buttons.matching(identifier: "Files in this message")
        let appeared = entries.element(boundBy: 0).waitForExistence(timeout: 10)
        capture(app, "Current exact source before Files entry")
        guard appeared, entries.count == 1,
            let entry = control(entries.element, count: entries.count, app: app, name: "Source-attached Files")
        else {
            XCTFail("Expected one current source-attached Files entry")
            return
        }
        entry.tap()
        let files = app.navigationBars.matching(identifier: "Files")
        let fileRouteAppeared = files.element(boundBy: 0).waitForExistence(timeout: 10)
        let owners = app.collectionViews
        capture(app, "Save Copy bound reference and candidate warning")
        guard fileRouteAppeared, files.count == 1, owners.count == 1 else {
            XCTFail("Expected one current Files route and list")
            return
        }
        let saveQueries = owners.element.buttons.matching(identifier: "Save a copy…")
        let saveAppeared = saveQueries.element(boundBy: 0).waitForExistence(timeout: 10)
        guard saveAppeared, saveQueries.count == 1,
            let save = control(saveQueries.element, count: saveQueries.count, app: app, name: "Exact bound Save a copy")
        else {
            capture(app, "Save Copy is unavailable; no fallback action")
            XCTFail("Expected one eligible Save a copy action in this Files list")
            return
        }
        save.tap()

        // Cancel is the only system action selected in this observation.
        // No guessed Save/Export/local-folder selector is present.
        let systemCancels = app.buttons.matching(identifier: "Cancel")
        let cancelAppeared = systemCancels.element(boundBy: 0).waitForExistence(timeout: 15)
        let cancelOwners = app.navigationBars.containing(.button, identifier: "Cancel")
        capture(app, "Actual system exporter before sole Cancel action")
        guard cancelAppeared, cancelOwners.count == 1 else {
            XCTFail("System Cancel owner is missing or ambiguous; preserve OS hierarchy and stop")
            return
        }
        let owner = cancelOwners.element
        let ownedCancels = owner.buttons.matching(identifier: "Cancel")
        guard ownedCancels.count == 1,
            let cancel = control(
                ownedCancels.element, count: ownedCancels.count, app: app,
                name: "Current system Cancel", navigationOwner: owner)
        else {
            XCTFail("System Cancel must be unique, current and fully readable")
            return
        }
        cancel.tap()
        let systemGone = systemCancels.element(boundBy: 0).waitForNonExistence(timeout: 10)
        capture(app, "After actual system Cancel before return assertions")

        // Reacquire the Files owner after navigation. Do not carry the earlier
        // list/filename anchor query through the OS transition.
        let returnedFiles = app.navigationBars.matching(identifier: "Files")
        let returnedOwners = app.collectionViews
        guard systemGone, returnedFiles.count == 1, returnedOwners.count == 1 else {
            XCTFail("Actual exporter must disappear and return to the unique Files list")
            return
        }
        let returnedSave = returnedOwners.element.buttons.matching(identifier: "Save a copy…")
        guard returnedSave.count == 1 else {
            XCTFail("Returned Files list did not retain the eligible source action")
            return
        }
        let ready = XCTNSPredicateExpectation(predicate: NSPredicate(format: "enabled == true"), object: returnedSave.element)
        let readyResult = XCTWaiter.wait(for: [ready], timeout: 10)
        capture(app, "Actual Cancel returned with no Saved and reusable request state")
        guard readyResult == .completed,
            control(returnedSave.element, count: returnedSave.count, app: app, name: "Save available after cancellation") != nil
        else {
            XCTFail("Cancelled request did not finish releasing its owned state")
            return
        }
        XCTAssertFalse(app.staticTexts["Copy saved."].exists)
        // The workflow performs a read-only app-owned temp-namespace emptiness
        // check after this actual UI path. It does not inspect exported bytes.
    }

    private func control(
        _ element: XCUIElement, count: Int, app: XCUIApplication, name: String, navigationOwner: XCUIElement? = nil
    ) -> XCUIElement? {
        let exists = count == 1 && element.exists
        let frame = exists ? element.frame : .zero
        let window = app.windows.element(boundBy: 0).frame
        let bars = app.navigationBars.allElementsBoundByIndex.filter(\.isHittable).map(\.frame)
        let tabs = app.tabBars.allElementsBoundByIndex.filter(\.isHittable).map(\.frame)
        let keyboards = app.keyboards.allElementsBoundByIndex.map(\.frame)
        let assistants = app.otherElements.matching(identifier: "SystemInputAssistantView")
        let assistantFrames = assistants.allElementsBoundByIndex.map(\.frame)
        let zooms = app.segmentedControls.matching(identifier: "conversation.zoom")
            .allElementsBoundByIndex.filter(\.isHittable).map(\.frame)
        let ownHeader = navigationOwner?.frame
        // Navigation actions live inside their own header; body actions must
        // sit below visible navigation/zoom chrome. Neither waives full bounds.
        let top = ownHeader?.minY ?? max(window.minY, (bars + zooms).map(\.maxY).max() ?? window.minY)
        let bottom = min(window.maxY, (tabs + keyboards + assistantFrames).map(\.minY).min() ?? window.maxY)
        let readable = CGRect(x: window.minX, y: top, width: window.width, height: max(0, bottom - top))
        let observedFrames =
            [frame, readable, window] + bars + tabs + keyboards + assistantFrames + zooms
            + (ownHeader.map { [$0] } ?? [])
        let finite = observedFrames.flatMap { [$0.minX, $0.minY, $0.width, $0.height] }.allSatisfy(\.isFinite)
        let facts = XCTAttachment(
            string:
                "count=\(count) exists=\(exists) frame=\(frame) hit=\(exists && element.isHittable) readable=\(readable) ownHeader=\(String(describing: ownHeader)) bars=\(bars) tabs=\(tabs) keyboard=\(keyboards) assistants=\(assistantFrames) zoom=\(zooms)"
        )
        facts.name = name + " action operands"
        facts.lifetime = .keepAlways
        add(facts)
        capture(app, name + " before action/assertion")
        guard exists, finite, !frame.isEmpty, !readable.isEmpty, assistants.count <= 1,
            readable.contains(frame), window.contains(frame),
            ownHeader.map { $0.contains(frame) } ?? true, element.isEnabled, element.isHittable
        else {
            XCTFail("Control is not uniquely owned and fully readable: \(name)")
            return nil
        }
        return element
    }

    private func capture(_ app: XCUIApplication, _ name: String) {
        let hierarchy = XCTAttachment(string: app.debugDescription)
        hierarchy.name = name + " hierarchy"
        hierarchy.lifetime = .keepAlways
        add(hierarchy)
        let pixels = XCTAttachment(screenshot: app.screenshot())
        pixels.name = name
        pixels.lifetime = .keepAlways
        add(pixels)
    }
}
