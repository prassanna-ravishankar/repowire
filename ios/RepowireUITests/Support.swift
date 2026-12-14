import XCTest

extension XCUIApplication {
    /// The app on `FixtureMesh`: deterministic data, no network.
    static func fixtures(onboarding: Bool = false, appearance: String = "light", textSize: String? = nil, extra: [String] = [])
        -> XCUIApplication
    {
        let app = XCUIApplication()
        app.launchArguments = ["-fixtures", "-appearance", appearance, "-stillMotion"] + extra
        if onboarding { app.launchArguments.append("-onboarding") }
        if let textSize { app.launchArguments += ["-UIPreferredContentSizeCategoryName", textSize] }
        return app
    }

    func element(_ identifier: String) -> XCUIElement {
        descendants(matching: .any)[identifier]
    }

    /// Chat with an agent, picked in the title's switcher by name.
    func chat(with name: String) {
        buttons["chat.switcher"].waitToAppear().tap()
        reveal(buttons["switcher.\(name)"]).tap()
        let picked = NSPredicate(format: "label CONTAINS[c] %@", name)
        let switched = UIWait.until(5, "Chat to switch to \(name)") { picked.evaluate(with: self.buttons["chat.switcher"]) }
        XCTAssertTrue(switched.held, "Chat did not switch to \(name) (\(switched))")
    }

    /// Cues the fixtures with a tap on the debug probe (launch with
    /// `-speechAudit`): `-trickle`'s notes start now, not on a clock (#1352).
    func cueFixtures() {
        element("debug.speechAudit").tap()
    }

    /// Taps a tab and waits for its screen. Every tab is always there: the bar
    /// never minimizes (#1180). The wait is on what the screen shows, not the
    /// tab button's isSelected: on a slow runner that lagged the switch (#1074).
    func tab(_ name: String) {
        tabBars.buttons[name].waitToAppear().tap()
        let screen: XCUIElement
        switch name {
        case "Agents": screen = navigationBars["Agents"]
        case "Chat": screen = buttons["chat.switcher"]
        default: return XCTFail("No screen known for the \(name) tab")
        }
        // Hittable, not just there: a tab's screen can stay in the tree behind another.
        let shown = UIWait.until(20, "the \(name) tab's screen") { screen.exists && screen.isHittable }
        XCTAssertTrue(shown.held, "\(name) did not show its screen after its tab's tap (\(shown))")
    }

    /// Opens an agent from the Agents tab by its name in the search, which
    /// opens every circle and lists the agent first. Scrolling to its row
    /// once folded a circle on iOS 27.2: a drag landed on the circle's
    /// header as a tap, and the row was gone from every later scroll (#1244).
    /// Tests about the list itself (its rows, circles, layout) scroll with
    /// `reveal` instead, so the list is still checked as it is.
    func openAgent(_ name: String) {
        let search = searchFields.firstMatch
        if !search.exists {
            // Upright, the field waits under the bar until the list is pulled
            // a little. The pull starts just under the bar, above every row,
            // and holds before it moves, so it reads as a drag, not a tap.
            let start = coordinate(withNormalizedOffset: .zero)
                .withOffset(CGVector(dx: frame.midX, dy: navigationBars.firstMatch.frame.maxY + 8))
            start.press(forDuration: 0.3, thenDragTo: start.withOffset(CGVector(dx: 0, dy: 80)))
        }
        search.waitToAppear().tap()
        let clear = search.buttons["Clear text"]
        if clear.exists { clear.tap() }
        // Return puts the keyboard away, so it covers no row.
        search.typeText(name + "\n")
        buttons["peer.\(name)"].waitToAppear().tap()
    }

    /// Back on Agents after `openAgent`, its search is still open and the
    /// bar shows only its close button: this taps it, so the bar's buttons
    /// return. iOS 26 labels it Close; earlier systems said Cancel.
    func closeAgentSearch() {
        navigationBars["Agents"].buttons.matching(NSPredicate(format: "label IN {'Close', 'Cancel'}")).firstMatch
            .waitToAppear().tap()
    }

