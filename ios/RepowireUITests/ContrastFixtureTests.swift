import XCTest

/// Diagnostic comparison only: no chrome, scrolling, or contrast exemptions.
@MainActor
final class ContrastFixtureTests: XCTestCase {
    override func setUp() { continueAfterFailure = true }

    func testLightCenteredComponents() throws { try audit(appearance: "light") }
    func testDarkCenteredComponents() throws { try audit(appearance: "dark") }

    private func audit(appearance: String) throws {
        let app = XCUIApplication.fixtures(appearance: appearance, extra: ["-contrastFixture"])
        app.launch()
        let allow = app.buttons["question.allow"].waitToAppear()
        XCTAssertTrue(allow.isHittable)
        let marker = app.element("contrast.marker").waitToAppear()
        XCTAssertTrue(app.frame.insetBy(dx: 16, dy: 60).contains(marker.frame))
        XCTAssertTrue(app.frame.insetBy(dx: 16, dy: 60).contains(allow.frame))
        capture(app, name: "\(appearance) before contrast audit")
        let frames = [marker.frame, allow.frame, app.buttons["question.deny"].frame]
        try app.performAccessibilityAudit(for: .contrast) { issue in
            let element = issue.element
            XCTFail(
                "Centered contrast: \(issue.detailedDescription), label=\(element?.label ?? "unattributed") frame=\(element?.frame ?? .null)"
            )
            return true
        }
        capture(app, name: "\(appearance) after contrast audit")
        XCTAssertEqual([marker.frame, allow.frame, app.buttons["question.deny"].frame], frames, "Audit moved centered components")
    }

    private func capture(_ app: XCUIApplication, name: String) {
        let pixels = XCTAttachment(screenshot: app.screenshot())
        pixels.name = name
        pixels.lifetime = .keepAlways
        add(pixels)
        let hierarchy = XCTAttachment(string: app.debugDescription)
        hierarchy.name = "\(name) frames (no scroll probe in fixed fixture)"
        hierarchy.lifetime = .keepAlways
        add(hierarchy)
    }
}
