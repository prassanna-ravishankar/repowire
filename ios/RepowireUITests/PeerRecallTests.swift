import XCTest

@MainActor
final class PeerRecallTests: XCTestCase {
    override func setUp() {
        super.setUp()
        continueAfterFailure = false
    }

    func testPeerRecallKeepsExactResultAndBackContext() {
        let app = openHistory(mode: "available", peer: "orchestrator")
        search(app, text: "café")
        let hit = app.buttons["recall.result.history:recall-session:turn-50"]
        XCTAssertTrue(hit.waitToAppear().isHittable)
        hit.tap()
        let body = app.staticTexts["recall.fullText"].waitToAppear()
        XCTAssertTrue(body.label.contains("Recall 50 on studio"))
        capture(app, "Exact in-window home recall item")
        app.buttons["Captured recent context"].tap()
        XCTAssertTrue(app.staticTexts["Selected item"].waitToAppear().exists)
        capture(app, "Captured context anchored to selected item")
        app.navigationBars["History item"].buttons.element(boundBy: 0).tap()
        XCTAssertTrue(app.buttons["recall.result.history:recall-session:turn-50"].waitToAppear().isHittable)
        XCTAssertEqual(app.searchFields.element(boundBy: 0).value as? String, "café")
        capture(app, "Back retains submitted query and results")
    }

    func testRemoteRecallAndAvailabilityStayHonest() {
        let app = openHistory(mode: "degraded", peer: "gpu-runner", large: true)
        search(app, text: "café")
        XCTAssertTrue(app.staticTexts["recall.availability"].waitToAppear().label.contains("unavailable"))
        guard openVisibleRemoteResult(app) else { return }
        let body = app.staticTexts["recall.fullText"].waitToAppear()
        XCTAssertTrue(body.label.contains("Recall 0 on build-box"))
        capture(app, "Remote exact full item and context limit at Accessibility Large")
        app.swipeUp()
        capture(app, "User reading long returned item")
        app.terminate()

        let unavailable = openHistory(mode: "degradedEmpty", peer: "orchestrator")
        search(unavailable, text: "café")
        XCTAssertTrue(unavailable.staticTexts["recall.empty"].waitToAppear().label.contains("available data"))
        capture(unavailable, "Degraded no-match retains availability limitation")
        unavailable.terminate()

        let offline = openHistory(mode: "offline", peer: "orchestrator")
        XCTAssertTrue(offline.staticTexts["recall.error"].waitToAppear().label.contains("offline"))
        capture(offline, "Offline is not no matches")
    }

