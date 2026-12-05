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
        expectCue(app, scope: sheet, label: "To \(sameName). Machine: build-box", observeOperands: true)
        let field = sheet.textViews["composer.text"]
        field.tap()
        field.typeText("Reviewing")
        let written = field.value as? String
        expectCue(app, scope: sheet, label: "To \(sameName). Machine: build-box")
        inspectInfo(app, scope: sheet, expected: ["Name: \(sameName)", "Machine: build-box", "Address: p-gpu@build-box", "Peer ID: p-gpu"])
        expectCue(app, scope: sheet, label: "To \(sameName). Machine: build-box")
        XCTAssertEqual(field.value as? String, written)
        sheet.navigationBars["Reply"].buttons["Close"].tap()
        expectCue(app, label: "To \(sameName). Machine: studio")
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

    private func expectCue(_ app: XCUIApplication, scope explicit: XCUIElement? = nil, label: String, observeOperands: Bool = false) {
        let scope = explicit ?? app
        let cues = scope.descendants(matching: .any).matching(identifier: "composer.destination")
        let infos = scope.buttons.matching(identifier: "composer.recipient.info")
        let fields = scope.textViews.matching(identifier: "composer.text")
        let attaches = scope.buttons.matching(identifier: "composer.attach")
        let sends = scope.buttons.matching(identifier: "composer.send")
        var lastOperands = "No predicate evaluation recorded"
        let ready = NSPredicate { _, _ in
            if observeOperands {
                let evaluationStart = ProcessInfo.processInfo.systemUptime
                let queries = [("cue", cues), ("info", infos), ("field", fields), ("attach", attaches), ("send", sends)]
                let counts = queries.map { ($0.0, $0.1.count) }
                var clauses = counts.map { ("\($0.0).count == 1", $0.1 == 1) }
                var facts = counts.map { "\($0.0).count=\($0.1)" }
                if counts.allSatisfy({ $0.1 == 1 }) {
                    let elements = queries.map { ($0.0, $0.1.element(boundBy: 0)) }
                    let cueLabel = elements[0].1.label
                    let infoValue = elements[1].1.value as? String
                    let hits = elements.prefix(4).map { $0.1.isHittable }
                    let frames = elements.map { $0.1.frame }
                    let usable = self.readable(app, scope: scope)
                    clauses += [("cue.label == expected", cueLabel == label), ("info.value == expected", infoValue == label)]
                    for index in 0..<4 { clauses.append(("\(elements[index].0).hittable", hits[index])) }
                    for index in 0..<5 { clauses.append(("\(elements[index].0).contained", usable.contains(frames[index]))) }
                    clauses.append(("cue before field", frames[0].maxY <= frames[2].minY))
                    facts.append("cue.label=\(String(reflecting: cueLabel)) info.value=\(String(reflecting: infoValue))")
                    facts += elements.indices.map {
                        "\(elements[$0].0): frame=\(frames[$0])"
                    }
                    facts += hits.indices.map { "\(elements[$0].0).hittable=\(hits[$0])" }
                    facts.append("readable=\(usable)")
                }
                // Freeze the evaluated result before any additional diagnostic queries.
                let passed = clauses.allSatisfy { $0.1 }
                facts.append("evaluationStart=\(evaluationStart) evaluationEnd=\(ProcessInfo.processInfo.systemUptime)")
                lastOperands =
                    (facts + [
                        "expected=\(String(reflecting: label))", "result=\(passed)", "failed=\(clauses.filter { !$0.1 }.map { $0.0 })",
                    ]).joined(separator: "\n")
                return passed
            }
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
        let waitStart = ProcessInfo.processInfo.systemUptime
        let result = XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: ready, object: nil)], timeout: 10)
        let waitEnd = ProcessInfo.processInfo.systemUptime
        if observeOperands {
            var chrome = ["waitStart=\(waitStart) waitEnd=\(waitEnd)"]
            chrome.append("Post-wait readable inputs (sequential, not atomic): app=\(app.frame) scope=\(scope.frame)")
            chrome.append("nav=\(scope.navigationBars.allElementsBoundByIndex.map { "frame=\($0.frame) hittable=\($0.isHittable)" })")
            let zoom = scope.segmentedControls["conversation.zoom"]
            chrome.append("zoom.exists=\(zoom.exists) frame=\(zoom.exists ? zoom.frame : .zero)")
            chrome.append("keyboards=\(app.keyboards.allElementsBoundByIndex.map { $0.frame })")
            chrome.append(
                "assistants=\(app.otherElements.matching(identifier: "SystemInputAssistantView").allElementsBoundByIndex.map { $0.frame })"
            )
            chrome.append("tabs=\(app.tabBars.allElementsBoundByIndex.map { "frame=\($0.frame) hittable=\($0.isHittable)" })")
            let facts = XCTAttachment(string: lastOperands + "\n" + chrome.joined(separator: "\n"))
            facts.name = "Frozen last scoped cue predicate operands"
            facts.lifetime = .keepAlways
            add(facts)
        }
        record(app, scope: scope, name: label)
        XCTAssertEqual(result, .completed, "Compact cue, Info and real input/controls must be usable; no full unbounded-caption contract")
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
