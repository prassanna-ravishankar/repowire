import XCTest

/// Mechanism tests only: a phase-injected request is not a real button tap
/// during momentum. Product ConversationView evidence remains a separate gate.
final class NewestRequestProbeTests: XCTestCase {
    override func setUp() {
        super.setUp()
        continueAfterFailure = false
    }

    func testAnIdleButtonRequestReachesTheNewestMessage() {
        let app = launch()
        displace(app, after: 0)
        app.buttons["probe.jump"].tap()
        assertNewest(app, requests: 1)
    }

    func testARequestAtTheDecelerationCallbackReachesTheNewestMessage() {
        let app = launch(inject: true)
        app.scrollViews["probe.scroll"].swipeDown(velocity: .fast)
        wait(app) { $0["injected"] == "true" && $0["requests"] == "1" && $0["phase"] == "idle" }
        capture(app, name: "Deceleration request")
        XCTAssertTrue(facts(app)["events"]?.contains("request-before source=phase-decelerating phase=decelerating") == true)
        assertNewest(app, requests: 1)
    }

    func testARepeatedButtonRequestAfterUserDisplacementReachesTheNewestMessage() {
        let app = launch()
        displace(app, after: 0)
        app.buttons["probe.jump"].tap()
        assertNewest(app, requests: 1)
        displace(app, after: 1)
        app.buttons["probe.jump"].tap()
        assertNewest(app, requests: 2)
    }

    private func launch(inject: Bool = false) -> XCUIApplication {
        let app = XCUIApplication.fixtures(extra: ["-newestProbe"] + (inject ? ["-requestOnDeceleration"] : []))
        // Production Theme.Motion.standard/UIView animations, unlike the usual
        // still fixture run. Record Reduce Motion rather than silently forcing it.
        app.launchArguments.removeAll { $0 == "-stillMotion" }
        app.launch()
        app.staticTexts["probe.newest"].waitToAppear()
        wait(app) { $0["phase"] == "idle" && $0["atEnd"] == "true" && $0["measured"] == "true" }
        let initial = facts(app)
        XCTAssertEqual(initial["stillMotion"], "false")
        XCTAssertEqual(initial["uiAnimations"], "true")
        XCTAssertEqual(initial["fits"], "false")
        XCTAssertEqual(initial["requests"], "0")
        XCTAssertEqual(initial["injected"], "false")
        capture(app, name: "Initial position")
        return app
    }

    private func displace(_ app: XCUIApplication, after requests: Int) {
        app.scrollViews["probe.scroll"].swipeDown(velocity: .fast)
        wait(app) { $0["phase"] == "idle" && $0["atEnd"] == "false" && $0["requests"] == String(requests) }
        capture(app, name: "Displaced after \(requests) requests")
        XCTAssertTrue(app.buttons["probe.jump"].isHittable)
    }

    private func assertNewest(_ app: XCUIApplication, requests: Int) {
        wait(app) { $0["phase"] == "idle" && $0["atEnd"] == "true" && $0["requests"] == String(requests) }
        capture(app, name: "Newest after \(requests) requests")
        // Geometry/end publication and actual rendered visibility are separate.
        let newest = app.staticTexts["probe.newest"]
        let visible = NSPredicate { _, _ in
            let frame = newest.frame
            return newest.exists && newest.isHittable && frame.minY >= app.navigationBars.firstMatch.frame.maxY
                && frame.maxY <= app.staticTexts["probe.composer"].frame.minY
        }
        XCTAssertEqual(XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: visible, object: nil)], timeout: 10), .completed)
        XCTAssertFalse(app.buttons["probe.jump"].isHittable)
    }

    private func wait(_ app: XCUIApplication, until condition: @escaping ([String: String]) -> Bool) {
        let predicate = NSPredicate { _, _ in condition(self.facts(app)) }
        let result = XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: predicate, object: nil)], timeout: 15)
        if result != .completed { capture(app, name: "State wait failed") }
        XCTAssertEqual(result, .completed)
    }

    private func facts(_ app: XCUIApplication) -> [String: String] {
        guard let value = app.staticTexts["probe.state"].value as? String, let data = value.data(using: .utf8),
            let result = try? JSONSerialization.jsonObject(with: data) as? [String: String]
        else { return [:] }
        return result
    }

    private func capture(_ app: XCUIApplication, name: String) {
        let state = XCTAttachment(string: facts(app).description)
        state.name = name
        state.lifetime = .keepAlways
        add(state)
        // Always retain physical observations before any failing state assertion
        // can stop the test. These sequential AX samples are not atomic geometry.
        let physical = XCTAttachment(
            string: """
                uptime=\(ProcessInfo.processInfo.systemUptime)
                newest \(sample(app.staticTexts["probe.newest"]))
                navigation \(sample(app.navigationBars.firstMatch))
                composer \(sample(app.staticTexts["probe.composer"]))
                jump \(sample(app.buttons["probe.jump"]))
                """
        )
        physical.name = "\(name) physical observations"
        physical.lifetime = .keepAlways
        add(physical)
        let pixels = XCTAttachment(screenshot: app.screenshot())
        pixels.name = name
        pixels.lifetime = .keepAlways
        add(pixels)
    }

    private func sample(_ element: XCUIElement) -> String {
        guard element.exists else { return "exists=false" }
        return "exists=true hittable=\(element.isHittable) enabled=\(element.isEnabled) frame=\(element.frame)"
    }
}
