import XCTest

/// Pins for #1180's typesetting, before names, hosts, paths and ids move to
/// their own view: what VoiceOver hears, and how rows behave.
@MainActor
final class TypesettingTests: XCTestCase {
    private static let largest = "UICTContentSizeCategoryAccessibilityXXXL"

    override func setUp() {
        continueAfterFailure = false
    }

    /// The labels VoiceOver would speak as "no language" ("zxx: 0" when none),
    /// computed as the value is read.
    private func audit(_ app: XCUIApplication) -> String {
        app.element("debug.speechAudit").waitToAppear().value as? String ?? ""
    }

    /// Names, hosts and paths speak in the user's language on the screens
    /// that show the most of them, at the largest size.
    func testNamesSpeakInTheUsersLanguage() {
        let app = XCUIApplication.fixtures(textSize: Self.largest, extra: ["-speechAudit"])
        app.launch()
        app.tab("Agents")
        app.buttons["peer.orchestrator"].waitToAppear()
        XCTAssertEqual(audit(app), "zxx: 0", "Agents")

        app.reveal(app.buttons["peer.backend"]).tap()
        // The thread stays under About's sheet: About must add nothing to it
        // (its own code lines are the markdown test's).
        app.buttons["agent.info"].waitToAppear()
        let thread = audit(app)
        app.buttons["agent.info"].tap()
        app.reveal(app.element("info.machine"))
        XCTAssertEqual(audit(app), thread, "About")
        app.closeSheet()
        app.navigationBars.buttons.element(boundBy: 0).tap()

        app.buttons["agents.settings"].waitToAppear().tap()
        app.navigationBars["Settings"].waitToAppear()
        XCTAssertEqual(audit(app), "zxx: 0", "Settings")
    }

    /// Known today: a markdown block holding code is set in "zxx" whole
    /// (#1176), so its prose speaks as no language too. Moving markdown to a
    /// text view that refuses hyphens only in code fixes it; this expected
    /// failure then fails, and goes. The backend's thread has two such lines.
    func testMarkdownWithCodeSpeaksInTheUsersLanguage() {
        let app = XCUIApplication.fixtures(extra: ["-speechAudit"])
        app.launch()
        app.tab("Agents")
        app.reveal(app.buttons["peer.backend"]).tap()
        app.viewSwitch("Simplified").waitToAppear()
        let report = audit(app)
        XCTAssertTrue(report.contains("session_bindings"), "The audit sees the thread's code lines: \(report)")
        XCTExpectFailure("#1176 sets zxx on a whole markdown block that holds code (#1180)")
        XCTAssertEqual(report, "zxx: 0", "Agent thread")
    }

    /// An agent's row is one button, read whole; tapping its name opens the
    /// agent, and a long press on it selects nothing.
    func testAnAgentRowIsOneButtonReadWhole() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        let row = app.buttons["peer.backend"]
        app.reveal(row)
        XCTAssertTrue(
            row.label.hasPrefix("Backend, Migrating the session store to SQLite, Needs you · studio · Claude Code"), row.label)
        XCTAssertEqual(app.buttons.matching(identifier: "peer.backend").count, 1, "One button per row")
        row.press(forDuration: 1)
        XCTAssertFalse(app.descendants(matching: .any)["Copy"].waitForExistence(timeout: 1), "A long press selects nothing")
        if app.buttons["peer.backend"].isHittable { app.buttons["peer.backend"].tap() }
        app.viewSwitch("Simplified").waitToAppear()
    }

    /// About's folder can be selected and copied, as it could before.
    func testAboutsFolderCanBeCopied() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.reveal(app.buttons["peer.backend"]).tap()
        app.buttons["agent.info"].waitToAppear().tap()
        let folder = app.reveal(app.staticTexts.matching(NSPredicate(format: "label CONTAINS '~/src/repowire'")).firstMatch)
        folder.coordinate(withNormalizedOffset: CGVector(dx: 0.85, dy: 0.5)).press(forDuration: 1)
        let offered = app.descendants(matching: .any)["Copy"].waitForExistence(timeout: 3)
        XCTAssertTrue(offered, "The folder offers Copy: \(app.debugDescription)")
    }
}
