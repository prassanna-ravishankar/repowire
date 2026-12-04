import XCTest

/// Functional coverage of the human's core jobs, run against FixtureMesh.
@MainActor
final class FlowTests: XCTestCase {
    override func setUp() {
        continueAfterFailure = false
    }

    func testOnboardingRejectsABadKeyThenConnects() {
        let app = XCUIApplication.fixtures(onboarding: true)
        app.launch()

        let connect = app.buttons["onboarding.connect"].waitToAppear()
        XCTAssertFalse(connect.isEnabled, "Connect must wait for a plausible key")

        let key = app.secureTextFields["onboarding.key"]
        key.tap()
        key.typeText("rw_wrong_key")
        XCTAssertTrue(connect.isEnabled)
        connect.tap()
        app.element("onboarding.error").waitToAppear()

        key.tap()
        key.typeText(XCUIKeyboardKey.delete.rawValue.repeated(12) + "rw_test_demo")
        connect.tap()
        app.element("conversation.needPill").waitToAppear()
    }

    func testTheAppOpensOnEveryAgent() {
        let app = XCUIApplication.fixtures()
        app.launch()

        // The conversation with every agent, read Direct, the default (v2 design).
        let talking = app.buttons["conversation.talkingTo"].waitToAppear()
        XCTAssertTrue(talking.label.contains("Every agent"), "Every agent is the default: \(talking.label)")
        XCTAssertTrue(app.segmentedControls["conversation.zoom"].buttons["Direct"].isSelected, "Direct is the default zoom")
        // The picker lists every agent first, then each agent.
        talking.tap()
        app.buttons["picker.all"].waitToAppear()
        app.buttons["picker.docs"].waitToAppear().tap()
        // The agent's current friendly name, as Agents shows it.
        XCTAssertTrue(app.buttons["conversation.talkingTo"].waitToAppear().label.localizedCaseInsensitiveContains("docs"))
        // The pill counts what needs you everywhere and opens the Inbox on it.
        app.buttons["conversation.needPill"].tap()
        app.element("question.ask-backend-1").waitToAppear()
        XCTAssertTrue(app.segmentedControls["inbox.filter"].buttons["Needs you"].isSelected)
    }

    /// The same short-thread policy in the Conversation tab, whose header and
    /// tab bar claim different insets from the pushed agent thread.
    func testAShortConversationKeepsItsQuestionAboveTheKeyboard() {
        let app = XCUIApplication.fixtures(extra: ["-scrollDiagnostics"])
        app.launch()
        app.buttons["conversation.talkingTo"].waitToAppear().tap()
        app.buttons["picker.docs"].waitToAppear().tap()
        let option = app.buttons["question.option.hosted"].waitToAppear()
        let field = app.textViews["composer.text"].waitToAppear()
        field.tap()
        app.keyboards.firstMatch.waitToAppear()
        let geometry = XCTAttachment(string: app.element("scroll.geometry").value as? String ?? "No geometry")
        geometry.name = "Conversation tab after keyboard"
        geometry.lifetime = .keepAlways
        add(geometry)
        option.waitToAppear()
        XCTAssertTrue(option.isHittable)
        XCTAssertGreaterThanOrEqual(option.frame.minY, app.buttons["conversation.talkingTo"].frame.maxY)
        XCTAssertLessThanOrEqual(option.frame.maxY, field.frame.minY)
    }

    func testZoomStepsBetweenDirectChatterAndAll() {
        let app = XCUIApplication.fixtures()
        app.launch()
        let zoom = app.segmentedControls["conversation.zoom"].waitToAppear()
        zoom.buttons["All"].tap()
        // All filters by type; the composer steps aside, as All is for reading.
        app.buttons["Asks"].waitToAppear()
        XCTAssertFalse(app.textViews["composer.text"].exists)
        zoom.buttons["Direct"].tap()
        app.textViews["composer.text"].waitToAppear()
    }

    /// Prass, build 20: the keyboard was hard to put away in the Inbox. A tap
    /// outside the field does it, and so does dragging the list.
    func testTheKeyboardGoesAwayFromTheInbox() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Inbox")
        let field = app.reveal(app.element("question.reply"))
        let keyboard = app.keyboards.firstMatch