    private func openHistory(mode: String, peer: String, large: Bool = false) -> XCUIApplication {
        let app = XCUIApplication.fixtures(
            appearance: large ? "dark" : "light", textSize: large ? "UICTContentSizeCategoryAccessibilityL" : nil,
            extra: ["-recallFixture", mode])
        app.launch()
        app.tab("Agents")
        if peer == "gpu-runner" {
            let fields = app.searchFields
            XCTAssertTrue(fields.element(boundBy: 0).waitToAppear().exists)
            XCTAssertEqual(fields.count, 1)
            let field = fields.element(boundBy: 0)
            XCTAssertTrue(field.isHittable)
            field.tap()
            field.typeText("gpu-runner@build-box\n")
            let matches = app.buttons.matching(identifier: "peer.gpu-runner")
            XCTAssertTrue(matches.element(boundBy: 0).waitToAppear().exists)
            let count = matches.count
            let value = field.value as? String
            let nav = app.navigationBars.allElementsBoundByIndex.filter(\.isHittable).map { $0.frame }
            let keyboards = app.keyboards.allElementsBoundByIndex.map { $0.frame }
            let tabs = app.tabBars.allElementsBoundByIndex.filter(\.isHittable).map { $0.frame }
            let assistants = app.otherElements.matching(identifier: "SystemInputAssistantView").allElementsBoundByIndex.map { $0.frame }
            let top = max(app.frame.minY, nav.map { $0.maxY }.max() ?? app.frame.minY)
            let bottom = (keyboards + tabs + assistants.filter { !$0.isEmpty }).map { $0.minY }.min() ?? app.frame.maxY
            let usable = CGRect(x: app.frame.minX, y: top, width: app.frame.width, height: max(0, bottom - top))
            let row = count == 1 ? matches.element(boundBy: 0) : nil
            let rowFrame = row?.frame ?? .zero
            let hittable = row?.isHittable ?? false
            let facts = XCTAttachment(
                string:
                    "query=\(value ?? "missing") count=\(count) row=\(rowFrame) hittable=\(hittable) usable=\(usable) nav=\(nav) keyboards=\(keyboards) assistants=\(assistants) tabs=\(tabs)"
            )
            facts.name = "Exact remote Agents search entry operands (sequential)"
            facts.lifetime = .keepAlways
            add(facts)
            capture(app, "Exact remote Agents search entry")
            XCTAssertEqual(value, "gpu-runner@build-box")
            XCTAssertEqual(count, 1)
            XCTAssertLessThanOrEqual(assistants.count, 1)
            XCTAssertTrue(hittable && !rowFrame.isEmpty && usable.contains(rowFrame))
        }
        let agent = app.buttons["peer.\(peer)"]
        XCTAssertTrue(agent.waitToAppear().isHittable)
        agent.tap()
        app.buttons["conversation.info"].waitToAppear().tap()
        // Existing About list: a real reading gesture exposes the inspection entry.
        app.swipeUp()
        if peer == "gpu-runner" {
            // The first gesture expands the native medium sheet. Its List
            // remains at the top at Accessibility Large; scroll that owner once.
            let machines = app.staticTexts.matching(identifier: "info.machine")
            let machineAppeared = machines.element(boundBy: 0).waitForExistence(timeout: 5)
            let lists = app.collectionViews.containing(.staticText, identifier: "info.machine")
            capture(app, "Expanded remote About before scoped reading gesture")
            let machineCount = machines.count
            let listCount = lists.count
            let machineLabel = machineCount == 1 ? machines.element(boundBy: 0).label : nil
            let listHittable = listCount == 1 && lists.element(boundBy: 0).isHittable
            let machine = machineCount == 1 ? machines.element(boundBy: 0) : nil
            let machineFrame = machine?.frame ?? .zero
            let machineHittable = machine?.isHittable ?? false
            let listFrame = listCount == 1 ? lists.element(boundBy: 0).frame : .zero
            let ownerBars = app.navigationBars.allElementsBoundByIndex.filter {
                $0.isHittable && $0.buttons.matching(NSPredicate(format: "label == %@", "Close")).count == 1
            }
            let ownerTop = ownerBars.map { $0.frame.maxY }.max() ?? app.frame.maxY
            let ownerKeyboards = app.keyboards.allElementsBoundByIndex.map { $0.frame }
            let ownerBottom = min(app.frame.maxY, ownerKeyboards.map { $0.minY }.min() ?? app.frame.maxY)
            let ownerUsable = CGRect(x: app.frame.minX, y: ownerTop, width: app.frame.width, height: max(0, ownerBottom - ownerTop))
            let finiteFrame = [
                machineFrame.minX, machineFrame.minY, machineFrame.width, machineFrame.height,
                listFrame.minX, listFrame.minY, listFrame.width, listFrame.height,
            ].allSatisfy { $0.isFinite }
            let ownerFacts = XCTAttachment(
                string:
                    "machineCount=\(machineCount) machine=\(machineLabel ?? "missing") lists=\(listCount) listHit=\(listHittable) listFrame=\(listFrame) machineHit=\(machineHittable) machineFrame=\(machineFrame) bars=\(ownerBars.count) keyboards=\(ownerKeyboards) usable=\(ownerUsable)"
            )
            ownerFacts.name = "Remote About gesture target operands (sequential)"
            ownerFacts.lifetime = .keepAlways
            add(ownerFacts)
            guard machineAppeared, machineCount == 1, machineLabel == "Machine, build-box", listCount == 1,
                ownerBars.count == 1, finiteFrame, !machineFrame.isEmpty, machineHittable,
                ownerUsable.contains(machineFrame), listFrame.contains(machineFrame), let machine
            else {
                capture(app, "Remote About machine gesture target is unavailable or ambiguous; no gesture")
                XCTFail("Expected one fully visible hittable build-box machine leaf owned by the About list")
                return app
            }
            // Gesture on the verified visible child; List container hit testing is diagnostic only.
            machine.swipeUp()
            // Read the next visible canonical reference in the same About list once.
            let referencePredicate = NSPredicate(format: "label == %@", "Peer ID, p-gpu")
            let references = app.staticTexts.matching(referencePredicate)
            let referenceLists = app.collectionViews.containing(referencePredicate)
            let referenceCount = references.count
            let referenceListCount = referenceLists.count
            let reference = referenceCount == 1 ? references.element(boundBy: 0) : nil
            let referenceFrame = reference?.frame ?? .zero
            let referenceHit = reference?.isHittable ?? false
            let referenceLabel = reference?.label ?? "missing"
            let referenceListFrame = referenceListCount == 1 ? referenceLists.element(boundBy: 0).frame : .zero
            let referenceBars = app.navigationBars.allElementsBoundByIndex.filter {
                $0.isHittable && $0.buttons.matching(NSPredicate(format: "label == %@", "Close")).count == 1
            }
            let referenceKeyboards = app.keyboards.allElementsBoundByIndex.map { $0.frame }
            let referenceTop = referenceBars.map { $0.frame.maxY }.max() ?? app.frame.maxY
            let referenceBottom = min(app.frame.maxY, referenceKeyboards.map { $0.minY }.min() ?? app.frame.maxY)
            let referenceUsable = CGRect(
                x: app.frame.minX, y: referenceTop, width: app.frame.width, height: max(0, referenceBottom - referenceTop))
            let referenceFacts = XCTAttachment(
                string:
                    "peer=p-gpu machine=build-box (verified entry) referenceLabel=\(referenceLabel) references=\(referenceCount) owners=\(referenceListCount) reference=\(referenceFrame) hit=\(referenceHit) owner=\(referenceListFrame) previousOwner=\(listFrame) bars=\(referenceBars.map { $0.frame }) keyboards=\(referenceKeyboards) usable=\(referenceUsable)"
            )
            referenceFacts.name = "Remote About canonical reference staged reading operands (sequential)"
            referenceFacts.lifetime = .keepAlways
            add(referenceFacts)
            capture(app, "Remote About canonical reference before second staged reading gesture")
            let referenceGuard = RecallGestureGuard(
                referenceCount: referenceCount, ownerCount: referenceListCount, closeCount: referenceBars.count,
                referenceLabel: referenceLabel, hittable: referenceHit, reference: referenceFrame,
                owner: referenceListFrame, close: referenceBars.first?.frame ?? .zero, readable: referenceUsable)
            guard referenceGuard.permitsCanonicalPeerReading, let reference
            else {
                XCTFail("Expected the fully visible canonical p-gpu reference in the same About list; no second gesture")
                return app
            }
            let referenceRoute = referenceBars.first?.identifier
            reference.swipeUp()
            // Reacquire the current owner independently of the now-scrolled reference.
            let currentLists = app.collectionViews
            let currentListCount = currentLists.count
            let bars = app.navigationBars.allElementsBoundByIndex.filter {
                $0.isHittable && $0.buttons.matching(NSPredicate(format: "label == %@", "Close")).count == 1
            }
            let currentRoute = bars.first?.identifier
            let currentOwnerFrame = currentListCount == 1 ? currentLists.element(boundBy: 0).frame : .zero
            let currentOwnerFacts = XCTAttachment(
                string:
                    "owners=\(currentListCount) owner=\(currentOwnerFrame) closeBars=\(bars.count) currentRoute=\(currentRoute ?? "missing") previousRoute=\(referenceRoute ?? "missing")"
            )
            currentOwnerFacts.name = "Remote About current post-reading owner (sequential)"
            currentOwnerFacts.lifetime = .keepAlways
            add(currentOwnerFacts)
            guard currentListCount == 1, bars.count == 1, let referenceRoute, !referenceRoute.isEmpty,
                currentRoute == referenceRoute, finitePositive(currentOwnerFrame)
            else {
                capture(app, "Current About owner unavailable or ambiguous after reading; no tap")
                XCTFail("Expected the unique current About list and unchanged route with Close")
                return app
            }
            let entries = currentLists.element(boundBy: 0).buttons.matching(identifier: "info.searchHistory")
            let appeared = entries.element(boundBy: 0).waitForExistence(timeout: 5)
            let count = entries.count
            let candidate = count == 1 ? entries.element(boundBy: 0) : nil
            let frame = candidate?.frame ?? .zero
            let hittable = candidate?.isHittable ?? false
            let top = bars.map { $0.frame.maxY }.max() ?? app.frame.maxY
            let keyboards = app.keyboards.allElementsBoundByIndex.map { $0.frame }
            let bottom = min(app.frame.maxY, keyboards.map { $0.minY }.min() ?? app.frame.maxY)
            let usable = CGRect(x: app.frame.minX, y: top, width: app.frame.width, height: max(0, bottom - top))
            let facts = XCTAttachment(
                string:
                    "appeared=\(appeared) count=\(count) frame=\(frame) hittable=\(hittable) bars=\(bars.map { $0.frame }) keyboards=\(keyboards) usable=\(usable)"
            )
            facts.name = "Remote About Search history entry operands (sequential)"
            facts.lifetime = .keepAlways
            add(facts)
            capture(app, "Remote About after one scoped reading gesture")
            guard appeared, count == 1, bars.count == 1, hittable, finitePositive(frame),
                usable.contains(frame), currentOwnerFrame.contains(frame), let candidate
            else {
                XCTFail("Search history must be unique and fully readable in its current About owner; no tap")
                return app
            }
            candidate.tap()
            XCTAssertTrue(app.navigationBars["Search history"].waitToAppear().exists)
            return app
        }
        let entry = app.buttons["info.searchHistory"]
        XCTAssertTrue(entry.waitToAppear().isHittable)
        entry.tap()
        XCTAssertTrue(app.navigationBars["Search history"].waitToAppear().exists)
        return app
    }

