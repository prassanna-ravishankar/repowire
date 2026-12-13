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
        XCTAssertEqual(
            XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: picked, object: buttons["chat.switcher"])], timeout: 5), .completed,
            "Chat did not switch to \(name)")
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
        let shown = XCTNSPredicateExpectation(predicate: NSPredicate(format: "exists == true AND hittable == true"), object: screen)
        XCTAssertEqual(XCTWaiter.wait(for: [shown], timeout: 20), .completed, "\(name) did not show its screen after its tab's tap")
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
        // The newest row ends at its turn line, or its done card, when its
        // turn has them.
        let bottom = { () -> CGFloat in
            let row = newest.frame
            let lines = ["turn.line", "turn.result", "turn.pr"].flatMap {
                self.descendants(matching: .any).matching(identifier: $0).allElementsBoundByIndex.map(\.frame)
            }
            return lines.filter { $0.minY >= row.minY && $0.maxY <= self.composerTop(field) + 1 }.map(\.maxY).reduce(row.maxY, max)
        }
        let atEnd = NSPredicate { _, _ in
            let gap = self.composerTop(field) - bottom()
            return gap >= 0 && gap <= slack
        }
        let waited = XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: atEnd, object: nil)], timeout: 5)
        // The composer's top is the field's or a control's beside it: name them,
        // so a failure says which one it measured (#1249).
        let controls = ["composer.send", "composer.attach"].flatMap { id in
            self.buttons.matching(identifier: id).allElementsBoundByIndex.map { "\(id) \($0.frame)" }
        }
        XCTAssertEqual(
            waited, .completed,
            "Not at its end \(moment): newest \(newest.frame) ending at \(bottom()), composer top \(composerTop(field)), "
                + "field \(field.frame), controls \(controls)",
            file: file, line: line)
    }

    /// The top of the composer's row: its field, or a round control taller
    /// than the field (Send and Attach grow with the text, #936).
    func composerTop(_ field: XCUIElement) -> CGFloat {
        let row = field.frame
        let controls = ["composer.send", "composer.attach"].flatMap { id in
            buttons.matching(identifier: id).allElementsBoundByIndex.map(\.frame).filter {
                abs($0.maxY - row.maxY) < 60 && $0.minY < row.maxY
            }
        }
        return controls.map(\.minY).reduce(row.minY, min)
    }

    /// The composer on screen: Chat and an agent's Expanded view each have
    /// one, and the other tab stays alive off screen.
    func visibleComposer(file: StaticString = #filePath, line: UInt = #line) -> XCUIElement {
        let shown = NSPredicate { _, _ in
            self.textViews.matching(identifier: "composer.text").allElementsBoundByIndex.contains { $0.isHittable }
        }
        _ = XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: shown, object: nil)], timeout: 5)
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
        while !element.waitForExistence(timeout: 2) || !element.isHittable || low() || high(), left > 0 {
            // Up a third to bring a row from below; down a sixth to undo an overshoot.
            let step = element.exists && high() ? frame.height / 6 : -frame.height / 3
            from.press(forDuration: 0.05, thenDragTo: from.withOffset(CGVector(dx: 0, dy: step)))
            left -= 1
        }
        // A tap while the list still coasts only stops it: wait until it is still.
        var last = element.frame
        for _ in 0..<10 {
            Thread.sleep(forTimeInterval: 0.3)
            if element.frame == last { break }
            last = element.frame
        }
        return element
    }
}

extension XCUIElement {
    @discardableResult
    func waitToAppear(_ timeout: TimeInterval = 5, file: StaticString = #filePath, line: UInt = #line) -> XCUIElement {
        XCTAssertTrue(waitForExistence(timeout: timeout), "\(self) did not appear", file: file, line: line)
        return self
    }

    func waitToDisappear(_ timeout: TimeInterval = 5, file: StaticString = #filePath, line: UInt = #line) {
        let gone = XCTNSPredicateExpectation(predicate: NSPredicate(format: "exists == false"), object: self)
        XCTAssertEqual(XCTWaiter().wait(for: [gone], timeout: timeout), .completed, "\(self) did not disappear", file: file, line: line)
    }
}