    /// Some text of the thread is on screen, between the navigation bar and
    /// the composer: the thread has not scrolled away from its rows.
    func assertRowsShown(above field: XCUIElement, _ moment: String, file: StaticString = #filePath, line: UInt = #line) {
        let top = navigationBars.firstMatch.frame.maxY
        let room = CGRect(x: 0, y: top, width: frame.width, height: field.frame.minY - top)
        // A row may be taller than the room (the largest text): a real slice
        // of it in view counts. The composer's own text does not.
        let shown = staticTexts.allElementsBoundByIndex.contains { text in
            let slice = text.frame.intersection(room)
            return !slice.isNull && slice.height >= 20 && slice.width >= 20 && !field.frame.contains(text.frame)
                && text.frame.minX >= 0 && text.frame.maxX <= frame.width
        }
        XCTAssertTrue(shown, "The thread showed no rows \(moment)", file: file, line: line)
    }

    /// The thread comes to rest at its end: the newest row ends just above
    /// the composer, with no blank band between them. `slack` is the room
    /// the screen's own padding leaves there (an agent's tree pads more).
    /// The end of the orchestrator's thread: its newest turn's done card,
    /// which ends with the PR chip.
    func threadEnd() -> XCUIElement {
        descendants(matching: .any)["turn.pr"].waitToAppear()
    }

    func assertRestsAtEnd(
        _ newest: XCUIElement, above field: XCUIElement, _ moment: String, slack: CGFloat = 30, file: StaticString = #filePath,
        line: UInt = #line
    ) {
        // One snapshot per poll: a query per frame was a round trip each,
        // and on a slow runner a poll took seconds (#1249).
        struct End { var bottom: CGFloat, top: CGFloat, controls: [String] }
        let measure = { () -> End in
            let found = self.frames(of: ["turn.line", "turn.result", "turn.pr", "composer.send", "composer.attach"])
            let row = newest.frame
            let controls = (found["composer.send"] ?? []) + (found["composer.attach"] ?? [])
            let top = Self.composerTop(field.frame, controls: controls)
            // The newest row ends at its turn line, or its done card, when its
            // turn has them.
            let lines = ["turn.line", "turn.result", "turn.pr"].flatMap { found[$0] ?? [] }
            let bottom = lines.filter { $0.minY >= row.minY && $0.maxY <= top + 1 }.map(\.maxY).reduce(row.maxY, max)
            return End(bottom: bottom, top: top, controls: controls.map { "\($0)" })
        }
        var last = End(bottom: 0, top: 0, controls: [])
        let waited = UIWait.until(5, "the end \(moment)") {
            last = measure()
            let gap = last.top - last.bottom
            return gap >= 0 && gap <= slack
        }
        // The composer's top is the field's or a control's beside it: name them,
        // so a failure says which one it measured (#1249).
        XCTAssertTrue(
            waited.held,
            "Not at its end \(moment) (\(waited)): newest \(newest.frame) ending at \(last.bottom), composer top \(last.top), "
                + "field \(field.frame), controls \(last.controls)",
            file: file, line: line)
    }

    /// Frames by identifier, from one snapshot of the app.
    func frames(of identifiers: Set<String>) -> [String: [CGRect]] {
        guard let root = try? snapshot() else { return [:] }
        var found: [String: [CGRect]] = [:]
        var stack = [root]
        while let node = stack.popLast() {
            if identifiers.contains(node.identifier) { found[node.identifier, default: []].append(node.frame) }
            stack.append(contentsOf: node.children)
        }
        return found
    }

    /// The top of the composer's row: its field, or a round control taller
    /// than the field (Send and Attach grow with the text, #936).
    func composerTop(_ field: XCUIElement) -> CGFloat {
        let found = frames(of: ["composer.send", "composer.attach"])
        return Self.composerTop(field.frame, controls: (found["composer.send"] ?? []) + (found["composer.attach"] ?? []))
    }

    /// The same from frames: controls beside the field's row count (the
    /// other tab's composer stays alive off screen).
    static func composerTop(_ row: CGRect, controls: [CGRect]) -> CGFloat {
        controls.filter { abs($0.maxY - row.maxY) < 60 && $0.minY < row.maxY }.map(\.minY).reduce(row.minY, min)
    }

    /// The composer on screen: Chat and an agent's Expanded view each have
    /// one, and the other tab stays alive off screen.
    func visibleComposer(file: StaticString = #filePath, line: UInt = #line) -> XCUIElement {
        UIWait.until(5, "a composer on screen") {
            self.textViews.matching(identifier: "composer.text").allElementsBoundByIndex.contains { $0.isHittable }
        }
        let field = textViews.matching(identifier: "composer.text").allElementsBoundByIndex.first { $0.isHittable }
        XCTAssertNotNil(field, "A composer on screen", file: file, line: line)
        return field ?? textViews["composer.text"]
    }

