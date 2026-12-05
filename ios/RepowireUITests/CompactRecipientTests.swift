import XCTest

@MainActor
final class CompactRecipientTests: XCTestCase {
    private let sameName = "Release coordination and compatibility verification"

    override func setUp() {
        super.setUp()
        continueAfterFailure = false
    }

    func testAggregateScopeAndInfoReturnKeepTheCurrentDraft() {
        let app = launch()
        XCTAssertTrue(app.buttons["conversation.talkingTo"].waitToAppear().label.contains("Every agent"))
        expectCue(app, label: "To Orchestrator. Machine: studio")
        let field = app.textViews["composer.text"]
        field.tap()
        field.typeText(" compact check")
        let written = field.value as? String
        inspectInfo(app, scope: app, expected: ["Name: Orchestrator", "Machine: studio", "Address: p-orch", "Peer ID: p-orch"])
        expectCue(app, label: "To Orchestrator. Machine: studio")
        XCTAssertEqual(field.value as? String, written)
        app.segmentedControls["conversation.zoom"].buttons["All"].tap()
        record(app, scope: app, name: "Literal All has no composer")
        XCTAssertEqual(app.descendants(matching: .any).matching(identifier: "composer.destination").count, 0)
        XCTAssertFalse(field.exists)
    }

    func testRemoteQuestionAndFilesUseTheActualBranch() {
        let question = launch(entry: "conversation")
        expectCue(question, label: "Reply to \(sameName). Machine: build-box")
        inspectInfo(
            question, scope: question,
            expected: [
                "Name: \(sameName)", "Machine: build-box", "Address: p-gpu@build-box", "Peer ID: p-gpu",
                "Source reference ID: remote:build-box:p-gpu",
            ])
        question.terminate()

        let files = launch(entry: "conversation", file: true)
        expectCue(files, label: "To \(sameName). Machine: build-box")
        XCTAssertTrue(files.buttons["Remove compact-recipient.txt"].waitToAppear().isHittable)
        inspectInfo(files, scope: files, expected: ["Machine: build-box", "Address: p-gpu@build-box", "Peer ID: p-gpu"])
        files.buttons["Remove compact-recipient.txt"].tap()
        expectCue(files, label: "Reply to \(sameName). Machine: build-box")
        files.buttons["composer.reply.dismiss"].tap()
        expectCue(files, label: "To \(sameName). Machine: build-box")
    }

    func testStandardQuotedReplyDisclosesSameNameOnAnotherMachineAtAXText() {
        let app = launch(entry: "quote", large: true)
        let sheet = app.otherElements["reply.sheet"].waitToAppear()
        expectObservedCue(app, scope: sheet, label: "To \(sameName). Machine: build-box")
        let field = sheet.textViews["composer.text"]
        field.tap()
        field.typeText("Reviewing")
        let written = field.value as? String
        expectObservedCue(app, scope: sheet, label: "To \(sameName). Machine: build-box")
        inspectInfo(app, scope: sheet, expected: ["Name: \(sameName)", "Machine: build-box", "Address: p-gpu@build-box", "Peer ID: p-gpu"])
        expectObservedCue(app, scope: sheet, label: "To \(sameName). Machine: build-box")
        XCTAssertEqual(field.value as? String, written)
        sheet.navigationBars["Reply"].buttons["Close"].tap()
        expectObservedCue(app, label: "To \(sameName). Machine: studio")
        inspectInfo(app, scope: app, expected: ["Name: \(sameName)", "Machine: studio", "Address: p-orch", "Peer ID: p-orch"])
    }

    private func launch(entry: String? = nil, file: Bool = false, large: Bool = false) -> XCUIApplication {
        var extra: [String] = []
        if let entry { extra += ["-compactRecipientEntry", entry] }
        if file { extra.append("-compactRecipientSampleFile") }
        let app = XCUIApplication.fixtures(
            appearance: large ? "dark" : "light", textSize: large ? "UICTContentSizeCategoryAccessibilityXXXL" : nil, extra: extra)
        app.launch()
        return app
    }

