import XCTest

/// A real ConversationView button path, with shipping diagnostics disabled.
/// XCTest quiescence/AX checks are not proof of a particular SwiftUI scroll phase.
@MainActor
final class ConversationJumpControlTests: XCTestCase {
    override func setUp() {
        super.setUp()
        continueAfterFailure = false
    }

    func testARealConversationButtonReturnsToItsFixedNewestMessage() {
        let app = XCUIApplication.fixtures(extra: ["-fixedLongConversation"])
        // Exercise the shipping spring, not the usual still-motion fixture mode.
        app.launchArguments.removeAll { $0 == "-stillMotion" }
        app.launch()
        app.tab("Agents")
        app.reveal(app.buttons["peer.scroll-control"]).tap()
        let field = app.textViews["composer.text"]
        let newest = app.bubble("Newest fixed conversation message")
        let initial = visibleExpectation(app, newest: newest, field: field)
        let initialResult = XCTWaiter.wait(for: [initial], timeout: 15)
        capture(app, name: "Fixed conversation initially visible")
        XCTAssertEqual(initialResult, .completed)
        XCTAssertEqual(field.value as? String, "", "The control must not inherit a saved draft")
        XCTAssertFalse(app.keyboards.firstMatch.exists)

        // One genuine user displacement. No sends, arrivals, phase injection,
        // request tracing, geometry overlay, sleeps or tap retries.
        app.swipeDown(velocity: .fast)
        let jump = app.buttons["conversation.jump"]
        let displaced = NSPredicate { _, _ in
            guard jump.exists, jump.isHittable else { return false }
            return !newest.exists || !newest.isHittable || newest.frame.maxY > field.frame.minY
        }
        let displacedResult = XCTWaiter.wait(
            for: [XCTNSPredicateExpectation(predicate: displaced, object: nil)], timeout: 15)
        capture(app, name: "Fixed conversation displaced before real tap")
        XCTAssertEqual(displacedResult, .completed)
        jump.tap()

        // Keep rendered visibility separate from the chip. Capture both physical
        // observations before a failed assertion can stop execution.
        let returned = visibleExpectation(app, newest: newest, field: field, requireNoJump: true)
        let returnedResult = XCTWaiter.wait(for: [returned], timeout: 15)
        capture(app, name: "Fixed conversation after real jump")
        XCTAssertEqual(returnedResult, .completed)
        XCTAssertEqual(field.value as? String, "")
        XCTAssertFalse(app.keyboards.firstMatch.exists)
    }

    private func visibleExpectation(
        _ app: XCUIApplication, newest: XCUIElement, field: XCUIElement, requireNoJump: Bool = false
    ) -> XCTNSPredicateExpectation {
        let predicate = NSPredicate { _, _ in
            guard newest.exists, newest.isHittable, field.exists, app.navigationBars.firstMatch.exists else { return false }
            let frame = newest.frame
            let window = app.frame
            let inBounds =
                frame.minY >= app.navigationBars.firstMatch.frame.maxY && frame.maxY <= field.frame.minY
                && frame.minX >= window.minX && frame.maxX <= window.maxX
            return inBounds && (!requireNoJump || !app.buttons["conversation.jump"].exists)
        }
        return XCTNSPredicateExpectation(predicate: predicate, object: nil)
    }

    private func capture(_ app: XCUIApplication, name: String) {
        let facts = XCTAttachment(
            string: """
                uptime=\(ProcessInfo.processInfo.systemUptime)
                launchArguments=\(app.launchArguments)
                newest \(sample(app.bubble("Newest fixed conversation message")))
                navigation \(sample(app.navigationBars.firstMatch))
                composer \(sample(app.textViews["composer.text"]))
                jump \(sample(app.buttons["conversation.jump"]))
                keyboard \(sample(app.keyboards.firstMatch))
                """
        )
        facts.name = "\(name) sequential physical observations"
        facts.lifetime = .keepAlways
        add(facts)
        let pixels = XCTAttachment(screenshot: app.screenshot())
        pixels.name = name
        pixels.lifetime = .keepAlways
        add(pixels)
    }

    private func sample(_ element: XCUIElement) -> String {
        guard element.exists else { return "exists=false" }
        return
            "exists=true hittable=\(element.isHittable) enabled=\(element.isEnabled) frame=\(element.frame) value=\(String(describing: element.value))"
    }
}