    private func openVisibleRemoteResult(_ app: XCUIApplication) -> Bool {
        let explanation = "Search covers this active binding snapshot, not every saved session."
        let leaves = app.staticTexts.matching(NSPredicate(format: "label == %@", explanation))
        let lists = app.collectionViews.containing(NSPredicate(format: "label == %@", explanation))
        let leafCount = leaves.count
        let listCount = lists.count
        guard leafCount == 1, listCount == 1 else {
            capture(app, "Remote result reading owner missing or ambiguous; no gesture")
            XCTFail("Expected one exact binding explanation and owning List; leaves=\(leafCount) lists=\(listCount)")
            return false
        }
        let leaf = leaves.element(boundBy: 0)
        let list = lists.element(boundBy: 0)
        let leafFrame = leaf.frame
        let leafHit = leaf.isHittable
        let listFrame = list.frame
        let before = recallReadableRegion(app, stage: "Before remote result reading gesture")
        let ownerFacts = XCTAttachment(string: "leaves=\(leafCount) lists=\(listCount) leaf=\(leafFrame) hit=\(leafHit) list=\(listFrame)")
        ownerFacts.name = "Remote result gesture owner operands (sequential)"
        ownerFacts.lifetime = .keepAlways
        add(ownerFacts)
        capture(app, "Remote result before one reading gesture")
        guard let before, finitePositive(leafFrame), finitePositive(listFrame), leafHit,
            before.contains(leafFrame), listFrame.contains(leafFrame)
        else {
            XCTFail(
                "Exact binding explanation must be fully readable and hittable before its sole swipe; frame=\(leafFrame) hit=\(leafHit) list=\(listFrame)"
            )
            return false
        }
        leaf.swipeUp()
        // Every query below starts at the current tree, not the virtualized explanation.
        let currentLists = app.collectionViews
        let currentOwnerCount = currentLists.count
        let currentOwnerFrame = currentOwnerCount == 1 ? currentLists.element(boundBy: 0).frame : .zero
        let currentSearches = app.searchFields
        let currentSearchCount = currentSearches.count
        let currentSearch = currentSearchCount == 1 ? currentSearches.element(boundBy: 0) : nil
        let currentSearchLabel = currentSearch?.label ?? "missing"
        let currentQuery = currentSearch?.value as? String ?? "missing"
        let hits =
            currentOwnerCount == 1
            ? currentLists.element(boundBy: 0).buttons.matching(identifier: "recall.result.history:recall-session:turn-0") : nil
        let count = hits?.count ?? 0
        let hit = count == 1 ? hits?.element(boundBy: 0) : nil
        let identifier = hit?.identifier ?? "missing"
        let frame = hit?.frame ?? .zero
        let hittable = hit?.isHittable ?? false
        let after = recallReadableRegion(app, stage: "After remote result reading gesture")
        let currentGuard = RecallResultGuard(
            ownerCount: currentOwnerCount, searchCount: currentSearchCount, searchLabel: currentSearchLabel,
            query: currentQuery, resultCount: count, resultIdentifier: identifier, hittable: hittable,
            owner: currentOwnerFrame, result: frame, readable: after ?? .zero)
        let facts = XCTAttachment(
            string:
                "owners=\(currentOwnerCount) owner=\(currentOwnerFrame) searches=\(currentSearchCount) searchLabel=\(currentSearchLabel) query=\(currentQuery) count=\(count) id=\(identifier) frame=\(frame) hit=\(hittable) readable=\(String(describing: after)) passed=\(currentGuard.permitsExactResultTap)"
        )
        facts.name = "Remote exact result current owner and landing operands (sequential)"
        facts.lifetime = .keepAlways
        add(facts)
        capture(app, "Remote result after one reading gesture, before sole tap")
        guard currentGuard.permitsExactResultTap, let hit else {
            XCTFail("Exact turn-0 result must fit its unique current owner and readable region after one gesture; no tap or retry")
            return false
        }
        hit.tap()
        return true
    }

