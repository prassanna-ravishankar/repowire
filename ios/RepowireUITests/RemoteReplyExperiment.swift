import XCTest

extension FlowTests {
    /// Diagnostic comparison only: no app behavior or routing assertion changes.
    func exerciseRemoteReply(stationaryBody: Bool) {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.reveal(app.buttons["peer.gpu-runner"]).tap()
        let field = app.textViews["composer.text"].waitToAppear()
        field.tap()
        field.typeText("Start the benchmark")
        app.buttons["composer.send"].tap()
        let answer = app.bubble("Looking now").waitToAppear(10)
        remoteReplyEvidence(app, target: answer, stage: "first-answer-observed")
        var target = answer
        if stationaryBody {
            app.bubble("Benchmarks done").waitToAppear(10)
            // Match the inner message body, excluding the combined caption row.
            target =
                app.staticTexts.matching(
                    NSPredicate(format: "label == %@", "Got it. Looking now; I'll report back here.")
                ).firstMatch
            var previous: CGRect?
            var unchanged = 0
            let stable = XCTNSPredicateExpectation(
                predicate: NSPredicate { _, _ in
                    guard target.exists, target.isHittable,
                        self.remoteReplyReadableBounds(app).contains(target.frame), !target.frame.isEmpty
                    else {
                        previous = nil
                        unchanged = 0
                        return false
                    }
                    let frame = target.frame
                    unchanged = frame == previous ? unchanged + 1 : 0
                    previous = frame
                    return unchanged >= 2
                }, object: nil)
            XCTAssertEqual(XCTWaiter().wait(for: [stable], timeout: 10), .completed, "Visible body must settle")
        }
        remoteReplyEvidence(app, target: target, stage: "before-press")
        target.press(forDuration: 1)
        remoteReplyEvidence(app, target: target, stage: "after-press")
        app.buttons["Reply"].waitToAppear().tap()
        app.element("reply.original").waitToAppear()
        app.keyboards.firstMatch.waitToAppear()
        app.textViews["composer.text"].firstMatch.typeText("Thanks, post the numbers")
        app.buttons["composer.send"].firstMatch.tap()
        app.bubble("Thanks, post the numbers").waitToAppear(10)
        XCTAssertFalse(
            app.staticTexts.matching(NSPredicate(format: "label CONTAINS 'no peer'")).firstMatch.exists,
            "Sent to its address")
        remoteReplyEvidence(app, target: target, stage: "follow-up-sent")
    }

    private func remoteReplyReadableBounds(_ app: XCUIApplication) -> CGRect {
        let navigation = app.navigationBars.firstMatch
        let composer = app.textViews["composer.text"].firstMatch
        guard navigation.exists, composer.exists else { return .zero }
        let top = navigation.frame.maxY
        let keyboardTop = app.keyboards.firstMatch.exists ? app.keyboards.firstMatch.frame.minY : app.frame.maxY
        let bottom = min(composer.frame.minY, keyboardTop)
        guard bottom > top else { return .zero }
        return CGRect(x: app.frame.minX, y: top, width: app.frame.width, height: bottom - top)
    }

    private func remoteReplyEvidence(_ app: XCUIApplication, target: XCUIElement, stage: String) {
        XCTContext.runActivity(named: "remote-reply \(stage) @\(Date().timeIntervalSince1970)") { activity in
            let text = """
                observedAt=\(Date().timeIntervalSince1970)
                targetFrame=\(target.frame) hittable=\(target.isHittable)
                keyboard=\(app.keyboards.firstMatch.exists)
                secondArrivalObserved=\(app.bubble("Benchmarks done").exists)
                readableBounds=\(remoteReplyReadableBounds(app))
                sideways=\(app.element("conversation.sideways").exists ? String(describing: app.element("conversation.sideways").value) : "absent")
                \(app.debugDescription)
                """
            let hierarchy = XCTAttachment(string: text)
            hierarchy.lifetime = .keepAlways
            activity.add(hierarchy)
            let screenshot = XCTAttachment(screenshot: app.screenshot())
            screenshot.lifetime = .keepAlways
            activity.add(screenshot)
        }
    }
}
