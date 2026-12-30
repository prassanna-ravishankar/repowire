import XCTest

extension XCUIApplication {
    /// The app on `FixtureMesh`: deterministic data, no network.
    static func fixtures(onboarding: Bool = false, appearance: String = "light", textSize: String? = nil, extra: [String] = [])
        -> XCUIApplication
    {
        let app = XCUIApplication()
        // Every test's app notes the touches it gets; a failure prints them (#1384).
        app.launchArguments = ["-fixtures", "-traceTouches", "-appearance", appearance, "-stillMotion"] + extra
        TraceOnFailure.install()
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
        reveal(buttons["switcher.\(name)"], in: list("switcher")).tap()
        let picked = NSPredicate(format: "label CONTAINS[c] %@", name)
        let switched = UIWait.until(5, "Chat to switch to \(name)") { picked.evaluate(with: self.buttons["chat.switcher"]) }
        XCTAssertTrue(switched.held, "Chat did not switch to \(name) (\(switched))")
    }

    /// Cues the fixtures with a tap on the debug probe (launch with
    /// `-speechAudit`): `-trickle`'s notes start now, not on a clock (#1352).
    func cueFixtures() {
        element("debug.speechAudit").tap()
    }

    /// What the app noted of the taps it handled and the touches it got, each
    /// with the seconds since the first: a test that waits on a tap's effect
    /// prints it when the effect does not come (#1344, #1384), and any failure
    /// prints it too (`TraceOnFailure`).
    var trace: String {
        element("debug.trace").label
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

    /// Closes the sheet in front with its close button.
    func closeSheet() {
        let close = buttons["Close"].exists ? buttons["Close"] : buttons["close"]
        close.firstMatch.tap()
        element("tool.sheet").waitToDisappear()
    }

    /// A screen's scrolling list, by its identifier: "agents", "thread",
    /// "work" (an agent's Expanded view), "about", "settings", "switcher",
    /// "onboarding", "toolCall".
    func list(_ name: String) -> XCUIElement {
        descendants(matching: .any)["list.\(name)"].firstMatch
    }

    /// The stretch of `list` you can see and drag in, top to bottom: the
    /// list's frame less what lies over its middle from outside it (the bars,
    /// a pinned approval, the composer), all from one snapshot, as the longest
    /// stretch left. Containers that span the whole list, and empty layout
    /// nodes, are not chrome. The screen's top and bottom edge strips are
    /// never in it: the system's own gestures start there, and a drag from
    /// the home indicator's strip once closed a sheet it meant to scroll (#1373).
    /// Nil when that stretch is too short to drag in.
    func band(of list: XCUIElement) -> ClosedRange<CGFloat>? {
        guard let root = try? snapshot(), let listNode = try? list.snapshot() else { return nil }
        let area = listNode.frame.intersection(frame.insetBy(dx: 0, dy: 44))
        var covers: [ClosedRange<CGFloat>] = []
        func walk(_ node: XCUIElementSnapshot) {
            if node.identifier == listNode.identifier, node.frame == listNode.frame, node.elementType == listNode.elementType {
                return
            }
            let box = node.frame
            // Nothing to read and nothing inside: layout, not something drawn.
            if node.identifier.isEmpty, node.label.isEmpty, node.children.isEmpty { return }
            if box.contains(area) {
                node.children.forEach(walk)
            } else if box.intersects(area), box.minX <= area.midX, box.maxX >= area.midX {
                covers.append(box.minY...box.maxY)
            } else {
                node.children.forEach(walk)
            }
        }
        walk(root)
        var open = [area.minY...area.maxY]
        for cover in covers {
            open = open.flatMap { piece -> [ClosedRange<CGFloat>] in
                guard cover.overlaps(piece) else { return [piece] }
                return [
                    piece.lowerBound...max(piece.lowerBound, cover.lowerBound), min(piece.upperBound, cover.upperBound)...piece.upperBound,
                ]
                .filter { $0.upperBound > $0.lowerBound }
            }
        }
        guard let longest = open.max(by: { $0.upperBound - $0.lowerBound < $1.upperBound - $1.lowerBound }),
            longest.upperBound - longest.lowerBound >= 80
        else { return nil }
        return longest
    }

    /// Scrolls `list` until the element's middle sits in the stretch of it
    /// you can see (`band(of:)`), so a tap lands on it: a row under a bar or a pinned
    /// card can read hittable while the chrome takes the tap. Each drag starts
    /// and ends inside that stretch: a drag that began on chrome once moved
    /// nothing or landed as a tap (#1244). A drag moves the element toward
    /// the stretch's middle, at most most of the stretch, and holds at its
    /// end so the list doesn't coast. Rows not in the tree yet are below.
    @discardableResult
    func reveal(
        _ element: XCUIElement, in list: XCUIElement, swipes: Int = 16, file: StaticString = #filePath, line: UInt = #line
    ) -> XCUIElement {
        guard let band = band(of: list.waitToAppear(file: file, line: line)) else {
            XCTFail("\(list) has no stretch clear of chrome to drag in", file: file, line: line)
            return element
        }
        let height = band.upperBound - band.lowerBound
        let middle = (band.lowerBound + band.upperBound) / 2
        let margin = min(16, height / 8)
        let x = list.frame.midX
        func clear() -> Bool {
            let box = element.frame
            // A tap lands on the element's middle, so that is what must be
            // clear, a little inside the stretch. A row taller than the
            // stretch is in view when it fills the stretch's middle.
            return box.height > height
                ? box.minY <= middle && box.maxY >= middle
                : box.midY >= band.lowerBound + 8 && box.midY <= band.upperBound - 8
        }
        // A drag that ends while the list coasts measures a frame still on
        // the move, and the next drag overshoots back: wait until the row is
        // still. Each look is one snapshot of the list, not a fresh query of
        // the whole app, and a look that stalls past the budget says so
        // rather than that the row kept moving (#1380). Rows coast together,
        // so the first row with the element's identifier stands for it.
        var id = ""
        func settle() {
            guard element.exists else { return }
            if id.isEmpty { id = element.identifier }
            guard !id.isEmpty else {
                element.waitToRest(file: file, line: line)
                return
            }
            // Null when the snapshot misses the row: it agrees with a row
            // that has gone, which the next drag's look then finds missing.
            let rest = UIWait.steady(3, "\(element) to come to rest in \(list)") { list.frames(of: [id])[id]?.first ?? .null }
            if rest.outcome.stalled {
                XCTFail("\(element) could not be watched in \(list): \(rest.outcome)", file: file, line: line)
            } else if !rest.outcome.held {
                XCTFail(
                    "\(element) did not come to rest in \(list): \(rest.previous.map { "\($0)" } ?? "none") then "
                        + "\(rest.last.map { "\($0)" } ?? "none")", file: file, line: line)
            }
        }
        var left = swipes
        // A drag that closes the list's sheet, or leaves its screen, says so
        // at once: the drags after it would move whatever lay beneath.
        func listStays() -> Bool {
            if list.exists { return true }
            XCTFail("\(list) went away after drag \(swipes - left) of \(swipes)", file: file, line: line)
            return false
        }
        // After each drag a short look, not a wait: if the row isn't there
        // yet, the next drag is the remedy, so the look isn't scaled.
        while left > 0, !(element.waitForExistence(timeout: 1) && element.isHittable && clear()) {  // unscaled: a look, not a wait
            let reach = height - 2 * margin
            let move = element.exists ? max(-reach, min(reach, middle - element.frame.midY)) : -reach * 0.6
            let from = move > 0 ? band.lowerBound + margin : band.upperBound - margin
            let start = coordinate(withNormalizedOffset: .zero).withOffset(CGVector(dx: x, dy: from))
            // Slow, so the list moves as far as the finger and doesn't fling.
            start.press(
                forDuration: 0.05, thenDragTo: start.withOffset(CGVector(dx: 0, dy: move)), withVelocity: .slow,
                thenHoldForDuration: 0.1)
            settle()
            left -= 1
            guard listStays() else { return element }
        }
        // A tap while the list still coasts only stops it.
        settle()
        if swipes > 0 {
            guard element.exists else {
                XCTFail("\(element) not found in \(list) after \(swipes) drags", file: file, line: line)
                return element
            }
            XCTAssertTrue(clear(), "\(element) \(element.frame) is not in \(list)'s clear stretch \(band)", file: file, line: line)
        }
        return element
    }
}

extension XCUIElement {
    /// Frames by identifier, from one snapshot of this element: the app, or
    /// a list, whose snapshot is the smaller query.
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