    private func finitePositive(_ frame: CGRect) -> Bool {
        [frame.minX, frame.minY, frame.width, frame.height].allSatisfy { $0.isFinite }
            && frame.width > 0 && frame.height > 0
    }

    private func recallReadableRegion(_ app: XCUIApplication, stage: String) -> CGRect? {
        let window = app.frame
        let bars = app.navigationBars.allElementsBoundByIndex.map { $0.frame }
        let searches = app.searchFields.allElementsBoundByIndex.map { $0.frame }
        let keyboards = app.keyboards.allElementsBoundByIndex.map { $0.frame }
        let assistants = app.otherElements.matching(identifier: "SystemInputAssistantView").allElementsBoundByIndex.map { $0.frame }
        let top = max(window.minY, bars.map { $0.maxY }.max() ?? window.minY)
        let bottom =
            ([window.maxY] + searches.map { $0.minY } + keyboards.map { $0.minY } + assistants.map { $0.minY }).min() ?? window.maxY
        let region = CGRect(x: window.minX, y: top, width: window.width, height: max(0, bottom - top))
        let facts = XCTAttachment(
            string: "window=\(window) nav=\(bars) searches=\(searches) keyboards=\(keyboards) assistants=\(assistants) region=\(region)")
        facts.name = stage + " readable operands (sequential)"
        facts.lifetime = .keepAlways
        add(facts)
        guard searches.count == 1, assistants.count <= 1, finitePositive(window),
            (bars + searches + keyboards + assistants).allSatisfy(finitePositive), finitePositive(region)
        else { return nil }
        return region
    }

    private func search(_ app: XCUIApplication, text: String) {
        let fields = app.searchFields
        XCTAssertEqual(fields.count, 1)
        let field = fields.element(boundBy: 0)
        XCTAssertTrue(field.isHittable)
        field.tap()
        field.typeText(text + "\n")
    }

    private func capture(_ app: XCUIApplication, _ name: String) {
        let facts = XCTAttachment(string: app.debugDescription)
        facts.name = name + " hierarchy"
        facts.lifetime = .keepAlways
        add(facts)
        let pixels = XCTAttachment(screenshot: app.screenshot())
        pixels.name = name
        pixels.lifetime = .keepAlways
        add(pixels)
    }
}
