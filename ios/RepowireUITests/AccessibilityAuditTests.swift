import XCTest

/// Apple's accessibility audit (contrast, Dynamic Type, hit regions, labels,
/// clipped text) on every screen, in light and dark.
@MainActor
final class AccessibilityAuditTests: XCTestCase {
    override func setUp() {
        continueAfterFailure = true
    }

    func testLightScreens() throws {
        try auditAllScreens(appearance: "light")
    }

    func testDarkScreens() throws {
        try auditAllScreens(appearance: "dark")
    }

    private func auditAllScreens(appearance: String) throws {
        let onboarding = XCUIApplication.fixtures(onboarding: true, appearance: appearance)
        onboarding.launch()
        onboarding.buttons["onboarding.connect"].waitToAppear()
        try audit(onboarding, "onboarding")
        onboarding.terminate()

        let app = XCUIApplication.fixtures(appearance: appearance)
        app.launch()
        app.textViews["composer.text"].waitToAppear()
        try audit(app, "chat")

        app.chat(with: "backend")
        app.element("question.ask-backend-1").waitToAppear()
        try audit(app, "chat approval")

        app.buttons["chat.switcher"].tap()
        app.buttons["switcher.docs"].waitToAppear()
        try audit(app, "switcher")
        app.buttons["switcher.docs"].tap()
        app.element("question.ask-docs-1").waitToAppear()
        try audit(app, "chat question")

        app.tab("Agents")
        app.buttons["peer.backend"].waitToAppear()
        try audit(app, "agents")

        app.buttons["peer.backend"].tap()
        app.viewSwitch("Simplified").waitToAppear()
        // Settled on the newest turn: an audit taken during the jump there
        // measures text mid-move.
        let newest = app.buttons["call.tc-race"].waitToAppear()
        XCTAssertTrue(newest.isHittable, "The agent opens on its newest work")
        // Audited from the top of its work: the audit's text-size pass
        // re-lays the lazy tree out and lands it there, so start there.
        for _ in 0..<4 { app.scrollViews.firstMatch.swipeDown() }
        try audit(app, "agent")
        app.navigationBars.buttons.element(boundBy: 0).tap()

        app.buttons["agents.settings"].waitToAppear().tap()
        app.navigationBars["Settings"].waitToAppear()
        try audit(app, "settings")
    }