    private func expectCue(_ app: XCUIApplication, scope explicit: XCUIElement? = nil, label: String) {
        let scope = explicit ?? app
        let cues = scope.descendants(matching: .any).matching(identifier: "composer.destination")
        let infos = scope.buttons.matching(identifier: "composer.recipient.info")
        let fields = scope.textViews.matching(identifier: "composer.text")
        let attaches = scope.buttons.matching(identifier: "composer.attach")
        let sends = scope.buttons.matching(identifier: "composer.send")
        let ready = NSPredicate { _, _ in
            guard cues.count == 1, infos.count == 1, fields.count == 1, attaches.count == 1, sends.count == 1 else { return false }
            let cue = cues.element(boundBy: 0)
            let info = infos.element(boundBy: 0)
            let field = fields.element(boundBy: 0)
            let usable = self.readable(app, scope: scope)
            return cue.label == label && info.value as? String == label
                && cue.isHittable && info.isHittable && field.isHittable && attaches.element(boundBy: 0).isHittable
                && usable.contains(cue.frame) && usable.contains(info.frame) && usable.contains(field.frame)
                && usable.contains(attaches.element(boundBy: 0).frame) && usable.contains(sends.element(boundBy: 0).frame)
                && cue.frame.maxY <= field.frame.minY
        }
        let result = XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: ready, object: nil)], timeout: 10)
        record(app, scope: scope, name: label)
        XCTAssertEqual(result, .completed, "Compact cue, Info and real input/controls must be usable; no full unbounded-caption contract")
    }

    // Observed usable state after unique existence; not a readiness-within-10s assertion.
    private func expectObservedCue(_ app: XCUIApplication, scope explicit: XCUIElement? = nil, label: String) {
        let scope = explicit ?? app
        let queries = [
            scope.descendants(matching: .any).matching(identifier: "composer.destination"),
            scope.buttons.matching(identifier: "composer.recipient.info"),
            scope.textViews.matching(identifier: "composer.text"),
            scope.buttons.matching(identifier: "composer.attach"),
            scope.buttons.matching(identifier: "composer.send"),
        ]
        let unique = NSPredicate { _, _ in queries.allSatisfy { $0.count == 1 } }
        let existence = XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: unique, object: nil)], timeout: 10)
        let start = ProcessInfo.processInfo.systemUptime
        let counts = queries.map { $0.count }
        var facts = ["existence=\(existence) strictCounts=\(counts) start=\(start)"]
        var failures: [String] = []
        if existence != .completed { failures.append("unique existence wait") }
        if counts != [1, 1, 1, 1, 1] { failures.append("strict unique counts") }
        if failures.isEmpty {
            let elements = queries.map { $0.element(boundBy: 0) }
            let cueLabel = elements[0].label
            let infoValue = elements[1].value as? String
            let hits = elements.prefix(4).map { $0.isHittable }
            let frames = elements.map { $0.frame }
            let appFrame = app.frame
            let scopeFrame = scope.frame
            let nav = scope.navigationBars.allElementsBoundByIndex.map { ($0.frame, $0.isHittable) }
            let zoom = scope.segmentedControls["conversation.zoom"]
            let zoomExists = zoom.exists
            let zoomFrame = zoomExists ? zoom.frame : .zero
            let keyboards = app.keyboards.allElementsBoundByIndex.map { $0.frame }
            let assistants = app.otherElements.matching(identifier: "SystemInputAssistantView").allElementsBoundByIndex.map { $0.frame }
            let tabs = app.tabBars.allElementsBoundByIndex.map { ($0.frame, $0.isHittable) }
            let window = appFrame.intersection(scopeFrame)
            let allFrames =
                frames + [appFrame, scopeFrame, window] + nav.map { $0.0 }
                + (zoomExists ? [zoomFrame] : []) + keyboards + assistants + tabs.map { $0.0 }
            let finite = allFrames.allSatisfy {
                [$0.minX, $0.minY, $0.width, $0.height].allSatisfy { $0.isFinite }
            }
            var reason: String? = nil
            var usable = CGRect.zero
            if !finite {
                reason = "nonfinite source frame"
            } else if window.isEmpty {
                reason = "empty app/scope intersection"
            } else if assistants.count > 1 {
                reason = "ambiguous assistant count"
            } else {
                let top = max(
                    window.minY, nav.filter { $0.1 }.map { $0.0.maxY }.max() ?? window.minY,
                    zoomExists ? zoomFrame.maxY : window.minY)
                var bottom = window.maxY
                if let edge = keyboards.map({ $0.minY }).min() { bottom = min(bottom, edge) }
                if let assistant = assistants.first, assistant.height > 0 { bottom = min(bottom, assistant.minY) }
                if let edge = tabs.filter({ $0.1 }).map({ $0.0.minY }).min() { bottom = min(bottom, edge) }
                if bottom <= top {
                    reason = "nonpositive readable height: top=\(top) bottom=\(bottom)"
                } else {
                    usable = CGRect(x: window.minX, y: top, width: window.width, height: bottom - top)
                }
            }
            if let reason { failures.append("readable: " + reason) }
            for index in frames.indices where frames[index].isEmpty { failures.append("empty frame[\(index)]") }
            if cueLabel != label { failures.append("cue label") }
            if infoValue != label { failures.append("Info value") }
            for index in hits.indices where !hits[index] { failures.append("hittable[\(index)]") }
            for index in frames.indices where !usable.contains(frames[index]) { failures.append("contained[\(index)]") }
            if frames[0].maxY > frames[2].minY { failures.append("cue before field") }
            facts += [
                "expected=\(String(reflecting: label)) cue=\(String(reflecting: cueLabel)) info=\(String(reflecting: infoValue))",
                "hits=\(hits) frames=\(frames)", "app=\(appFrame) scope=\(scopeFrame) window=\(window)",
                "nav=\(nav) zoomExists=\(zoomExists) zoomFrame=\(zoomFrame)",
                "keyboards=\(keyboards) assistants=\(assistants) tabs=\(tabs)",
                "readable=\(usable) zeroReason=\(reason ?? "none")",
            ]
        }
        // No further AX reads until this strict observation and its result are frozen.
        let passed = failures.isEmpty
        facts.append("end=\(ProcessInfo.processInfo.systemUptime) passed=\(passed) failed=\(failures)")
        let attachment = XCTAttachment(string: facts.joined(separator: "\n"))
        attachment.name = "Single strict scoped usable-state observation (sequential, not atomic)"
        attachment.lifetime = .keepAlways
        add(attachment)
        record(app, scope: scope, name: label)
        XCTAssertTrue(passed, "Strict observed usable state: \(failures)")
    }

    private func inspectInfo(_ app: XCUIApplication, scope: XCUIElement, expected: [String]) {
        let info = scope.buttons.matching(identifier: "composer.recipient.info")
        XCTAssertEqual(info.count, 1)
        info.element(boundBy: 0).tap()
        let navigation = app.navigationBars.matching(identifier: "Recipient at opening")
        XCTAssertTrue(navigation.element(boundBy: 0).waitForExistence(timeout: 5))
        XCTAssertEqual(navigation.count, 1)
        let text = app.staticTexts.matching(NSPredicate(format: "label BEGINSWITH %@", "Destination at opening"))
        XCTAssertEqual(text.count, 1)
        let full = text.element(boundBy: 0).label
        record(app, scope: app, name: "Read-only full recipient snapshot beginning")
        for fragment in expected { XCTAssertTrue(full.contains(fragment), "Missing exact identity: \(fragment)") }
        // The existing text sheet is user-scrollable and selectable. A fixed
        // reading gesture captures its continuation; no layout or scroll repair.
        let readers = app.scrollViews.containing(NSPredicate(format: "label == %@", full))
        XCTAssertEqual(readers.count, 1, "The full identity must have one existing native reading container")
        readers.element(boundBy: 0).swipeUp()
        record(app, scope: app, name: "Read-only recipient snapshot after user reading gesture")
        navigation.element(boundBy: 0).buttons["Close"].tap()
    }

    private func readable(_ app: XCUIApplication, scope: XCUIElement) -> CGRect {
        let window = app.frame.intersection(scope.frame)
        let bars = scope.navigationBars.allElementsBoundByIndex.filter(\.isHittable)
        let zoom = scope.segmentedControls["conversation.zoom"]
        let top = max(window.minY, bars.map { $0.frame.maxY }.max() ?? window.minY, zoom.exists ? zoom.frame.maxY : window.minY)
        var bottom = window.maxY
        let keyboards = app.keyboards.allElementsBoundByIndex
        if let edge = keyboards.map({ $0.frame.minY }).min() { bottom = min(bottom, edge) }
        let assistants = app.otherElements.matching(identifier: "SystemInputAssistantView")
        guard assistants.count <= 1 else { return .zero }
        if assistants.count == 1, assistants.element(boundBy: 0).frame.height > 0 {
            bottom = min(bottom, assistants.element(boundBy: 0).frame.minY)
        }
        let tabs = app.tabBars.allElementsBoundByIndex.filter(\.isHittable)
        if let edge = tabs.map({ $0.frame.minY }).min() { bottom = min(bottom, edge) }
        guard bottom > top else { return .zero }
        return CGRect(x: window.minX, y: top, width: window.width, height: bottom - top)
    }

    private func record(_ app: XCUIApplication, scope: XCUIElement, name: String) {
        let facts = XCTAttachment(
            string: "uptime=\(ProcessInfo.processInfo.systemUptime) readable=\(readable(app, scope: scope))\n" + app.debugDescription)
        facts.name = name + " physical and full AX observations"
        facts.lifetime = .keepAlways
        add(facts)
        let pixels = XCTAttachment(screenshot: app.screenshot())
        pixels.name = name
        pixels.lifetime = .keepAlways
        add(pixels)
    }
}
