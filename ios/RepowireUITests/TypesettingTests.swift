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

    /// What the app noted of the taps it handled (SpeechAudit's label).
    private func trace(_ app: XCUIApplication) -> String {
        app.element("debug.speechAudit").label
    }

    /// Names, hosts and paths speak in the user's language on the screens
    /// that show the most of them, at the largest size.
    func testNamesSpeakInTheUsersLanguage() {
        let app = XCUIApplication.fixtures(textSize: Self.largest, extra: ["-speechAudit"])
        app.launch()
        app.tab("Agents")
        app.buttons["peer.orchestrator"].waitToAppear()
        XCTAssertEqual(audit(app), "zxx: 0", "Agents")

        app.openAgent("backend")
        // The thread stays under About's sheet: About must add nothing to it
        // (its own code lines are the markdown test's).
        let info = app.buttons["agent.info"].waitToAppear()
        let thread = audit(app)
        let hittable = info.isHittable
        info.tap()
        // A tap that opened nothing, once on CI (#1344): the trace says
        // whether the app ran About's action and whether its sheet appeared.
        let shown = UIWait.until(5, "About's sheet") { self.trace(app).contains("About shown") }
        XCTAssertTrue(shown.held, "About's sheet did not appear (hittable before the tap: \(hittable)); \(trace(app))")
        app.reveal(app.element("info.machine"), in: app.list("about"))
        XCTAssertEqual(audit(app), thread, "About")
        app.closeSheet()
        app.navigationBars.buttons.element(boundBy: 0).tap()
        app.closeAgentSearch()

        app.buttons["agents.settings"].waitToAppear().tap()
        app.navigationBars["Settings"].waitToAppear()
        XCTAssertEqual(audit(app), "zxx: 0", "Settings")
    }

    /// A markdown block holding code never gains a hyphen and still speaks
    /// in the user's language: it used to be set in "zxx" whole (#1176), so
    /// its prose spoke as no language too. The backend's thread has two such
    /// lines.
    func testMarkdownWithCodeSpeaksInTheUsersLanguage() {
        let app = XCUIApplication.fixtures(extra: ["-speechAudit"])
        app.launch()
        app.tab("Agents")
        app.openAgent("backend")
        app.viewSwitch("Simplified").waitToAppear()
        app.staticTexts.matching(NSPredicate(format: "label CONTAINS 'session_bindings'")).firstMatch.waitToAppear()
        XCTAssertEqual(audit(app), "zxx: 0", "Agent thread")
    }

    /// A message's link next to inline code is still a link VoiceOver can
    /// open (its rotor lists links), and the paragraph can still be selected
    /// and copied.
    func testAMessagesLinkBesideCodeStaysALink() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.openAgent("backend")
        app.viewSwitch("Simplified").waitToAppear()
        let link = app.links["the schema notes"]
        XCTAssertTrue(link.appears(within: 5), "The link is an element of its own")
        let paragraph = app.staticTexts.matching(NSPredicate(format: "label BEGINSWITH 'Starting with the migration'")).firstMatch
        paragraph.press(forDuration: 1)
        XCTAssertTrue(app.descendants(matching: .any)["Copy"].appears(within: 3), "The paragraph offers Copy")
    }

    /// A tool call's command, output and diff are exact: they read in the
    /// user's language, copy as written, and at the default size keep each
    /// line whole, scrolling sideways (they wrap only at accessibility sizes).
    func testAToolCallsCodeIsExact() {
        let app = XCUIApplication.fixtures(extra: ["-speechAudit"])
        app.launch()
        app.tab("Agents")
        app.openAgent("backend")
        app.buttons["call.tc-race"].waitToAppear(10)
        app.reveal(app.buttons["call.tc-edit"], in: app.list("work")).tap()
        app.element("tool.diff").waitToAppear()
        XCTAssertEqual(audit(app), "zxx: 0", "Diff")
        app.closeSheet()
        app.reveal(app.buttons["call.tc-test"], in: app.list("work")).tap()
        let output = app.staticTexts["tool.output"].waitToAppear()
        XCTAssertEqual(audit(app), "zxx: 0", "Command and output")
        XCTAssertGreaterThan(output.frame.width, app.frame.width, "One line per line at this size: \(output.frame)")
        output.press(forDuration: 1)
        XCTAssertTrue(app.descendants(matching: .any)["Copy"].appears(within: 3), "The output offers Copy")
    }

    /// An agent's row is one button, read whole; tapping its name opens the
    /// agent, and a long press on it selects nothing.
    func testAnAgentRowIsOneButtonReadWhole() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        let row = app.buttons["peer.backend"]
        app.reveal(row, in: app.list("agents"))
        XCTAssertTrue(
            row.label.hasPrefix("Backend, Migrating the session store to SQLite, Needs you · studio · Claude Code"), row.label)
        XCTAssertEqual(app.buttons.matching(identifier: "peer.backend").count, 1, "One button per row")
        row.press(forDuration: 1)
        XCTAssertFalse(app.descendants(matching: .any)["Copy"].appears(within: 1), "A long press selects nothing")
        if app.buttons["peer.backend"].isHittable { app.buttons["peer.backend"].tap() }
        app.viewSwitch("Simplified").waitToAppear()
    }

    /// About's folder can be selected and copied, as it could before.
    func testAboutsFolderCanBeCopied() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.openAgent("backend")
        app.buttons["agent.info"].waitToAppear().tap()
        let folder = app.reveal(
            app.staticTexts.matching(NSPredicate(format: "label CONTAINS '~/src/repowire'")).firstMatch, in: app.list("about"))
        folder.coordinate(withNormalizedOffset: CGVector(dx: 0.85, dy: 0.5)).press(forDuration: 1)
        let offered = app.descendants(matching: .any)["Copy"].appears(within: 3)
        XCTAssertTrue(offered, "The folder offers Copy: \(app.debugDescription)")
    }
}