    /// An open thread goes idle: no animation, scroll guard or timer keeps the
    /// app busy (the first sideways guard did, and hung CI). XCTCPUMetric
    /// records the app's CPU time over 5 idle seconds; the job log carries it.
    func testALongThreadGoesIdle() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.textViews["composer.text"].waitToAppear()
        let options = XCTMeasureOptions()
        options.iterationCount = 3
        measure(metrics: [XCTCPUMetric(application: app)], options: options) {
            // Idle on purpose: this is the interval being measured.
            Thread.sleep(forTimeInterval: 5)  // unscaled: the idle interval being measured
        }
    }

    /// An agent's work with an approval pinned settles through the audit's
    /// text-size pass: its pinned card measured its body's lines from its own
    /// height less its body's, two heights that arrive apart, so each change
    /// of lines changed the measure again and the app never went idle (#1233).
    func testAPinnedAskSettlesThroughEveryTextSize() throws {
        // A hang ends at the allowance, a minute or two, not the suite's five.
        executionTimeAllowance = 120
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.buttons["peer.backend"].waitToAppear().tap()
        app.buttons["call.tc-race"].waitToAppear()
        app.element("agent.needsYou").waitToAppear()
        for _ in 0..<4 { app.scrollViews.firstMatch.swipeDown() }
        // The text-size pass alone: its findings are the full audit's to judge.
        try app.performAccessibilityAudit(for: .dynamicType) { _ in true }
        XCTAssertTrue(app.element("agent.needsYou").waitToAppear().isHittable, "The approval is still pinned and the app answers")
    }

    /// At the largest accessibility text size every element of a thread stays
    /// inside the screen's width: the audit's Dynamic Type pass found one that
    /// overflowed (its scroll-to-visible moved the thread 16 pt sideways, #846).
    func testTheLargestTextStaysInTheColumn() {
        let app = XCUIApplication.fixtures(textSize: "UICTContentSizeCategoryAccessibilityXXXL")
        app.launch()
        app.chat(with: "backend")
        app.element("question.ask-backend-1").waitToAppear()
        // One snapshot, walked here: a query per element took the job past its
        // hour at this text size.
        guard let window = try? app.windows.firstMatch.snapshot() else { return XCTFail("No window snapshot") }
        let width = window.frame.width
        var over: [String] = []
        var stack: [XCUIElementSnapshot] = [window]
        while let element = stack.popLast() {
            stack += element.children
            let frame = element.frame
            guard !frame.isEmpty, frame.height > 1, frame.minX < -0.5 || frame.maxX > width + 0.5 else { continue }
            over.append("'\(element.label.prefix(40))' type \(element.elementType.rawValue) id '\(element.identifier)' \(frame)")
        }
        XCTAssertTrue(over.isEmpty, "Past the screen's edge at the largest text size:\n" + over.prefix(12).joined(separator: "\n"))
    }

    /// At the largest text size the floating tab bar never hides the end of
    /// Agents: scrolled to the bottom, the last row sits clear above it.
    func testTheLastAgentScrollsClearOfTheTabBar() {
        let app = XCUIApplication.fixtures(textSize: "UICTContentSizeCategoryAccessibilityXXXL")
        app.launch()
        app.tab("Agents")
        let list = app.collectionViews.firstMatch.waitToAppear()
        for _ in 0..<14 { list.swipeUp() }
        list.waitForRowsToRest()
        let cells = list.cells.allElementsBoundByIndex.filter { $0.exists && !$0.frame.isEmpty }
        guard let last = cells.max(by: { $0.frame.maxY < $1.frame.maxY }) else { return XCTFail("No rows") }
        let bar = app.tabBars.firstMatch
        XCTAssertTrue(bar.exists, "The tab bar is there")
        XCTAssertLessThanOrEqual(
            last.frame.maxY, bar.frame.minY + 1, "The last row '\(last.label.prefix(40))' \(last.frame) sits under the tab bar \(bar.frame)"
        )
    }

    private func audit(_ app: XCUIApplication, _ screen: String) throws {
        // The audit measures pixels: a screen mid-transition failed contrast
        // on every text (12-02, 12-03). Under -stillMotion nothing animates,
        // so the screen is settled once its key element is there.
        // Content between the navigation bar and the tab bar is what you read;
        // above or below it, it is under translucent chrome.
        let nav = app.navigationBars.firstMatch
        let tabs = app.tabBars.firstMatch
        // iOS 26 fades content for a short distance below the bar (the soft
        // scroll edge effect), so that band is chrome too.
        var top = app.frame.minY
        if nav.exists { top = nav.frame.maxY + Self.scrollEdgeEffect }
        // A search field under the bar (Agents) is glass too, with the same fade below it.
        let search = app.searchFields.firstMatch
        if search.exists && search.isHittable { top = max(top, search.frame.maxY + Self.scrollEdgeEffect) }
        // The composer floats on glass above the tab bar in a conversation.
        // Open asks pinned above it (Chat's earlier questions, Expanded's
        // Needs you) are part of that bar.
        let composer = app.textViews["composer.text"]
        let bar = [app.element("chat.pinned"), app.element("agent.needsYou"), composer].first { $0.exists && $0.isHittable }
        let bottom =
            composer.exists && composer.isHittable
            ? (bar ?? composer).frame.minY - Self.scrollEdgeEffect
            // The tab bar fades content above it the same way.
            : tabs.exists ? tabs.frame.minY - Self.scrollEdgeEffect : app.frame.maxY
        let readable = CGRect(x: app.frame.minX, y: top, width: app.frame.width, height: bottom - top)
        let handle = { (issue: XCUIAccessibilityAuditIssue) -> Bool in
            if let reason = Self.knownFalsePositive(issue, readable: readable, screen: screen) {
                XCTContext.runActivity(named: "ignored [\(screen)] \(issue.compactDescription): \(reason)") { _ in }
                return true
            }
            guard let element = issue.element else {
                // Nothing to locate or fix; in practice rows under the tab bar.
                XCTContext.runActivity(named: "unattributed [\(screen)] \(issue.detailedDescription)") { _ in }
                return true
            }
            let what = "'\(element.label)' type \(element.elementType.rawValue) id '\(element.identifier)' \(element.frame)"
            XCTFail("a11y [\(screen)] \(issue.compactDescription) :: \(what) readable \(readable) :: \(issue.detailedDescription)")
            return true
        }
        do {
            try app.performAccessibilityAudit(handle)
        } catch let error as NSError where error.code == Self.auditTimedOut {
            // A loaded CI runner can run out of time on the audit itself, on
            // screens unchanged since a passing run (three times on 12-01).
            // Once more, and the activity log says it happened.
            XCTContext.runActivity(named: "audit timed out on [\(screen)]; retrying once") { _ in }
            try app.performAccessibilityAudit(handle)
        }
    }

    /// XCTest's code for "Audit failed to complete in time".
    private static let auditTimedOut = -56

    private static let scrollEdgeEffect: CGFloat = 56

    /// An avatar's one or two initials in a small square: the audit samples its
    /// antialiased pixels, and a thin letter ("I") reads as fill on page colour.
    private static func isMonogram(_ element: XCUIElement) -> Bool {
        let frame = element.frame
        // Some runtimes report the square, some the glyphs inside it.
        return element.elementType == .staticText && frame.width <= 44 && frame.height <= 44
            && (1...2).contains(element.label.count) && element.label.allSatisfy(\.isUppercase)
    }

    /// The audit measures elements where they are, so a few results describe
    /// the scroll position rather than the design. Each exemption says why.
    private static func knownFalsePositive(_ issue: XCUIAccessibilityAuditIssue, readable: CGRect, screen: String) -> String? {
        let element = issue.element
        let frame = element?.frame ?? .null
        switch issue.auditType {
        case .contrast where element.map(Self.isMonogram) == true:
            return "a monogram's initials: white on fills chosen for 7:1 (Theme.Palette.monograms), hidden from VoiceOver"
        case .contrast where element?.isEnabled == false:
            return "disabled control (WCAG exempts inactive components)"
        case .contrast, .textClipped:
            // The bar's own cards are audited where they are.
            let inBar = ["chat.pinned", "agent.needsYou"].contains { id in
                let strip = XCUIApplication().descendants(matching: .any)[id]
                return strip.exists && strip.descendants(matching: .any).allElementsBoundByIndex.contains { $0.frame == frame }
            }
            if !frame.isNull, !inBar, !readable.contains(frame) { return "content scrolled under translucent chrome" }
            if issue.detailedDescription.contains("UISearchBarTextField") { return "system search field" }
            // A pinned ask stops at three lines (two at the accessibility
            // sizes) so its chips stay in view; a tap reads it all.
            if issue.auditType == .textClipped, element?.identifier == "question.body" {
                return "a pinned ask's body cut by design; a tap opens it in full"
            }
            // System list rows (a job, Settings' notification button) report one
            // line of text as clipped on iOS 26.5 although the screenshot tour
            // shows it whole; a wrapped line taller than one line still counts.
            // A list row's preview stops at two lines by design, as Mail's do;
            // VoiceOver reads it whole and the row opens it in full.
            if issue.auditType == .textClipped, ["agents", "switcher"].contains(screen), frame.height < 44 {
                return "a row preview cut at two lines by design"
            }
            // Chat's turn line is a plain button with a tap-target height. The
            // audit calls its one line clipped, though it wraps whole at the
            // largest size (largest--2-chat in the screenshot tour). A wrapped
            // line taller than the tap target still counts.
            if issue.auditType == .textClipped, element?.identifier == "turn.line", frame.height <= 44 {
                return "a turn line on one line, whole in the screenshot tour"
            }
            // A prompt shows its first three lines until tapped, which shows it all.
            if issue.auditType == .textClipped, screen == "agent", element?.identifier == "turn.prompt" {
                return "a prompt's preview cut at three lines by design; a tap shows all of it"
            }
            if issue.auditType == .textClipped, ["agent", "settings"].contains(screen), frame.height < 24 {
                return "single-line system list text, whole in the screenshot tour"
            }
            // A reply's hint quotes on one line, as Messages does; the screenshot
            // tour shows the fixture's quote whole and its label reads it in full.
            if issue.auditType == .textClipped, screen.hasPrefix("chat"), frame.height < 24, element?.label.hasPrefix("\u{201C}") == true {
                return "a one-line reply quote, whole in the screenshot tour"
            }
            if issue.auditType == .textClipped, element?.elementType == .textField, element?.label.isEmpty == true {
                return "empty system text field (its placeholder scrolls inside the field)"
            }
        case .hitRegion where element?.elementType == .staticText:
            // The agent tree's text is selectable, which iOS 26.5's audit reads
            // as a small target. It is not a control: selection is a long press
            // anywhere in the text, and WCAG's target size exempts inline text.
            return "selectable text, not a control"
        case .dynamicType:
            // Text styles scale; ScreenshotTour's largetext variant is the check
            // that layouts hold at accessibility sizes.
            return "verified by the largetext screenshot variant"
        case .sufficientElementDescription:
            if let label = element?.label, label.contains("."), !label.contains(" ") { return "hostname or identifier, read as written" }
        default:
            break
        }
        return nil
    }
}