        field.tap()
        keyboard.waitToAppear()
        app.staticTexts["Can I tear down the old staging relay tonight?"].tap()
        keyboard.waitToDisappear()

        field.tap()
        keyboard.waitToAppear()
        app.staticTexts["Can I tear down the old staging relay tonight?"].swipeUp()
        keyboard.waitToDisappear()
    }

    /// The same in a conversation, while sending keeps the keyboard up.
    func testTheKeyboardGoesAwayFromAConversation() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.openOrchestrator()
        let field = app.textViews["composer.text"].waitToAppear()
        let keyboard = app.keyboards.firstMatch

        field.tap()
        field.typeText("Status of the relay fix?")
        app.buttons["composer.send"].tap()
        app.bubble("Status of the relay fix?").waitToAppear()
        XCTAssertTrue(keyboard.exists, "Sending keeps the keyboard up")

        // A drag down the thread into the keyboard takes it away, as in Messages.
        app.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.3))
            .press(forDuration: 0.05, thenDragTo: app.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.97)))
        keyboard.waitToDisappear()
    }

    /// A tap outside the composer in an agent's thread puts the keyboard away
    /// (CI, 12-02). After a send it does not: #755.
    func testATapOutsideAThreadPutsTheKeyboardAway() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.openOrchestrator()
        let field = app.textViews["composer.text"].waitToAppear()
        let keyboard = app.keyboards.firstMatch
        field.tap()
        keyboard.waitToAppear()
        app.navigationBars.firstMatch.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5)).tap()
        keyboard.waitToDisappear()
    }

    /// #755: after a send, a tap outside keeps the keyboard. Records whether it
    /// never leaves or leaves and comes back.
    func testATapOutsideAThreadAfterASendPutsTheKeyboardAway() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.openOrchestrator()
        let field = app.textViews["composer.text"].waitToAppear()
        let keyboard = app.keyboards.firstMatch
        field.tap()
        field.typeText("Status of the relay fix?")
        app.buttons["composer.send"].tap()
        app.bubble("Status of the relay fix?").waitToAppear()
        app.navigationBars.firstMatch.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5)).tap()
        var seen: [String] = []
        let start = Date.now
        while Date.now.timeIntervalSince(start) < 4 {
            // The keyboard, and whether the composer holds focus (#755 evidence).
            let focus = (field.value(forKey: "hasKeyboardFocus") as? Bool) == true ? "field" : "none"
            let state = "\(keyboard.exists ? "up" : "down")/\(focus)"
            if seen.last?.hasPrefix(state) != true { seen.append("\(state)@\(String(format: "%.1f", Date.now.timeIntervalSince(start)))s") }
        }
        XCTAssertFalse(keyboard.exists, "keyboard after a tap on the title: \(seen.joined(separator: " -> "))")
    }

    func testAnAskWaitsForItsReply() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.openOrchestrator()

        let field = app.textViews["composer.text"].waitToAppear()
        field.tap()
        field.typeText("Status of the relay fix?")
        app.buttons["composer.send"].tap()
        app.bubble("Status of the relay fix?").waitToAppear()
        // The fixture orchestrator acks with a reply a moment later.
        app.bubble("Got it. Looking now; I'll report back here.").waitToAppear()
        // The reply closes the wait (the status line fades out).
        app.element("conversation.waiting").waitToDisappear()
    }

    func testAnAnswerShowsAsYourMessageLinkedToTheQuestion() {
        let app = XCUIApplication.fixtures()
        app.launch()
        // Docs asks which relay host to use, in its own thread.
        app.tab("Agents")
        app.reveal(app.buttons["peer.docs"]).tap()
        app.buttons["question.option.hosted"].waitToAppear().tap()
        // Your answer shows as your message, with a link row back to the question.
        app.bubble("repowire.io").waitToAppear()
        app.element("conversation.replyHint").waitToAppear().tap()
    }

    func testAQuestionThatScrolledAwayIsOneTapAway() { exerciseWaitingQuestion(extra: ["-scrollDiagnostics"]) }

    func testAShortQuestionRemainsUsableWithoutDiagnostics() { exerciseWaitingQuestion(extra: []) }

    private func exerciseWaitingQuestion(extra: [String]) {
        let app = XCUIApplication.fixtures(extra: extra)
        func geometryState() -> String {
            let probe = app.element("scroll.geometry")
            return probe.exists ? probe.value as? String ?? "No geometry" : "Diagnostics disabled"
        }
        app.launch()
        // The Agents list says who is waiting on you.
        app.tab("Agents")
        let docs = app.reveal(app.buttons["peer.docs"])
        XCTAssertTrue(docs.label.contains("Needs you"), "The row names the open question: \(docs.label)")
        docs.tap()
        app.buttons["question.option.hosted"].waitToAppear()
        XCTAssertFalse(app.buttons["conversation.waiting.jump"].exists, "The question is on screen")
        let before = XCTAttachment(string: geometryState())
        before.name = "Short thread before keyboard"
        before.lifetime = .keepAlways
        add(before)
        // New messages push the question out of view.
        app.buttons["composer.reply.dismiss"].waitToAppear().tap()
        let field = app.textViews["composer.text"].waitToAppear()
        field.tap()
        // The thread fits on screen: the keyboard moves its insets, not its
        // end, so nothing follows (#894: following it put the question under
        // the keyboard and the run loop never went idle).
        let follows = app.descendants(matching: .any)["follows.count"]
        let geometry = XCTAttachment(string: geometryState())
        geometry.name = "Short thread after keyboard"
        geometry.lifetime = .keepAlways
        add(geometry)
        print("SHORT THREAD AFTER KEYBOARD\n\(geometryState())")
        XCTAssertEqual(follows.value as? String, "0", "A thread that fits is not followed when the keyboard opens")
        app.buttons["question.option.hosted"].waitToAppear()
        let option = app.buttons["question.option.hosted"]
        XCTAssertTrue(app.keyboards.firstMatch.exists)
        XCTAssertTrue(option.isHittable)
        XCTAssertGreaterThanOrEqual(option.frame.minY, app.navigationBars.firstMatch.frame.maxY)
        XCTAssertLessThanOrEqual(option.frame.maxY, field.frame.minY)
        let visible = XCTAttachment(screenshot: app.screenshot())
        visible.name = "Short question with keyboard"
        visible.lifetime = .keepAlways
        add(visible)
        for n in 1...3 {
            field.typeText("Note \(n): " + String(repeating: "the relay guide needs a section on push tokens. ", count: 5))
            app.buttons["composer.send"].tap()
        }
        app.buttons["conversation.waiting.jump"].waitToAppear(10).tap()
        app.buttons["question.option.hosted"].waitToAppear(10)
        XCTAssertTrue(option.isHittable, "Jump returns the answer controls to view")
        XCTAssertGreaterThanOrEqual(option.frame.minY, app.navigationBars.firstMatch.frame.maxY)
        XCTAssertLessThanOrEqual(option.frame.maxY, field.frame.minY)
        app.buttons["conversation.waiting.jump"].waitToDisappear(10)
        let returned = XCTAttachment(screenshot: app.screenshot())
        returned.name = "Question after explicit jump"
        returned.lifetime = .keepAlways
        add(returned)
    }

    func testAnAnswerFromAnotherSurfaceShowsOnceWithoutItsFrame() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.reveal(app.buttons["peer.web"]).tap()
        app.bubble("Yes, ship it.").waitToAppear()
        // Once: the transcript's ack and the daemon's reply text are one answer.
        XCTAssertEqual(app.staticTexts.matching(NSPredicate(format: "label CONTAINS 'Yes, ship it.'")).count, 1)
        XCTAssertFalse(app.staticTexts.matching(NSPredicate(format: "label CONTAINS '[ack #'")).firstMatch.exists)
        app.element("conversation.replyHint").waitToAppear()
    }

    func testApprovingAToolCallClearsIt() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Inbox")

        let card = app.element("question.ask-backend-1").waitToAppear()
        card.buttons["question.allow"].tap()
        card.waitToDisappear()
        XCTAssertTrue(app.element("question.ask-docs-1").exists, "Only the answered question closes")
    }

    func testOpeningAMessageMarksItRead() {
        let app = XCUIApplication.fixtures()
        app.launch()

        app.tab("Inbox")
        app.element("question.ask-backend-1").waitToAppear()
        // Below the two open questions, so below the fold on a phone.
        let row = app.reveal(app.element("inbox.item.inb-1"), in: app.collectionViews.firstMatch, swipes: 2)
        XCTAssertTrue(row.label.contains("Unread"), "The infra notice lists under Messages, unread")
        // A tap shows it in its one home conversation, and reads it there.
        row.tap()
        app.buttons["conversation.talkingTo"].waitToAppear()
        app.tab("Inbox")
        XCTAssertFalse(app.element("inbox.item.inb-1").waitToAppear().label.contains("Unread"), "Opening it marks it read")
    }

    func testDenyingAToolCallClearsIt() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Inbox")

        let card = app.element("question.ask-backend-1").waitToAppear()
        card.buttons["question.deny"].tap()
        card.waitToDisappear()
    }

    func testChoosingAnOptionAnswersTheQuestion() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Inbox")

        let card = app.element("question.ask-docs-1").waitToAppear()
        card.buttons["question.option.hosted"].tap()
        card.waitToDisappear()
    }

    func testMessagingAPeerShowsInItsConversation() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.reveal(app.buttons["peer.web"]).tap()

        let field = app.textViews["composer.text"].waitToAppear()
        XCTAssertFalse(app.buttons["composer.send"].isEnabled, "Send waits for text")
        field.tap()
        field.typeText("Ship the empty states")
        app.buttons["composer.send"].tap()
        app.bubble("Ship the empty states").waitToAppear()
        XCTAssertEqual((field.value as? String) ?? "", "", "Composer clears after a successful send")
    }

    func testAnOfflineAgentGetsYourMessageWhenItIsBack() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.swipeUp()
        app.buttons["peer.reviewer"].waitToAppear().tap()
        let field = app.textViews["composer.text"].waitToAppear()
        field.tap()
        field.typeText("Are you there?")
        // The daemon holds it until the agent is back (re-audit N1).
        app.element("composer.waits").waitToAppear()
        XCTAssertTrue(app.buttons["composer.send"].waitToAppear().isEnabled, "An offline agent can be messaged")
        app.buttons["composer.send"].tap()
        app.bubble("Are you there?").waitToAppear()
    }

    /// Machines (rfcs/machines.md): each row says where its agent runs; a
    /// tmux session's circle is its machine's own and says "local only".
    func testAgentsShowTheirMachineAndLocalOnlyCircles() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        let circle = app.reveal(app.element("circle.1@build-box").firstMatch)
        XCTAssertTrue(circle.label.contains("Session 1 on build-box"), "The local circle names its machine: \(circle.label)")
        XCTAssertTrue(circle.label.contains("local only"), "A tmux session's circle stays on its machine: \(circle.label)")
        let row = app.reveal(app.buttons["peer.gpu-runner"])
        XCTAssertTrue(row.label.contains("build-box"), "The row names its machine: \(row.label)")
    }

    /// Spawn picks the machine, then a runtime it has, then a folder.
    func testSpawningOnAnotherMachine() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.buttons["agents.spawn"].waitToAppear().tap()
        app.element("spawn.sheet").waitToAppear()
        app.buttons["spawn.machine"].firstMatch.tap()
        app.buttons["build-box"].firstMatch.waitToAppear().tap()
        app.buttons["~/bench"].firstMatch.waitToAppear().tap()
        app.buttons["spawn.start"].firstMatch.tap()
        app.staticTexts.matching(NSPredicate(format: "label BEGINSWITH 'Started'")).firstMatch.waitToAppear(10)
        app.buttons["Done"].firstMatch.tap()
        app.reveal(app.buttons["peer.bench-claude-code"]).waitToAppear(10)
    }

    /// An agent on another machine: home files its answer under
    /// `remote:build-box:p-gpu`, and its later chat is only on the build box's
    /// stream. Both land in its thread.
    func testAnAgentOnAnotherMachineAnswersInItsThread() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.reveal(app.buttons["peer.gpu-runner"]).tap()
        let field = app.textViews["composer.text"].waitToAppear()
        field.tap()
        field.typeText("How fast is the relay?")
        app.buttons["composer.send"].tap()
        app.bubble("How fast is the relay?").waitToAppear()
        app.bubble("Looking now").waitToAppear(10)
        app.bubble("Benchmarks done").waitToAppear(10)
    }

    /// Replying to an agent on another machine goes to `peer_id@machine`
    /// (the fixture, like home, refuses its `remote:` key as the target).
    func testReplyingToAnAgentOnAnotherMachine() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.reveal(app.buttons["peer.gpu-runner"]).tap()
        let field = app.textViews["composer.text"].waitToAppear()
        field.tap()
        field.typeText("Start the benchmark")
        app.buttons["composer.send"].tap()
        let answer = app.bubble("Looking now").waitToAppear(10)
        answer.press(forDuration: 1)
        app.buttons["Reply"].waitToAppear().tap()
        app.element("reply.original").waitToAppear()
        app.keyboards.firstMatch.waitToAppear()
        app.textViews["composer.text"].firstMatch.typeText("Thanks, post the numbers")
        app.buttons["composer.send"].firstMatch.tap()
        app.bubble("Thanks, post the numbers").waitToAppear(10)
        XCTAssertFalse(app.staticTexts.matching(NSPredicate(format: "label CONTAINS 'no peer'")).firstMatch.exists, "Sent to its address")
    }

    /// A relay without the machine registry (#821 on the web): the rows' host
    /// is not a machine id, so nothing is on another machine. No machine
    /// names, local actions stay, and a send goes to the agent's own id.
    func testWithoutTheRegistryEveryAgentIsLocal() {
        let app = XCUIApplication.fixtures(extra: ["-noMachines"])
        app.launch()
        app.tab("Agents")
        let row = app.reveal(app.buttons["peer.web"])
        XCTAssertFalse(row.label.contains("desk.local"), "No machine from the row's host: \(row.label)")
        XCTAssertFalse(app.buttons["peer.gpu-runner"].exists, "Another machine's agents load only once home is named")
        row.tap()
        let field = app.textViews["composer.text"].waitToAppear()
        field.tap()
        field.typeText("Local after all")
        app.buttons["composer.send"].tap()
        app.bubble("Local after all").waitToAppear()
        // peer_id@host would be refused (404) and offer a retry: wait out the
        // send for one, rather than sleeping.
        XCTAssertFalse(app.element("conversation.retry").waitForExistence(timeout: 3), "Sent to its own id")
    }

    /// An old daemon (no registry, no default_circle) still spawns, as build
    /// 23's web did: where requests land, no circle named or sent.
    func testWithoutTheRegistrySpawnGoesWhereRequestsLand() {
        let app = XCUIApplication.fixtures(extra: ["-noMachines"])
        app.launch()
        app.tab("Agents")
        app.buttons["agents.spawn"].waitToAppear().tap()
        app.element("spawn.sheet").waitToAppear()
        let circle = app.textFields["spawn.circle"].firstMatch.waitToAppear()
        XCTAssertEqual(circle.placeholderValue, "the machine's default")
        app.buttons["~/bench"].firstMatch.waitToAppear().tap()
        XCTAssertTrue(app.buttons["spawn.start"].firstMatch.isEnabled, "No circle needed: the daemon picks")
        app.buttons["spawn.start"].firstMatch.tap()
        app.staticTexts.matching(NSPredicate(format: "label BEGINSWITH 'Started'")).firstMatch.waitToAppear(10)
        app.buttons["Done"].firstMatch.tap()
        app.reveal(app.buttons["peer.bench-claude-code"]).waitToAppear(10)
    }

    /// An agent on another machine home recorded no name for (daemon #829):
    /// "an agent on <machine>" from remote{}, never its id.
    func testANamelessAgentReadsAsAnAgentOnItsMachine() {
        let app = XCUIApplication.fixtures(extra: ["-namelessAgent"])
        app.launch()
        app.tab("Inbox")
        // Rows read as one element; match the name inside.
        let named = app.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS 'an agent on spare-box'")).firstMatch
        app.reveal(named).waitToAppear()
        let id = app.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS 'p-old'")).firstMatch
        XCTAssertFalse(id.exists, "Never its id")
    }

    /// A long reply shows in full: the daemon sends its text (v0.22.0).
    func testALongReplyShowsInFull() {
        let app = XCUIApplication.fixtures()
        app.launch()
        let end = app.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS 'Nothing else is blocked'")).firstMatch
        app.reveal(end).waitToAppear()
        XCTAssertFalse(app.buttons["item.showAll"].exists, "Nothing to pull")
    }

    /// From a daemon that sends only the excerpt, a cut reply offers Show
    /// all, which pulls the rest by id, in place (build 24 ended at "a flag …").
    func testACutReplyShowsAllOnTap() {
        let app = XCUIApplication.fixtures(extra: ["-excerptOnly"])
        app.launch()
        let end = app.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS 'Nothing else is blocked'")).firstMatch
        let showAll = app.reveal(app.buttons["item.showAll"].firstMatch)
        XCTAssertFalse(end.exists, "Cut to the daemon's excerpt")
        showAll.tap()
        app.reveal(end).waitToAppear(10)
        XCTAssertFalse(app.buttons["item.showAll"].exists, "Shown in full, nothing left to show")
    }

    /// Show all on the newest message, while you are at the end: the tab
    /// follows the text it pulled in down to its last line (#845, web #843).
    func testShowAllAtTheEndFollowsTheText() {
        let app = XCUIApplication.fixtures(extra: ["-excerptOnly", "-cutNewest"])
        app.launch()
        let showAll = app.buttons["item.showAll"].firstMatch.waitToAppear()
        XCTAssertTrue(showAll.isHittable, "The tab opens at its newest message, the cut one")
        showAll.tap()
        let end = app.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS 'Nothing else is blocked'")).firstMatch
        end.waitToAppear(10)
        // No swipe: the tab took the reply's new last line into view itself.
        let settled = NSPredicate { _, _ in end.isHittable && end.frame.maxY <= app.frame.maxY }
        wait(for: [XCTNSPredicateExpectation(predicate: settled, object: nil)], timeout: 5)
    }

    func testCollapsingACircleHidesItsPeers() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        let backend = app.buttons["peer.backend"].waitToAppear()
        let circle = app.buttons["circle.repowire"].firstMatch

        circle.tap()
        backend.waitToDisappear()
        XCTAssertTrue(app.buttons["peer.infra"].exists, "Other circles stay open")

        circle.tap()
        backend.waitToAppear()
    }

    func testJobsAreGroupedByState() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.buttons["agents.jobs"].waitToAppear().tap()
        app.staticTexts["Nightly dependency audit"].waitToAppear().tap()
        app.navigationBars["Nightly dependency audit"].waitToAppear()
        app.navigationBars.buttons.firstMatch.tap()
        XCTAssertTrue(app.staticTexts["Flaky test triage"].waitToAppear().exists)
    }

    /// Forward, as in email (#754): an open ask you hold goes to another agent
    /// with a note, and the sheet says it was handed on.
    func testForwardingAnOpenAskHandsItOn() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Inbox")
        let question = app.reveal(app.staticTexts["Can I tear down the old staging relay tonight?"])
        question.press(forDuration: 1)
        app.buttons["Forward"].waitToAppear().tap()
        app.element("forward.original").waitToAppear()
        let note = app.textFields["forward.note"].firstMatch
        note.tap()
        note.typeText("Can you check with infra?")
        app.buttons["forward.send"].firstMatch.tap()
        // An open ask you hold is handed on, not quoted.
        app.staticTexts.matching(NSPredicate(format: "label BEGINSWITH 'Handed to'")).firstMatch.waitToAppear(10)
        app.buttons["Done"].firstMatch.tap()
    }

    /// Forwarding an open ask to an agent on another machine copies it, and
    /// the ask stays yours.
    func testForwardingToAnotherMachineKeepsTheAsk() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Inbox")
        let question = app.reveal(app.staticTexts["Can I tear down the old staging relay tonight?"])
        question.press(forDuration: 1)
        app.buttons["Forward"].waitToAppear().tap()
        app.element("forward.original").waitToAppear()
        app.buttons["forward.to"].firstMatch.tap()
        // Listed by its friendly name, as in Agents.
        app.buttons["Gpu runner on build-box"].firstMatch.waitToAppear().tap()
        app.buttons["forward.send"].firstMatch.tap()
        app.staticTexts.matching(NSPredicate(format: "label BEGINSWITH 'Copy sent to @gpu-runner'")).firstMatch.waitToAppear(10)
        app.buttons["Done"].firstMatch.tap()
    }

    func testReplyOpensASheetOnTheMessage() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.openOrchestrator()
        // The newest of your messages, on screen at the bottom; your bubbles
        // sit on the trailing side of their row.
        app.bubble("What's left before the redesign ships").waitToAppear()
            .coordinate(withNormalizedOffset: CGVector(dx: 0.9, dy: 0.5)).press(forDuration: 1)
        app.buttons["Select text"].waitToAppear()
        app.buttons["Reply"].tap()
        // Only that message and a composer, the keyboard up; your reply lands under it.
        app.element("reply.original").waitToAppear()
        let field = app.textViews["composer.text"].firstMatch
        app.keyboards.firstMatch.waitToAppear()
        field.typeText("Tomorrow")
        app.buttons["composer.send"].firstMatch.tap()
        // A slow CI simulator can take several seconds to send and redraw.
        app.bubble("Tomorrow").waitToAppear(10)
        app.buttons["Close"].firstMatch.tap()
        // Back in the thread, the reply carries a hint row to the message.
        app.element("conversation.replyHint").waitToAppear()
    }

    func testALongMessageStaysAboveTheKeyboard() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.openOrchestrator()
        let field = app.textViews["composer.text"].waitToAppear()
        field.tap()
        // Past the field's six lines it scrolls inside, the newest line in view.
        field.typeText((1...12).map { "Line \($0) of a long message" }.joined(separator: "\n"))
        let keyboard = app.keyboards.firstMatch.waitToAppear()
        XCTAssertLessThanOrEqual(field.frame.maxY, keyboard.frame.minY + 1, "The field sits above the keyboard")
    }

    func testReplyFromTheInboxOpensTheConversation() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Inbox")
        // An agent's message in the Inbox: Reply opens its thread, quoting it.
        let row = app.descendants(matching: .any).matching(NSPredicate(format: "identifier BEGINSWITH 'inbox.item.'")).firstMatch
        app.reveal(row).press(forDuration: 1)
        app.buttons["Reply"].waitToAppear().tap()
        app.element("reply.original").waitToAppear()
    }

    /// A reply taller than the screen lands while you are at the newest
    /// message: the thread follows it to its end, with nothing to jump to
    /// (#845, as the web does since #843).
    func testALongThreadOpensAtItsNewestMessage() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.openOrchestrator()
        let field = app.textViews["composer.text"].waitToAppear()
        let newest = app.bubble("Slice 2 is the conversation view").waitToAppear()
        let visible = NSPredicate { _, _ in newest.isHittable && newest.frame.maxY <= field.frame.minY }
        wait(for: [XCTNSPredicateExpectation(predicate: visible, object: nil)], timeout: 10)
        let pixels = XCTAttachment(screenshot: app.screenshot())
        pixels.name = "Long thread after first load"
        pixels.lifetime = .keepAlways
        add(pixels)
    }

    func testAThreadFollowsAReplyThatGrowsAtTheEnd() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.openOrchestrator()
        let field = app.textViews["composer.text"].waitToAppear()
        field.tap()
        field.typeText("Explain at length how the relay reconnects")
        app.buttons["composer.send"].tap()
        let end = app.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS 'That is the whole story.'")).firstMatch
        end.waitToAppear()
        // Let the lazy stack settle the tall bubble's height.
        _ = app.buttons["conversation.jump"].waitForExistence(timeout: 3)
        XCTAssertFalse(app.buttons["conversation.jump"].exists, "At the end of the reply there is nothing to jump to")
    }

    func testAJumpButtonReturnsToTheNewestMessage() { exerciseRepeatedJump(extra: ["-scrollDiagnostics"]) }

    func testAJumpButtonReturnsWithoutDiagnostics() { exerciseRepeatedJump(extra: []) }

    func testBaselineJumpReturnsWithoutDiagnostics() { exerciseRepeatedJump(extra: ["-baselineBottomRequests"]) }

    /// Same diagnostics and navigation, with the new normalization disabled.
    func testBaselineJumpButtonReturnsToTheNewestMessage() {
        exerciseRepeatedJump(extra: ["-scrollDiagnostics", "-baselineBottomRequests"])
    }

    private func exerciseRepeatedJump(extra: [String]) {
        let app = XCUIApplication.fixtures(extra: extra)
        app.launch()
        func assertJumpClears(file: StaticString = #filePath, line: UInt = #line) {
            let jump = app.buttons["conversation.jump"]
            let gone = XCTNSPredicateExpectation(predicate: NSPredicate(format: "exists == false"), object: jump)
            let result = XCTWaiter().wait(for: [gone], timeout: 15)
            let probe = app.element("scroll.geometry")
            let state = probe.exists ? probe.value as? String ?? "No geometry" : "Diagnostics disabled"
            let history = XCTAttachment(string: state)
            history.name = "Newest-message jump geometry"
            history.lifetime = .keepAlways
            add(history)
            print("NEWEST JUMP GEOMETRY\n\(state)")
            let pixels = XCTAttachment(screenshot: app.screenshot())
            pixels.name = "Newest-message jump"
            pixels.lifetime = .keepAlways
            add(pixels)
            XCTAssertEqual(result, .completed, "Jump to newest did not clear", file: file, line: line)
        }
        app.openOrchestrator()
        // Pushed from Agents the thread has the whole screen: make it longer
        // than one, as a real conversation is.
        let field = app.textViews["composer.text"].waitToAppear()
        field.tap()
        for n in 1...3 {
            field.typeText("Note \(n): " + String(repeating: "the relay guide needs a section on push tokens. ", count: 6))
            app.buttons["composer.send"].tap()
        }
        app.swipeDown()
        app.buttons["conversation.jump"].waitToAppear().tap()
        assertJumpClears()
        XCTAssertFalse(app.buttons["conversation.jump"].exists, "At the newest message there is nothing to jump to")
        app.swipeDown()
        app.swipeDown()
        app.buttons["conversation.jump"].waitToAppear().tap()
        // The scroll animates; a slow CI simulator can take several seconds.
        assertJumpClears()
        // No dismissed state: scrolling up again brings it back.
        app.swipeDown()
        app.swipeDown()
        app.buttons["conversation.jump"].waitToAppear().tap()
        assertJumpClears()
    }

    func testDisconnectReturnsToOnboarding() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.buttons["agents.settings"].waitToAppear().tap()
        app.buttons["settings.disconnect"].waitToAppear().tap()
        app.sheets.buttons["Disconnect"].firstMatch.waitToAppear().tap()
        app.buttons["onboarding.connect"].waitToAppear()
    }

    func testTerminalShowsThePaneOrSaysWhyNot() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.reveal(app.buttons["peer.backend"]).tap()
        app.buttons["conversation.terminal"].waitToAppear().tap()
        XCTAssertTrue(
            app.element("terminal.screen").waitToAppear().label.contains("go test -race"), "The pane's text shows, escapes stripped")
        app.buttons["Close"].firstMatch.tap()
        app.navigationBars.buttons.element(boundBy: 0).tap()
        app.reveal(app.buttons["peer.docs"]).tap()
        app.buttons["conversation.terminal"].waitToAppear().tap()
        XCTAssertTrue(
            app.element("terminal.unavailable").waitToAppear().exists, "An agent without a pane says so, with the daemon's reason")
    }
}

extension String {
    fileprivate func repeated(_ count: Int) -> String { String(repeating: self, count: count) }
}