    /// A side of an agent's Simplified | Expanded switch.
    func viewSwitch(_ side: String) -> XCUIElement {
        segmentedControls["view.switch"].buttons[side]
    }

    /// A message bubble: VoiceOver reads it as "You: <text>", so match the text inside.
    func bubble(_ text: String) -> XCUIElement {
        staticTexts.matching(NSPredicate(format: "label CONTAINS %@", text)).firstMatch
    }

    /// Drags the thread in short steps, up or down, until element sits clear
    /// of the header and of the bars at the bottom (Needs you, the composer),
    /// so a tap lands on it. A swipe overshoots a row that is close.
    @discardableResult
    func scrollDown(to element: XCUIElement, steps: Int = 30) -> XCUIElement {
        let top = navigationBars.firstMatch.frame.maxY + 40
        let bottom = frame.maxY * 0.55
        func clear() -> Bool { element.exists && element.isHittable && element.frame.minY > top && element.frame.maxY < bottom }
        let middle = coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.4))
        for _ in 0..<steps where !clear() {
            // Not found yet, or above: pull the thread down; below: push it up.
            let down = !element.exists || element.frame.minY <= top
            middle.press(forDuration: 0.05, thenDragTo: middle.withOffset(CGVector(dx: 0, dy: down ? 240 : -120)))
        }
        XCTAssertTrue(clear(), "\(element) is not in view: \(element.frame), top \(top), bottom \(bottom)")
        return element
    }

    /// Closes the sheet in front with its close button.
    func closeSheet() {
        let close = buttons["Close"].exists ? buttons["Close"] : buttons["close"]
        close.firstMatch.tap()
        element("tool.sheet").waitToDisappear()
    }

    /// Scrolls the list until the element is on screen and clear of the bottom
    /// chrome (tab bar, composer), where a row reports hittable but the chrome
    /// takes the tap. Rows sit below the fold at large text sizes.
    @discardableResult
    /// `container` is what to swipe, by default the whole app (other tabs stay
    /// alive off screen, so "the first list" may not be this screen's).
    /// It drags in steps of about a third of the screen, without a fling:
    /// a swipe at the largest text can carry a tall row past and out of the list.
    func reveal(_ element: XCUIElement, in container: XCUIElement? = nil, swipes: Int = 12) -> XCUIElement {
        var left = swipes
        let list = container ?? self
        // Clear of the bars at both ends: on a phone on its side a third of
        // the screen is one row, and a drag that overshoots leaves the row
        // under a sheet's header, where a tap lands on the header.
        func low() -> Bool { element.frame.maxY > frame.maxY - 120 }
        func high() -> Bool { element.frame.minY < frame.minY + 100 }
        let from = list.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.7))
        // After each drag a short look, not a wait: if the row isn't there
        // yet, the next drag is the remedy, so the look isn't scaled.
        while !element.waitForExistence(timeout: 1) || !element.isHittable || low() || high(), left > 0 {
            // Up a third to bring a row from below; down a sixth to undo an overshoot.
            let step = element.exists && high() ? frame.height / 6 : -frame.height / 3
            from.press(forDuration: 0.05, thenDragTo: from.withOffset(CGVector(dx: 0, dy: step)))
            left -= 1
        }
        // A tap while the list still coasts only stops it: wait until it is still.
        var last = element.frame
        UIWait.until(3, "\(element) to come to rest", poll: 0.3) {
            let now = element.frame
            defer { last = now }
            return now == last
        }
        return element
    }
}

extension XCUIElement {
    @discardableResult
    func waitToAppear(_ timeout: TimeInterval = 5, file: StaticString = #filePath, line: UInt = #line) -> XCUIElement {
        XCTAssertTrue(appears(within: timeout), "\(self) did not appear within \(UIWait.budget(timeout)) s", file: file, line: line)
        return self
    }

    func waitToDisappear(_ timeout: TimeInterval = 5, file: StaticString = #filePath, line: UInt = #line) {
        let gone = XCTNSPredicateExpectation(predicate: NSPredicate(format: "exists == false"), object: self)
        let result = UIWait.wait(for: [gone], timeout, "\(self) to disappear")
        XCTAssertEqual(result, .completed, "\(self) did not disappear within \(UIWait.budget(timeout)) s", file: file, line: line)
    }
}