    @discardableResult
    func waitToAppear(_ timeout: TimeInterval = 5, file: StaticString = #filePath, line: UInt = #line) -> XCUIElement {
        XCTAssertTrue(appears(within: timeout), "\(self) did not appear within \(UIWait.budget(timeout)) s", file: file, line: line)
        return self
    }

    /// Waits until this element's frame holds still between two looks, and
    /// fails loudly with the last two frames if it keeps moving.
    @discardableResult
    func waitToRest(_ timeout: TimeInterval = 3, file: StaticString = #filePath, line: UInt = #line) -> XCUIElement {
        let rest = UIWait.steady(timeout, "\(self) to come to rest") { frame }
        if rest.outcome.stalled {
            XCTFail("\(self) could not be watched: \(rest.outcome)", file: file, line: line)
        } else if !rest.outcome.held {
            XCTFail(
                "\(self) did not come to rest: \(rest.previous.map { "\($0)" } ?? "none") then \(rest.last.map { "\($0)" } ?? "none")",
                file: file, line: line)
        }
        return self
    }

    /// Waits until the rows inside this list hold still between two looks a
    /// poll apart, each look one snapshot: after a swipe the list coasts, and
    /// its own frame never moves while it does. A look that cannot read the
    /// list, or finds nothing under it, fails the wait: an empty look agrees
    /// with the next one and would read as still.
    @discardableResult
    func waitForRowsToRest(_ timeout: TimeInterval = 3, file: StaticString = #filePath, line: UInt = #line) -> XCUIElement {
        var unreadable: String?
        let rest = UIWait.steady(timeout, "\(self)'s rows to come to rest") { () -> [CGRect] in
            do {
                let frames = try rowFrames()
                if frames.isEmpty { unreadable = "\(self) has nothing under it to watch" }
                return frames
            } catch {
                unreadable = "\(self) could not be read: \(error)"
                return []
            }
        }
        if let unreadable {
            XCTFail(unreadable, file: file, line: line)
        } else if rest.outcome.stalled {
            XCTFail("\(self)'s rows could not be watched: \(rest.outcome)", file: file, line: line)
        } else if !rest.outcome.held {
            XCTFail("\(self)'s \(rest.last?.count ?? 0) frames did not come to rest", file: file, line: line)
        }
        return self
    }

    /// The frames waitForRowsToRest compares, from one snapshot: everything
    /// under the list, not only its own children. The thread's children are
    /// one content container and its edges, which miss a row that moves
    /// inside it (#1376).
    func rowFrames() throws -> [CGRect] {
        var frames: [CGRect] = []
        var stack = try snapshot().children
        while let node = stack.popLast() {
            frames.append(node.frame)
            stack += node.children
        }
        return frames
    }

    func waitToDisappear(_ timeout: TimeInterval = 5, file: StaticString = #filePath, line: UInt = #line) {
        let gone = XCTNSPredicateExpectation(predicate: NSPredicate(format: "exists == false"), object: self)
        let result = UIWait.wait(for: [gone], timeout, "\(self) to disappear")
        XCTAssertEqual(result, .completed, "\(self) did not disappear within \(UIWait.budget(timeout)) s", file: file, line: line)
    }
}

/// Prints the app's trace beside every failure in a test whose app is up, so
/// a lost tap in any test says whether its touch reached the app (#1384).
/// Registered once, by the first `fixtures()`.
final class TraceOnFailure: NSObject, XCTestObservation {
    @MainActor private static var installed = false
    /// Reading the trace can itself fail; that failure prints nothing.
    @MainActor private static var printing = false

    @MainActor static func install() {
        guard !installed else { return }
        installed = true
        XCTestObservationCenter.shared.addTestObserver(TraceOnFailure())
    }

    func testCase(_ testCase: XCTestCase, didRecord issue: XCTIssue) {
        MainActor.assumeIsolated { Self.printTrace() }
    }

    @MainActor private static func printTrace() {
        guard !printing else { return }
        printing = true
        defer { printing = false }
        let app = XCUIApplication()
        guard app.state == .runningForeground else { return }
        let trace = app.descendants(matching: .any)["debug.trace"]
        guard trace.exists else { return }
        print("Trace at the failure: \(trace.label)")
    }
}
