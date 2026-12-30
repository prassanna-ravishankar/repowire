import XCTest

/// Functional coverage of the human's core jobs, run against FixtureMesh.
@MainActor
final class FlowTests: XCTestCase {
    override func setUp() {
        continueAfterFailure = false
    }

    // MARK: Onboarding and settings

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
        app.buttons["chat.switcher"].waitToAppear()
    }

    /// At the largest text size the relay URL wraps instead of scrolling out
    /// of sight, Return moves on to the key, and the composer's placeholder
    /// is one line, scaled to fit: never "Mess…", never "Messa" / "ge" (#1180).
    func testFieldsShowTheirWholeValueAtTheLargestSize() {
        let size = "UICTContentSizeCategoryAccessibilityXXXL"
        let onboarding = XCUIApplication.fixtures(onboarding: true, textSize: size)
        onboarding.launch()
        // Below Pair with your computer, past the fold at this size.
        let relay = onboarding.reveal(onboarding.element("onboarding.relay").waitToAppear(), in: onboarding.list("onboarding"))
        relay.coordinate(withNormalizedOffset: CGVector(dx: 0.95, dy: 0.95)).tap()
        relay.typeText(XCUIKeyboardKey.delete.rawValue.repeated(30))
        let oneLine = relay.frame.height
        let url = "my-own-relay.internal.example.com"
        relay.typeText(url)
        XCTAssertGreaterThan(relay.frame.height, oneLine * 1.8, "The URL wraps onto more lines")
        XCTAssertEqual(relay.value as? String, url)
        relay.typeText("\n")
        XCTAssertEqual(relay.value as? String, url, "Return adds no newline")
        let key = onboarding.secureTextFields["onboarding.key"]
        XCTAssertEqual(key.value(forKey: "hasKeyboardFocus") as? Bool, true, "Return moves on to the key")
        onboarding.terminate()

        let app = XCUIApplication.fixtures(textSize: size)
        app.launch()
        let field = app.textViews["composer.text"].waitToAppear()
        let empty = field.frame.height
        field.tap()
        field.typeText("a")
        XCTAssertEqual(empty, field.frame.height, accuracy: 2, "The empty field is one line, as with one letter in it")
    }

    /// Pairing with a code (#1143): a code that isn't one is refused there,
    /// a declined one says so and lets you try again, and an approved one
    /// waits on the computer, then connects.
    func testPairingWithACodeWaitsForApprovalThenConnects() {
        // With the probe, the fixture's computer answers on the test's cue,
        // not on a clock that a slow runner's first look could miss (#1383).
        let app = XCUIApplication.fixtures(onboarding: true, extra: ["-speechAudit"])
        app.launch()
        app.buttons["onboarding.pair"].waitToAppear().tap()

        let code = app.textFields["pair.code"].waitToAppear()
        let submit = app.buttons["pair.submit"]
        code.tap()
        code.typeText("ABCDE-1234")
        XCTAssertFalse(submit.isEnabled, "Nine symbols aren't a code")

        code.typeText("U")
        XCTAssertFalse(submit.isEnabled, "U isn't a Crockford symbol")
        code.typeText(XCUIKeyboardKey.delete.rawValue + "0\n")
        XCTAssertTrue(
            app.element("pair.error").waitToAppear().label.contains("isn't valid or has expired"), "An unknown code says so")

        code.tap()
        code.typeText(XCUIKeyboardKey.delete.rawValue.repeated(11) + "denyd-00000\n")
        assertWaitsForTheComputer(app.element("pair.waiting"), app)
        app.cueFixtures()
        XCTAssertTrue(app.element("pair.error").waitToAppear(10).label.contains("declined"), "A declined pairing says so")

        code.tap()
        code.typeText(XCUIKeyboardKey.delete.rawValue.repeated(11) + "abcde-l2345")
        app.buttons["pair.submit"].tap()
        assertWaitsForTheComputer(app.element("pair.waiting"), app)
        XCTAssertTrue(app.element("pair.waiting").label.contains("ABCDE-12345"), "The code as the computer shows it, L read as 1")
        app.cueFixtures()
        app.buttons["chat.switcher"].waitToAppear(15)
    }

    /// The waiting screen stays until the computer answers: the fixture's
    /// answers on the test's cue, so the test always sees it (#1383).
    private func assertWaitsForTheComputer(_ waiting: XCUIElement, _ app: XCUIApplication, line: UInt = #line) {
        waiting.waitToAppear(line: line)
        let left = UIWait.until(2, "the waiting screen to leave before the computer answers") { !waiting.exists }
        XCTAssertFalse(left.held, "The waiting screen left before the computer answered; \(app.trace)", line: line)
    }

    func testDisconnectReturnsToOnboarding() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.buttons["chat.settings"].waitToAppear().tap()
        app.element("settings.machine.studio").waitToAppear()
        app.reveal(app.buttons["settings.disconnect"], in: app.list("settings")).tap()
        app.sheets.buttons["Disconnect"].firstMatch.waitToAppear().tap()
        app.buttons["onboarding.connect"].waitToAppear()
    }

    /// A key the relay stops accepting (rotated) says so, and the banner
    /// takes a new one in place: a key it refuses too shows why, and one it
    /// takes brings Chat back, same relay, no onboarding.
    func testARejectedKeyIsReplacedFromTheBanner() {
        let app = XCUIApplication.fixtures(extra: ["-keyRejected"])
        app.launch()
        let banner = app.element("connection.banner").waitToAppear()
        XCTAssertTrue(banner.label.contains("It may have been rotated"), banner.label)
        let retry = NSPredicate(format: "label CONTAINS %@", "Check it in Settings")
        XCTAssertFalse(app.staticTexts.containing(retry).firstMatch.exists, "Only the banner speaks for a refused key")
        app.buttons["connection.replaceKey"].waitToAppear().tap()
        let key = app.secureTextFields["replaceKey.key"].waitToAppear()
        let replace = app.buttons["replaceKey.replace"]
        XCTAssertFalse(replace.isEnabled, "Nothing to replace with yet")
        key.tap()
        key.typeText("rw_wrong_key")
        replace.tap()
        app.element("replaceKey.error").waitToAppear()
        key.tap()
        key.typeText(XCUIKeyboardKey.delete.rawValue.repeated(12) + "rw_new_demo")
        replace.tap()
        app.bubble("Slice 2 is the conversation view").waitToAppear(10)
        // The banner leaves as Chat comes back: on a slow runner it was still
        // leaving when the bubble showed (#1359).
        app.element("connection.banner").waitToDisappear()
        XCTAssertFalse(app.buttons["onboarding.connect"].exists, "No onboarding")
    }

    /// Settings replaces the key beside Disconnect, without signing out.
    func testSettingsReplacesTheKeyInPlace() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.buttons["chat.settings"].waitToAppear().tap()
        app.element("settings.machine.studio").waitToAppear()
        app.reveal(app.buttons["settings.replaceKey"], in: app.list("settings")).tap()
        let key = app.secureTextFields["replaceKey.key"].waitToAppear()
        key.tap()
        key.typeText("rw_rotated_demo")
        app.buttons["replaceKey.replace"].tap()
        app.secureTextFields["replaceKey.key"].waitToDisappear()
        XCTAssertTrue(app.element("settings.machine.studio").waitToAppear().exists, "Still connected, in Settings")
    }

    // MARK: Chat

    /// Home is the orchestrator's chat; the title says who else needs you.
    func testTheAppOpensOnTheOrchestrator() {
        let app = XCUIApplication.fixtures()
        app.launch()
        let title = app.buttons["chat.switcher"].waitToAppear()
        XCTAssertTrue(title.label.localizedCaseInsensitiveContains("orchestrator"), "The orchestrator is the default: \(title.label)")
        XCTAssertTrue((title.value as? String ?? "").contains("need you elsewhere"), "Asks elsewhere show on the title")
        // The Simplified | Expanded switch, and no zoom picker or filters.
        XCTAssertEqual(app.segmentedControls.count, 1, "No zoom picker or filters")
        XCTAssertTrue(app.viewSwitch("Simplified").isSelected, "Chat is the Simplified view")
        XCTAssertEqual(app.tabBars.buttons.count, 2, "Chat and Agents")
    }

    /// The switcher lists every agent with the daemon's counts, who needs you first.
    func testTheSwitcherShowsWhoNeedsYou() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.buttons["chat.switcher"].waitToAppear().tap()
        let docs = app.buttons["switcher.docs"].waitToAppear()
        XCTAssertTrue(docs.label.contains("1 need you"), "Docs has one open question: \(docs.label)")
        XCTAssertTrue(docs.label.contains("1 unread"), "and it is unread: \(docs.label)")
        let infra = app.buttons["switcher.infra"]
        XCTAssertTrue(infra.label.contains("need you"), "\(infra.label)")
        docs.tap()
        XCTAssertTrue(app.buttons["chat.switcher"].waitToAppear().label.localizedCaseInsensitiveContains("docs"))
        app.buttons["question.option.hosted"].waitToAppear()
    }

    func testASendShowsAndTheAgentAnswers() {
        let app = XCUIApplication.fixtures()
        app.launch()
        let field = app.textViews["composer.text"].waitToAppear()
        XCTAssertFalse(app.buttons["composer.send"].isEnabled, "Send waits for text")
        field.tap()
        field.typeText("Status of the relay fix?")
        app.buttons["composer.send"].tap()
        app.bubble("Status of the relay fix?").waitToAppear()
        XCTAssertEqual((field.value as? String) ?? "", "", "Composer clears after a send")
        // The fixture orchestrator acks with a reply a moment later.
        app.bubble("Got it. Looking now; I'll report back here.").waitToAppear(10)
        XCTAssertTrue(app.keyboards.firstMatch.exists, "Sending keeps the keyboard up")
    }

    /// Your send is mail (daemon `mail`): it reads Sent, then Read once its
    /// agent has it, quietly under it.
    func testASendReadsSentThenRead() {
        let app = XCUIApplication.fixtures()
        app.launch()
        let field = app.textViews["composer.text"].waitToAppear()
        field.tap()
        field.typeText("Is the relay fix out?")
        app.buttons["composer.send"].tap()
        let read = NSPredicate(format: "label CONTAINS 'Is the relay fix out?' AND value BEGINSWITH 'Read'")
        let sent = app.descendants(matching: .any).matching(read)
        XCTAssertTrue(sent.firstMatch.appears(within: 10), "Read under it once its agent has it")
    }

    /// A question with nothing to choose closes with Done: an empty reply,
    /// no words sent. A daemon before mail keeps Got it.
    func testAQuestionClosesWithDone() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.chat(with: "infra")
        let card = app.element("question.ask-infra-1").waitToAppear()
        let done = card.buttons["question.ack"]
        XCTAssertEqual(done.waitToAppear().label, "Done")
        done.tap()
        card.waitToDisappear(10)

        let old = XCUIApplication.fixtures(extra: ["-noMail"])
        old.launch()
        old.chat(with: "infra")
        XCTAssertEqual(old.element("question.ask-infra-1").waitToAppear().buttons["question.ack"].label, "Got it")
    }

    /// "Allow Bash for this session" answers the approval and leaves a grant
    /// the agent's About lists, until it is revoked there.
    func testAllowForThisSessionShowsInAboutUntilRevoked() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.chat(with: "backend")
        let card = app.element("question.ask-backend-1").waitToAppear()
        XCTAssertTrue(card.buttons["question.allow"].waitToAppear().label == "Allow once")
        card.buttons["question.allowSession"].tap()
        card.waitToDisappear(10)

        app.viewSwitch("Expanded").tap()
        app.buttons["agent.info"].waitToAppear().tap()
        let grant = app.descendants(matching: .any)["grant.Bash"]
        XCTAssertTrue(app.reveal(grant, in: app.list("about")).appears(within: 5), "About lists the session's grant")
        app.buttons["grant.revoke.Bash"].tap()
        grant.waitToDisappear()
    }

    /// A drag never starts in the screen's edge strips, where the system's own
    /// gestures can take it: About opens at half height, its list reaching the
    /// home indicator, and a drag from there once closed the sheet (#1373).
    func testRevealKeepsItsDragsClearOfTheScreenEdges() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.chat(with: "backend")
        app.viewSwitch("Expanded").tap()
        app.buttons["agent.info"].waitToAppear().tap()
        let list = app.list("about").waitToAppear()
        guard let band = app.band(of: list) else { return XCTFail("About has no stretch to drag in") }
        let screen = app.frame
        XCTAssertGreaterThanOrEqual(band.lowerBound, screen.minY + 44, "\(band) starts in the top edge strip of \(screen)")
        XCTAssertLessThanOrEqual(band.upperBound, screen.maxY - 44, "\(band) ends in the bottom edge strip of \(screen)")
    }

    /// An agent's row says what it changed this session; one with no edits
    /// says nothing of it.
    func testAgentsShowWhatEachSessionChanged() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        let backend = app.reveal(app.buttons["peer.backend"], in: app.list("agents"))
        XCTAssertTrue((backend.value as? String)?.contains("120 lines added, 34 removed") == true, "\(backend.value ?? "")")
        let web = app.reveal(app.buttons["peer.web"], in: app.list("agents"))
        XCTAssertFalse((web.value as? String)?.contains("lines added") == true, "\(web.value ?? "")")
    }

    func testApprovingAToolCallClearsIt() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.chat(with: "backend")
        let card = app.element("question.ask-backend-1").waitToAppear()
        card.buttons["question.allow"].tap()
        card.waitToDisappear()
    }

    func testDenyingAToolCallClearsIt() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.chat(with: "backend")
        let card = app.element("question.ask-backend-1").waitToAppear()
        card.buttons["question.deny"].tap()
        card.waitToDisappear()
    }

    func testChoosingAnOptionAnswersTheQuestion() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.chat(with: "docs")
        let card = app.element("question.ask-docs-1").waitToAppear()
        card.buttons["question.option.hosted"].tap()
        card.waitToDisappear()
        // Answered, it stays in the thread with your answer under it.
        app.bubble("Which relay host").waitToAppear()
    }

    /// An open question older than the loaded page still shows, pinned above
    /// the composer and answerable there: the counts never point at nothing.
    func testAnOldOpenQuestionIsPinnedAndAnswerable() {
        let app = XCUIApplication.fixtures(extra: ["-oldAsk"])
        app.launch()
        let pinned = app.element("chat.pinned").waitToAppear(10)
        let card = app.element("question.ask-orch-old").waitToAppear()
        card.buttons["question.option.yes"].tap()
        pinned.waitToDisappear(10)
    }

    /// The composer never answers a question by itself: a send is a plain
    /// message, and the question stays open. Its Reply attaches it, with a
    /// chip to dismiss, and then a send answers it.
    func testTheComposerAnswersAQuestionOnlyAfterItsReply() {
        let app = XCUIApplication.fixtures(extra: ["-speechAudit"])
        app.launch()
        app.chat(with: "infra")
        let card = app.element("question.ask-infra-1").waitToAppear()
        XCTAssertFalse(app.element("composer.replyTo").appears(within: 2), "No question is attached by default")
        let field = app.textViews["composer.text"]
        field.tap()
        field.typeText("Unrelated: is the backup done?")
        app.buttons["composer.send"].tap()
        app.bubble("Unrelated: is the backup done?").waitToAppear(10)
        XCTAssertTrue(card.exists, "A plain send leaves the question open")
        app.reveal(card.buttons["question.reply"], in: app.list("thread")).tap()
        // A tap that once showed no effect on CI (#1384): the trace says
        // whether the touch reached the app, what it hit, and whether Reply ran.
        XCTAssertTrue(app.element("composer.replyTo").appears(within: 5), "Reply's tap attached no question; \(app.trace)")
        app.element("composer.reply.dismiss").waitToAppear()
        field.typeText("Yes, after nine")
        app.buttons["composer.send"].tap()
        card.waitToDisappear(10)
        app.bubble("Yes, after nine").waitToAppear()
        app.element("composer.replyTo").waitToDisappear()
    }

    /// "1 open" under the view switch counts the questions and approvals
    /// waiting on you here; a tap goes to the oldest, scrolled off or not,
    /// and the pill leaves once nothing waits.
    func testTheOpenPillGoesToWhatWaitsOnYou() {
        let app = XCUIApplication.fixtures(extra: ["-buriedAsk", "-speechAudit"])
        app.launch()
        app.bubble("Release step 12 of 12 is done, and the next one is under way.").waitToAppear()
        let card = app.element("question.ask-orch-buried")
        XCTAssertFalse(card.exists && card.isHittable, "The question starts scrolled off")
        let pill = app.buttons["conversation.open"].waitToAppear()
        XCTAssertEqual(pill.label, "1 open")
        pill.tap()
        // A tap that once showed no effect on CI (#1384): the trace says
        // whether the pill's action ran and where it aimed.
        let shown = UIWait.until(5, "the open question in view") { card.exists && card.isHittable }
        XCTAssertTrue(shown.held, "The pill's tap did not bring the question into view; \(app.trace)")
        card.buttons["question.ack"].tap()
        pill.waitToDisappear(10)
    }

    /// Expanded shows a waiting approval above its composer as Chat's card,
    /// answered by its chips there; once answered it leaves.
    func testExpandedShowsAnApprovalThatNeedsYouAndItLeavesOnceAnswered() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.openAgent("backend")
        let needs = app.element("agent.needsYou").waitToAppear()
        XCTAssertTrue(needs.staticTexts["Needs you"].exists)
        let card = needs.descendants(matching: .any)["question.ask-backend-1"]
        XCTAssertTrue(card.appears(within: 5), "The approval waits above the composer")
        XCTAssertFalse(app.element("composer.replyTo").exists, "An approval is not answered in words")
        card.buttons["question.allow"].tap()
        app.element("agent.needsYou").waitToDisappear(10)
    }

    /// At the largest text a waiting approval still shows its answers above
    /// the composer: the body gives way, and a tap on it reads it all.
    func testAtTheLargestTextAWaitingApprovalKeepsItsAnswersInView() {
        let app = XCUIApplication.fixtures(textSize: "UICTContentSizeCategoryAccessibilityXXXL")
        app.launch()
        app.tab("Agents")
        app.openAgent("backend")
        let needs = app.element("agent.needsYou").waitToAppear()
        let card = needs.descendants(matching: .any)["question.ask-backend-1"]
        XCTAssertTrue(card.appears(within: 5))
        card.waitToRest()
        let allow = card.buttons["question.allow"]
        let field = app.visibleComposer()
        XCTAssertTrue(allow.isHittable && allow.frame.maxY <= field.frame.minY, "Allow in view above the composer: \(allow.frame)")
        // A third of the screen at most, so the work keeps room: a call is
        // still in view and opens.
        XCTAssertLessThanOrEqual(needs.frame.height, app.frame.height / 3 + 40, "Needs you takes about a third: \(needs.frame)")
        app.reveal(app.buttons["call.tc-test"], in: app.list("work")).tap()
        let output = app.staticTexts["tool.output"].waitToAppear()
        XCTAssertLessThan(app.element("tool.sheet").frame.minY, app.frame.height / 4, "At this size the sheet opens large")
        // At this size output wraps inside the screen rather than scrolling
        // sideways; it breaks between characters, never with a hyphen.
        XCTAssertLessThanOrEqual(output.frame.maxX, app.frame.width, "Output wraps within the screen: \(output.frame)")
        XCTAssertFalse(output.label.contains("-\n"), "No hyphen added")
        app.closeSheet()
        // A path with a part wider than the line wraps too: never cut.
        app.reveal(app.buttons["call.tc-edit"], in: app.list("work")).tap()
        let path = app.descendants(matching: .any)["state/session_bindings.go, 3 added, 2 removed"].waitToAppear()
        XCTAssertLessThanOrEqual(path.frame.maxX, app.frame.width, "The path wraps within the screen: \(path.frame)")
        app.closeSheet()
        card.descendants(matching: .any)["question.body"].tap()
        XCTAssertTrue(app.staticTexts["readText.body"].waitToAppear().label.contains("state.db fixtures"))
    }

    /// Chat's open approval at the largest text keeps to the same rule: a
    /// third of the screen, its chips on one row in view, its body read whole on a tap.
    func testAtTheLargestTextChatsApprovalTakesAThird() {
        let app = XCUIApplication.fixtures(textSize: "UICTContentSizeCategoryAccessibilityXXXL")
        app.launch()
        app.chat(with: "backend")
        let cards = app.descendants(matching: .any).matching(identifier: "question.ask-backend-1")
        let shown = NSPredicate { _, _ in cards.allElementsBoundByIndex.contains { $0.buttons["question.allow"].isHittable } }
        XCTAssertEqual(UIWait.wait(for: [XCTNSPredicateExpectation(predicate: shown, object: nil)], 10), .completed)
        guard let card = cards.allElementsBoundByIndex.first(where: { $0.buttons["question.allow"].isHittable }) else { return }
        card.waitToRest()
        XCTAssertLessThanOrEqual(card.frame.height, app.frame.height / 3 + 40, "The card takes about a third: \(card.frame)")
        let allow = card.buttons["question.allow"]
        let deny = card.buttons["question.deny"]
        XCTAssertEqual(allow.frame.midY, deny.frame.midY, accuracy: 2, "Its chips on one row: \(deny.frame) \(allow.frame)")
        XCTAssertLessThanOrEqual(allow.frame.maxY, app.visibleComposer().frame.minY, "Allow above the composer: \(allow.frame)")
        // Its body gives way; a tap reads it all.
        card.descendants(matching: .any)["question.body"].tap()
        XCTAssertTrue(app.staticTexts["readText.body"].waitToAppear().label.contains("state.db fixtures"))
    }

    /// A choice waits as a card, and the composer stays a new message: only
    /// a question without options takes a written answer, as on the web.
    func testAChoiceWaitsAsACardNotAsAReply() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.chat(with: "docs")
        app.element("question.ask-docs-1").waitToAppear()
        XCTAssertFalse(app.element("composer.replyTo").exists, "Chat's composer does not reply to a choice")
        app.viewSwitch("Expanded").tap()
        let needs = app.element("agent.needsYou").waitToAppear()
        XCTAssertTrue(needs.descendants(matching: .any)["question.ask-docs-1"].appears(within: 5))
        XCTAssertFalse(app.element("composer.replyTo").isHittable, "Nor does Expanded's")
    }

    /// Expanded lists a plain question with the rest that need you; its
    /// composer sends plain messages until the question's Reply attaches it,
    /// and the answer settles it in Chat.
    func testExpandedAnswersAnOpenQuestionByItsReply() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.openAgent("infra")
        let field = app.visibleComposer()
        func shown(_ id: String) -> XCUIElement {
            let query = app.descendants(matching: .any).matching(identifier: id)
            let found = NSPredicate { _, _ in query.allElementsBoundByIndex.contains { $0.isHittable } }
            _ = UIWait.wait(for: [XCTNSPredicateExpectation(predicate: found, object: nil)], 10)
            return query.allElementsBoundByIndex.first { $0.isHittable } ?? query.firstMatch
        }
        let pinned = app.element("agent.needsYou").waitToAppear()
        let attached = app.descendants(matching: .any).matching(identifier: "composer.replyTo")
        XCTAssertFalse(attached.allElementsBoundByIndex.contains { $0.isHittable }, "Nothing is attached by default")
        pinned.buttons["question.reply"].tap()
        XCTAssertTrue(shown("composer.replyTo").isHittable, "Reply attaches the question")
        field.typeText("Yes, after nine")
        shown("composer.send").tap()
        let gone = NSPredicate { _, _ in !attached.allElementsBoundByIndex.contains { $0.isHittable } }
        XCTAssertEqual(UIWait.wait(for: [XCTNSPredicateExpectation(predicate: gone, object: nil)], 10), .completed)
        app.viewSwitch("Simplified").tap()
        app.bubble("Yes, after nine").waitToAppear(10)
        app.element("question.ask-infra-1").waitToDisappear(10)
    }

    /// Long-press Reply links your next message to that one.
    func testReplyFromTheMenuLinksTheMessage() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.bubble("Slice 2 is the conversation view").waitToAppear().press(forDuration: 1)
        app.buttons["Select text"].waitToAppear()
        app.buttons["Reply"].tap()
        app.element("composer.replyTo").waitToAppear()
        app.keyboards.firstMatch.waitToAppear()
        app.textViews["composer.text"].typeText("Tomorrow")
        app.buttons["composer.send"].tap()
        app.bubble("Tomorrow").waitToAppear(10)
        app.element("composer.replyTo").waitToDisappear()
    }

    /// The web's read rule: an unread message counts until half of it has
    /// been on screen; then the switcher's count drops.
    func testSeeingAMessageMarksItRead() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.buttons["chat.switcher"].waitToAppear().tap()
        let infra = app.buttons["switcher.infra"].waitToAppear()
        XCTAssertTrue(infra.label.contains("unread"), "Infra's notice is unread: \(infra.label)")
        infra.tap()
        app.bubble("Relay staging is up").waitToAppear()
        app.buttons["chat.switcher"].tap()
        let read = NSPredicate(format: "NOT (label CONTAINS 'unread')")
        XCTAssertEqual(
            UIWait.wait(for: [XCTNSPredicateExpectation(predicate: read, object: app.buttons["switcher.infra"])], 5),
            .completed, "Seen, it is read: \(app.buttons["switcher.infra"].label)")
    }

    /// Older work loads above on request, and the row the reader was on stays
    /// where it was (#986). The fixture's backend has 135 turns: 100 open.
    func testLoadOlderKeepsTheRowInView() {
        let app = XCUIApplication.fixtures(extra: ["-longWork"])
        app.launch()
        app.tab("Agents")
        app.openAgent("backend")
        app.viewSwitch("Simplified").waitToAppear()
        let older = app.buttons["agent.older"]
        // Clear of the view switch, not only hittable: XCUI calls a control
        // half under the top bar hittable, and a tap there lands on the
        // switch (#1060).
        let bar = app.buttons["view.expanded"]
        func clear() -> Bool { older.exists && older.isHittable && older.frame.minY >= bar.frame.maxY }
        for _ in 0..<40 where !clear() { app.swipeDown(velocity: .fast) }
        XCTAssertTrue(clear(), "Load older is at the top of the tree, below the view switch")
        // The oldest of the 100 loaded, the first row under the control.
        let row = app.bubble("Earlier step 35").waitToAppear()
        XCTAssertFalse(app.bubble("Earlier step 34").exists, "Only the newest 100 load first")
        let top = row.waitToRest().frame.minY
        older.tap()
        // The last page: nothing older is left.
        older.waitToDisappear()
        // Let any settle finish before measuring.
        row.waitToRest()
        XCTAssertEqual(row.frame.minY, top, accuracy: 2, "The row in view stays put when older work loads above it")
        app.swipeDown()
        app.bubble("Earlier step 34").waitToAppear()
    }

    func testAnOfflineAgentGetsYourMessageWhenItIsBack() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.openAgent("reviewer")
        app.viewSwitch("Simplified").waitToAppear().tap()
        XCTAssertTrue(app.buttons["chat.switcher"].waitToAppear().label.localizedCaseInsensitiveContains("reviewer"))
        let field = app.textViews["composer.text"].waitToAppear()
        field.tap()
        field.typeText("Are you there?")
        // The daemon holds it until the agent is back.
        app.element("composer.waits").waitToAppear()
        app.buttons["composer.send"].tap()
        app.bubble("Are you there?").waitToAppear()
    }

    /// A long reply shows in full: the daemon sends its text (v0.22.0).
    func testALongReplyShowsInFull() {
        let app = XCUIApplication.fixtures()
        app.launch()
        let end = app.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS 'Nothing else is blocked'")).firstMatch
        end.waitToAppear()
        XCTAssertFalse(app.buttons["item.showAll"].exists, "Nothing to pull")
    }

    /// From a daemon that sends only the excerpt, a cut reply offers Show
    /// all, which pulls the rest by id, in place.
    func testACutReplyShowsAllOnTap() {
        let app = XCUIApplication.fixtures(extra: ["-excerptOnly"])
        app.launch()
        let end = app.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS 'Nothing else is blocked'")).firstMatch
        let showAll = app.buttons["item.showAll"].firstMatch.waitToAppear()
        XCTAssertFalse(end.exists, "Cut to the daemon's excerpt")
        showAll.tap()
        end.waitToAppear(10)
    }

    // MARK: Stickiness and jump

    /// At the largest text, with the keyboard up, Send and Attach grow with
    /// their glyphs: each control holds its glyph (a square frame) and sits
    /// whole above the keyboard, and the field keeps at least a third of the
    /// width (#936).
    func testAtTheLargestTextTheComposerControlsHoldTheirGlyphs() {
        let app = XCUIApplication.fixtures(textSize: "UICTContentSizeCategoryAccessibilityXXXL")
        app.launch()
        let field = app.textViews["composer.text"].waitToAppear()
        field.tap()
        field.typeText("Ship it after the docs")
        let keyboard = app.keyboards.firstMatch.waitToAppear()
        for id in ["composer.send", "composer.attach"] {
            let control = app.buttons[id].waitToAppear()
            XCTAssertEqual(control.frame.height, control.frame.width, accuracy: 3, "\(id) holds its glyph: \(control.frame)")
            XCTAssertGreaterThan(control.frame.height, 60, "\(id) grew with the text")
            XCTAssertLessThanOrEqual(control.frame.maxY, keyboard.frame.minY, "\(id) sits whole above the keyboard")
        }
        XCTAssertGreaterThanOrEqual(field.frame.width, app.frame.width / 3, "The field keeps room to write")
    }

    /// At the largest text the thread rests at its end (the newest turn's
    /// done card) just above the composer, never past it with a blank band (#1002).
    func testAtTheLargestTextTheThreadRestsAtItsEnd() {
        let app = XCUIApplication.fixtures(textSize: "UICTContentSizeCategoryAccessibilityXXXL")
        app.launch()
        let field = app.textViews["composer.text"].waitToAppear()
        let newest = app.threadEnd()
        app.assertRestsAtEnd(newest, above: field, "on opening")
    }

    /// The keyboard shows and hides without the thread leaving its end, at
    /// either size.
    func testTheKeyboardShowsAndHidesWithTheThreadAtItsEnd() {
        for size in ["UICTContentSizeCategoryL", "UICTContentSizeCategoryAccessibilityXXXL"] {
            let app = XCUIApplication.fixtures(textSize: size)
            app.launch()
            let field = app.textViews["composer.text"].waitToAppear()
            let newest = app.threadEnd()
            app.assertRestsAtEnd(newest, above: field, "on opening at \(size)")
            field.tap()
            app.keyboards.firstMatch.waitToAppear()
            app.assertRestsAtEnd(newest, above: field, "with the keyboard up at \(size)")
            // A tap on the thread puts the keyboard away without scrolling it.
            app.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.25)).tap()
            app.keyboards.firstMatch.waitToDisappear()
            app.assertRestsAtEnd(newest, above: field, "with the keyboard down at \(size)")
            app.terminate()
        }
    }

    /// A flick past the end bounces back by itself and rests at the end.
    func testAFlickPastTheEndSettlesAtTheEnd() {
        let app = XCUIApplication.fixtures()
        app.launch()
        let field = app.textViews["composer.text"].waitToAppear()
        let newest = app.threadEnd()
        app.assertRestsAtEnd(newest, above: field, "on opening")
        app.scrollViews.firstMatch.swipeUp(velocity: .fast)
        app.assertRestsAtEnd(newest, above: field, "after the flick")
        XCTAssertFalse(app.buttons["conversation.jump"].exists, "No jump button at the end")
    }

    /// At the end, a message that grows keeps the thread on its newest
    /// line: Show all on the newest reply, cut to its excerpt, at the
    /// default and the largest text (#845, as the web's #843).
    func testShowAllAtTheEndKeepsTheThreadAtItsEnd() {
        for size in [nil, "UICTContentSizeCategoryAccessibilityXXXL"] {
            let app = XCUIApplication.fixtures(textSize: size, extra: ["-excerptOnly", "-longNewest"])
            app.launch()
            let field = app.textViews["composer.text"].waitToAppear()
            app.bubble("Rollout note 1:").waitToAppear()
            // Cut, the row ends at its Show all: the lowest one, as every
            // reply is cut here.
            let more = app.buttons.matching(identifier: "item.showAll").allElementsBoundByIndex.filter(\.isHittable)
                .max { $0.frame.maxY < $1.frame.maxY }
            guard let more else { return XCTFail("Show all on the newest reply") }
            app.assertRestsAtEnd(more, above: field, "cut, on opening")
            more.tap()
            let whole = app.bubble("That is the whole rollout.").waitToAppear(10)
            app.assertRestsAtEnd(whole, above: field, "after Show all")
            XCTAssertFalse(app.buttons["conversation.jump"].exists, "Still at the end: nothing to jump to")
            app.terminate()
        }
    }

    /// Scrolled up, a reply that arrives does not move the rows being read.
    func testAReplyWhileScrolledUpLeavesTheReaderInPlace() {
        let app = XCUIApplication.fixtures(extra: ["-trickle", "-speechAudit"])
        app.launch()
        app.textViews["composer.text"].waitToAppear()
        app.bubble("Slice 2 is the conversation view").waitToAppear()
        // The notes start on the cue, after the scroll (#1352).
        app.swipeDown()
        app.swipeDown()
        let jump = app.buttons["conversation.jump"].waitToAppear()
        app.list("thread").waitForRowsToRest()
        let row = app.staticTexts.allElementsBoundByIndex.first { $0.isHittable && $0.frame.minY > 200 && $0.frame.height > 30 }
        guard let row else { return XCTFail("A row in view") }
        // Held by its words, not its place in the list: the jump button's
        // count adds a text ahead of it, and an index then names another row.
        let reading = app.staticTexts[row.label]
        let before = reading.frame
        app.cueFixtures()
        let counted = NSPredicate(format: "value CONTAINS 'new'")
        // Once every note has landed and the rows have come to rest, the row
        // being read is where it was, looked at once.
        // Six notes a second and a half apart: about 9 s of the 20.
        let all = NSPredicate(format: "value == '6 new'")
        XCTAssertEqual(UIWait.wait(for: [XCTNSPredicateExpectation(predicate: all, object: jump)], 20, "all six notes"), .completed)
        app.list("thread").waitForRowsToRest()
        XCTAssertEqual(reading.frame.minY, before.minY, accuracy: 1, "The row being read stays where it was")
    }

    /// The thread never leaves the screen while you write a long draft, send
    /// it, and the reply lands: each grew the composer or the thread, and the
    /// scroll went past the end of it, so the screen showed nothing (TestFlight 37).
    func testTheThreadStaysOnScreenThroughADraftASendAndAReply() {
        threadStaysOnScreen(agent: nil)
    }

    /// The same on a short thread, where the blank lasted until the next scroll.
    func testAShortThreadStaysOnScreenThroughADraftASendAndAReply() {
        threadStaysOnScreen(agent: "web")
    }

    /// A thread shorter than the screen sits at the bottom, its newest row
    /// by the composer, as Messages does: no empty band above the composer.
    func testAShortThreadSitsByTheComposer() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.chat(with: "backend")
        let field = app.textViews["composer.text"].waitToAppear()
        let approval = app.element("question.ask-backend-1").waitToAppear()
        app.assertRestsAtEnd(approval, above: field, "on a short thread")
    }

    /// At the largest text, the newest message is taller than the room the
    /// keyboard leaves: the thread still follows to its end. The jump button
    /// once took room from the bar and moved the thread off its end, round
    /// and round.
    func testAtTheLargestTextTheKeyboardKeepsTheThreadAtItsEnd() {
        let app = XCUIApplication.fixtures(textSize: "UICTContentSizeCategoryAccessibilityXXXL")
        app.launch()
        let field = app.textViews["composer.text"].waitToAppear()
        app.bubble("Slice 2 is the conversation view").waitToAppear()
        XCTAssertFalse(app.buttons["conversation.jump"].exists, "Opens at its end")
        field.tap()
        app.keyboards.firstMatch.waitToAppear().waitToRest()
        // Once the keyboard and the composer riding it have come to rest, the
        // thread is still at its end: no jump button, looked for once.
        field.waitToRest()
        XCTAssertFalse(app.buttons["conversation.jump"].exists, "Still at its end with the keyboard up")
        app.assertRowsShown(above: field, "with the keyboard up")
    }

    /// At the largest text, a thread whose last row is an approval opens at
    /// its end: the card's actions are in view above the composer. A long
    /// thread scrolled up has its jump button clear of the composer, never on it.
    func testAtTheLargestTextAnApprovalOpensWithItsActionsInView() {
        let app = XCUIApplication.fixtures(textSize: "UICTContentSizeCategoryAccessibilityXXXL")
        app.launch()
        app.chat(with: "backend")
        let field = app.textViews["composer.text"].waitToAppear()
        let allow = app.buttons["question.allow"].waitToAppear()
        let more = app.buttons["question.more"]
        let inView = NSPredicate { _, _ in
            allow.isHittable && allow.frame.maxY <= field.frame.minY && more.exists && more.frame.maxY <= field.frame.minY
        }
        XCTAssertEqual(
            UIWait.wait(for: [XCTNSPredicateExpectation(predicate: inView, object: nil)], 10, "Allow and More above the composer"),
            .completed,
            "Allow and More in view")
        XCTAssertFalse(app.buttons["conversation.jump"].exists, "Opened at its end")

        // That thread fits now the card takes a third; a longer one scrolls.
        app.chat(with: "orchestrator")
        app.swipeDown()
        let jump = app.buttons["conversation.jump"].waitToAppear()
        XCTAssertLessThanOrEqual(jump.frame.maxY, field.frame.minY - 4, "The jump button sits clear above the composer")
    }

    private func threadStaysOnScreen(agent: String?) {
        let app = XCUIApplication.fixtures()
        app.launch()
        if let agent { app.chat(with: agent) }
        let field = app.textViews["composer.text"].waitToAppear()
        let newest = app.bubble(agent == nil ? "Slice 2 is the conversation view" : "Yes, ship it.").waitToAppear()
        let landed = NSPredicate { _, _ in newest.isHittable && newest.frame.maxY <= field.frame.minY }
        XCTAssertEqual(
            UIWait.wait(for: [XCTNSPredicateExpectation(predicate: landed, object: nil)], 10, "the newest above the composer"), .completed,
            "Opened at the newest")
        app.assertRowsShown(above: field, "on opening")

        field.tap()
        app.keyboards.firstMatch.waitToAppear()
        app.assertRowsShown(above: field, "with the keyboard up")
        let words = [
            "Here is a long draft ", "that wraps onto ", "several lines, ", "so the composer grows ", "taller with each ",
            "line I add to it",
        ]
        for (index, chunk) in words.enumerated() {
            field.typeText(chunk)
            app.assertRowsShown(above: field, "after draft chunk \(index + 1)")
        }

        app.buttons["composer.send"].tap()
        let reply = app.bubble("Got it. Looking now")
        // Each look checks the rows too, as the send and its reply land.
        let landing = UIWait.until(10, "the reply", poll: 0) {
            app.assertRowsShown(above: field, "while the send and its reply land")
            return reply.exists
        }
        XCTAssertTrue(landing.held, "The reply landed")
        app.assertRowsShown(above: field, "with the reply in")
    }

    func testALongThreadOpensAtItsNewestMessage() {
        let app = XCUIApplication.fixtures()
        app.launch()
        let field = app.textViews["composer.text"].waitToAppear()
        let newest = app.bubble("Slice 2 is the conversation view").waitToAppear()
        let visible = NSPredicate { _, _ in newest.isHittable && newest.frame.maxY <= field.frame.minY }
        XCTAssertEqual(
            UIWait.wait(for: [XCTNSPredicateExpectation(predicate: visible, object: nil)], 10, "the newest above the composer"), .completed,
            "Opened at the newest")
        XCTAssertFalse(app.buttons["conversation.jump"].exists, "At the newest message there is nothing to jump to")
    }

    /// At the bottom, the thread follows what arrives: the newest stays in
    /// view and no jump button counts it.
    func testAtTheBottomTheThreadFollowsNewMessages() {
        let app = XCUIApplication.fixtures(extra: ["-trickle", "-speechAudit"])
        app.launch()
        let field = app.textViews["composer.text"].waitToAppear()
        app.cueFixtures()
        let last = app.bubble("Progress note 6 of 6.").waitToAppear(20)
        let visible = NSPredicate { _, _ in last.isHittable && last.frame.maxY <= field.frame.minY }
        // Scaled: on CI one look took 4 s while the notes landed, and an
        // unscaled 5 s ran out with the thread already right (#1359).
        XCTAssertEqual(
            UIWait.wait(for: [XCTNSPredicateExpectation(predicate: visible, object: nil)], 5, "the last note above the composer"),
            .completed,
            "Followed to the last note")
        // Followed, so nothing unseen: once the last arrival has come to rest,
        // no jump button, looked for once.
        last.waitToRest()
        XCTAssertFalse(app.buttons["conversation.jump"].exists, "At the bottom there is nothing to jump to")
    }

    /// Scrolled up, the thread keeps your place, and the jump button counts
    /// what arrived; a tap returns to the newest.
    func testScrolledUpTheJumpButtonCountsWhatArrived() {
        let app = XCUIApplication.fixtures(extra: ["-trickle", "-speechAudit"])
        app.launch()
        let field = app.textViews["composer.text"].waitToAppear()
        app.bubble("Slice 2 is the conversation view").waitToAppear()
        // The notes start on the cue, after the scroll (#1352).
        app.swipeDown()
        app.swipeDown()
        let jump = app.buttons["conversation.jump"].waitToAppear()
        app.cueFixtures()
        let counted = NSPredicate(format: "value CONTAINS 'new'")
        XCTAssertEqual(
            UIWait.wait(for: [XCTNSPredicateExpectation(predicate: counted, object: jump)], 15), .completed,
            "Arrivals while scrolled up are counted: \(String(describing: jump.value))")
        jump.tap()
        jump.waitToDisappear(15)
        let newest = app.bubble("Progress note").firstMatch
        XCTAssertTrue(newest.appears(within: 5) && newest.frame.maxY <= field.frame.minY)
    }

    func testAJumpButtonReturnsToTheNewestMessage() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.textViews["composer.text"].waitToAppear()
        app.swipeDown()
        app.swipeDown()
        app.buttons["conversation.jump"].waitToAppear().tap()
        app.buttons["conversation.jump"].waitToDisappear(15)
        // No dismissed state: scrolling up again brings it back.
        app.swipeDown()
        app.swipeDown()
        app.buttons["conversation.jump"].waitToAppear().tap()
        app.buttons["conversation.jump"].waitToDisappear(15)
    }

    // MARK: Keyboard

    func testTheKeyboardGoesAwayFromTheChat() {
        let app = XCUIApplication.fixtures()
        app.launch()
        let field = app.textViews["composer.text"].waitToAppear()
        let keyboard = app.keyboards.firstMatch
        field.tap()
        keyboard.waitToAppear()
        // A drag down the thread into the keyboard takes it away, as in Messages.
        app.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.3))
            .press(forDuration: 0.05, thenDragTo: app.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.97)))
        keyboard.waitToDisappear()
        // So does a tap on the thread.
        field.tap()
        keyboard.waitToAppear()
        app.bubble("Slice 2 is the conversation view").tap()
        keyboard.waitToDisappear()
    }

    func testALongMessageStaysAboveTheKeyboard() {
        let app = XCUIApplication.fixtures()
        app.launch()
        let field = app.textViews["composer.text"].waitToAppear()
        field.tap()
        field.typeText((1...12).map { "Line \($0) of a long message" }.joined(separator: "\n"))
        let keyboard = app.keyboards.firstMatch.waitToAppear()
        XCTAssertLessThanOrEqual(field.frame.maxY, keyboard.frame.minY + 1, "The field sits above the keyboard")
    }

    // MARK: Agents and machines

    /// An agent's work as a tree: each call with its state, a failure with
    /// its error, a running subagent open with its own calls, a finished one
    /// folded until tapped.
    func testAnAgentShowsItsWorkAsATree() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.openAgent("backend")
        let running = app.buttons["call.tc-race"].waitToAppear(10)
        XCTAssertTrue(running.label.contains("running"), "A running subagent says so: \(running.label)")
        // Running, it starts open, its own calls in view.
        XCTAssertTrue(app.buttons["call.tc-race-2"].waitToAppear().label.contains("running"))
        let failed = app.buttons["call.tc-test"]
        XCTAssertTrue(app.reveal(failed, in: app.list("work"), swipes: 0).label.contains("failed"), "\(failed.label)")
        app.staticTexts["FAIL state 0.412s: TestImportTwice"].waitToAppear()
        // Finished, it is folded; a tap opens its calls and its answer.
        let review = app.buttons["call.tc-review"]
        XCTAssertFalse(app.buttons["call.tc-r1"].exists)
        // Clear of the header and of Needs you, pinned over the work's end: a
        // row whose middle sits in the card's bottom padding reads hittable,
        // so the tap isn't scrolled to it and the card takes it (#1164).
        app.reveal(review, in: app.list("work")).tap()
        app.buttons["call.tc-r1"].waitToAppear()
        // Unfolding the earlier calls above it keeps it open: rows go by id.
        app.reveal(app.buttons["calls.earlier"].firstMatch, in: app.list("work")).tap()
        app.buttons["call.tc-plan"].waitToAppear()
        XCTAssertTrue(app.buttons["call.tc-r1"].exists, "The opened subagent is still open after the earlier calls unfold")
        app.buttons["agent.info"].tap()
        app.element("info.machine").waitToAppear()
    }

    /// Reveal drags only in the part of the list you can see. Here the
    /// approval pinned under Needs you sits over the work's lower part, where
    /// a drag moves nothing; a row above the bar still comes into view (#1244).
    func testRevealScrollsTheWorkPastAPinnedApproval() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.openAgent("backend")
        app.buttons["call.tc-race"].waitToAppear(10)
        app.buttons["call.tc-review"].tap()
        app.buttons["call.tc-r1"].waitToAppear()
        // The failure's state: the card under the old drag point, 70% down
        // the screen, and the row above the bar.
        let card = app.element("agent.needsYou").frame
        XCTAssertTrue(card.minY...card.maxY ~= app.frame.height * 0.7, "The card \(card) is under the old drag point")
        // The row wholly over the bar, so a tap on it lands on the bar. The
        // setup drags between the bar and the card, where the work scrolls.
        let earlier = app.buttons["calls.earlier"].firstMatch
        let bar = app.navigationBars.firstMatch.frame
        let start = app.coordinate(withNormalizedOffset: .zero).withOffset(CGVector(dx: app.frame.midX, dy: (bar.maxY + card.minY) / 2))
        for _ in 0..<4 where earlier.frame.maxY > bar.maxY {
            start.press(forDuration: 0.1, thenDragTo: start.withOffset(CGVector(dx: 0, dy: -60)))
        }
        XCTAssertLessThanOrEqual(earlier.frame.maxY, bar.maxY, "The row is over the bar \(bar): \(earlier.frame)")
        // Revealed means between the bar and the card: a tap's own scroll
        // can't be relied on, since a row over the bar reads hittable and
        // the bar takes the tap.
        let row = app.reveal(earlier, in: app.list("work")).frame
        XCTAssertTrue(row.minY >= bar.maxY && row.maxY <= card.minY, "The row \(row) is between the bar \(bar) and the card \(card)")
        earlier.tap()
        app.buttons["call.tc-plan"].waitToAppear()
    }

    /// Both tabs stay on screen and in the accessibility tree however the
    /// thread scrolls: at the largest size one swipe used to collapse the
    /// bar to Chat alone (#1180).
    func testBothTabsStayAsTheThreadScrolls() {
        let app = XCUIApplication.fixtures(textSize: "UICTContentSizeCategoryAccessibilityXXXL")
        app.launch()
        app.textViews["composer.text"].waitToAppear()
        for _ in 0..<3 { app.swipeUp() }
        for _ in 0..<2 { app.swipeDown() }
        let agents = app.tabBars.buttons["Agents"]
        XCTAssertTrue(agents.exists && agents.isHittable, "Agents left the tab bar")
        XCTAssertNotEqual(app.tabBars.buttons["Chat"].value as? String, "Collapsed")
        agents.tap()
        app.navigationBars["Agents"].waitToAppear()
    }

    /// What a reader opened in a row is the thread's, not the row's: a row
    /// pushed out of the newest rows, which are drawn whole, into the lazy
    /// ones is rebuilt, and keeps its unfolded calls, its opened subagent
    /// and its open sheet (#1007). With -seamWork the tool-call turn is the
    /// first of the newest rows, and reading its plan call lands a turn.
    func testWhatYouOpenedInARowStaysOpenAsItLeavesTheNewestRows() {
        let app = XCUIApplication.fixtures(extra: ["-seamWork", "-speechAudit"])
        app.launch()
        app.tab("Agents")
        app.openAgent("backend")
        app.staticTexts["Later step 27"].waitToAppear(10)
        func reads() -> Int { app.trace.components(separatedBy: "Work read").count - 1 }
        app.reveal(app.buttons["calls.earlier"].firstMatch, in: app.list("work")).tap()
        app.reveal(app.buttons["call.tc-review"], in: app.list("work")).tap()
        app.buttons["call.tc-r1"].waitToAppear()
        let before = reads()
        app.reveal(app.buttons["call.tc-plan"], in: app.list("work")).tap()
        app.element("tool.sheet").waitToAppear()
        // The turn it lands, out of sight under the sheet, pushes the row out
        // of the newest rows once the work is read again: wait for that read.
        let reread = UIWait.until(5, "the work read again under the sheet") { reads() > before }
        XCTAssertTrue(reread.held, "The work was not read again after the turn landed: \(app.trace)")
        XCTAssertTrue(app.element("tool.sheet").exists, "The sheet stays open as its row leaves the newest rows")
        app.closeSheet()
        XCTAssertTrue(app.buttons["call.tc-r1"].waitToAppear().exists, "The opened subagent is still open")
        XCTAssertTrue(app.buttons["call.tc-plan"].exists, "The unfolded calls are still unfolded")
        let landed = app.staticTexts.matching(NSPredicate(format: "label CONTAINS 'the import runs clean'")).firstMatch
        for _ in 0..<12 where !landed.exists { app.swipeUp() }
        XCTAssertTrue(landed.exists, "The turn landed while the sheet was up")
    }

    /// A tap on a tool call shows what it did: an edit as its diff, a failed
    /// command with its output and exit status, a search with its hits, a
    /// running command as running. A call whose result isn't recorded shows
    /// the input it was given.
    func testATapOnAToolCallShowsWhatItDid() {
        let app = XCUIApplication.fixtures(extra: ["-speechAudit"])
        app.launch()
        app.tab("Agents")
        app.openAgent("backend")
        app.buttons["call.tc-race"].waitToAppear(10)

        app.reveal(app.buttons["call.tc-edit"], in: app.list("work")).tap()
        app.element("tool.diff").waitToAppear()
        let counts = app.descendants(matching: .any)["state/session_bindings.go, 3 added, 2 removed"]
        XCTAssertTrue(counts.exists, "The file and its counts")
        let removed = app.descendants(matching: .any).matching(NSPredicate(format: "label BEGINSWITH 'Removed: '"))
        XCTAssertTrue(removed.firstMatch.exists, "A removed line reads as removed")
        app.closeSheet()

        app.reveal(app.buttons["call.tc-test"], in: app.list("work")).tap()
        XCTAssertEqual(app.element("tool.exit").waitToAppear().label, "Exit 1")
        XCTAssertTrue(app.staticTexts["tool.output"].label.contains("second import added 3 rows"))
        XCTAssertTrue(app.staticTexts["tool.command"].label.hasPrefix("$ go test ./state/"))
        app.closeSheet()

        app.reveal(app.buttons["call.tc-fix"], in: app.list("work")).tap()
        app.element("tool.unavailable").waitToAppear()
        let input = app.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS 'state/import.go'"))
        XCTAssertTrue(input.firstMatch.exists, "Its input")
        app.closeSheet()

        // A subagent's call, once its run is unfolded.
        app.reveal(app.buttons["call.tc-review"], in: app.list("work")).tap()
        // A tap that once left the run folded on CI (#1384): the trace says
        // whether the row's action ran, what it stored, and whether it drew.
        let unfolded = app.buttons["call.tc-r2"]
        XCTAssertTrue(unfolded.appears(within: 5), "The subagent's run did not unfold; \(app.trace)")
        app.reveal(unfolded, in: app.list("work")).tap()
        XCTAssertTrue(app.element("tool.hits").waitToAppear().exists)
        let hit = app.descendants(matching: .any).matching(NSPredicate(format: "label BEGINSWITH 'state/migrate.go:212'"))
        XCTAssertTrue(hit.firstMatch.exists, "A hit names its file and line")
        app.closeSheet()
    }

    /// An agent's row names its runtime as a person reads it, never the
    /// daemon's id; one the app does not know shows as it came.
    func testAgentRowsNameTheirRuntime() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        XCTAssertTrue(
            app.reveal(app.buttons["peer.backend"], in: app.list("agents")).label.contains("Claude Code"), app.buttons["peer.backend"].label
        )
        XCTAssertTrue(app.reveal(app.buttons["peer.web"], in: app.list("agents")).label.contains("Codex"), app.buttons["peer.web"].label)
        XCTAssertFalse(app.buttons["peer.backend"].label.contains("claude-code"), "Never the raw id")
    }

    /// An agent opened from Agents shows its work, Expanded; Simplified
    /// opens its conversation in Chat.
    func testSimplifiedOnAnAgentOpensItsChat() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.openAgent("web")
        XCTAssertTrue(app.viewSwitch("Expanded").waitToAppear().isSelected, "An agent opens Expanded")
        app.viewSwitch("Simplified").tap()
        XCTAssertTrue(app.buttons["chat.switcher"].waitToAppear().label.localizedCaseInsensitiveContains("web"))
        app.bubble("Yes, ship it.").waitToAppear()
        XCTAssertTrue(app.viewSwitch("Simplified").isSelected, "Chat is the Simplified view")
    }

    /// Chat opens Simplified; Expanded opens the same agent's work on the
    /// Agents tab, and Simplified there comes back.
    func testExpandedInChatOpensTheAgentsWork() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.chat(with: "backend")
        XCTAssertTrue(app.viewSwitch("Simplified").waitToAppear().isSelected, "Chat opens Simplified")
        app.viewSwitch("Expanded").tap()
        app.buttons["call.tc-race"].waitToAppear()
        XCTAssertTrue(app.tabBars.buttons["Agents"].isSelected, "The work opens on the Agents tab")
        XCTAssertTrue(app.viewSwitch("Expanded").isSelected)
        app.viewSwitch("Simplified").tap()
        XCTAssertTrue(app.buttons["chat.switcher"].waitToAppear().label.localizedCaseInsensitiveContains("backend"))
    }

    /// Expanded has Chat's composer: a send goes to that agent, and shows
    /// in its conversation.
    func testExpandedSendsToTheAgent() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.openAgent("backend")
        let field = app.visibleComposer()
        field.tap()
        field.typeText("Run the race tests again")
        app.buttons.matching(identifier: "composer.send").allElementsBoundByIndex.first { $0.isHittable }?.tap()
        let cleared = NSPredicate(format: "value == '' OR value == nil OR placeholderValue == value")
        XCTAssertEqual(UIWait.wait(for: [XCTNSPredicateExpectation(predicate: cleared, object: field)], 5), .completed)
        app.viewSwitch("Simplified").tap()
        XCTAssertTrue(app.buttons["chat.switcher"].waitToAppear().label.localizedCaseInsensitiveContains("backend"))
        app.bubble("Run the race tests again").waitToAppear()
    }

    /// Expanded keeps its newest work in view above the composer as the
    /// keyboard shows and hides, at either size: the gap under the newest
    /// row is the one it has at its end.
    func testExpandedKeepsItsNewestWorkInViewWithTheKeyboard() {
        for size in ["UICTContentSizeCategoryL", "UICTContentSizeCategoryAccessibilityXXXL"] {
            let app = XCUIApplication.fixtures(textSize: size)
            app.launch()
            app.tab("Agents")
            app.openAgent("backend")
            let field = app.visibleComposer()
            let newest = app.bubble("Building the state package").waitToAppear()
            // The bar starts at the approval waiting above the composer, and
            // while you type, at the composer (the cards step aside).
            let needs = app.element("agent.needsYou")
            func gap() -> CGFloat { (needs.exists ? needs.frame.minY : app.composerTop(field)) - newest.frame.maxY }
            // To the half point: a gap that moves less than that has come to rest.
            func settled() -> CGFloat {
                let rest = UIWait.steady(3, "the gap at \(size) to settle") { (gap() * 2).rounded() / 2 }
                XCTAssertTrue(
                    rest.outcome.held,
                    "The gap at \(size) did not settle (\(rest.outcome)): \(rest.previous ?? .nan) then \(rest.last ?? .nan)")
                return rest.last ?? gap()
            }
            let opening = settled()
            // At its end: a flick toward newer has nowhere to go.
            app.swipeUp(velocity: .fast)
            XCTAssertEqual(settled(), opening, accuracy: 1, "Opens at its end at \(size)")
            XCTAssertGreaterThanOrEqual(opening, 0, "The newest row clears the composer at \(size)")
            field.tap()
            app.keyboards.firstMatch.waitToAppear()
            // Typing, the bar's top is the composer row, 2 pt inside it.
            XCTAssertEqual(settled(), opening, accuracy: needs.exists ? 1 : 3, "At its end with the keyboard up at \(size)")
            // A tap on the work ends editing; the run's text is not a row's
            // button, so nothing folds.
            newest.tap()
            app.keyboards.firstMatch.waitToDisappear()
            XCTAssertEqual(settled(), opening, accuracy: 1, "At its end with the keyboard down at \(size)")
            app.terminate()
        }
    }

    /// Under the last message of an agent's turn, one line says what the
    /// turn did, in the web's words; a finished one carries the time.
    func testATurnLineSaysWhatTheTurnDid() {
        let app = XCUIApplication.fixtures()
        app.launch()
        let finished = app.buttons["turn.line"].waitToAppear()
        XCTAssertTrue(finished.label.hasPrefix("Worked 3m · 3 tools · 1 subagent · "), finished.label)
        // The chevron is drawn, not read: VoiceOver said "Forward" for it.
        // XCUITest leaves a symbol's name out of a label, so the trace it
        // leaves is the space before it.
        XCTAssertFalse(finished.label.hasSuffix(" "), "No chevron in the label: [\(finished.label)]")
        app.chat(with: "backend")
        app.element("question.ask-backend-1").waitToAppear()
        let running = app.buttons["turn.line"].waitToAppear()
        XCTAssertTrue(running.label.hasPrefix("Working 3m · 1 tool · 1 subagent"), running.label)
        XCTAssertFalse(running.label.contains(":"), "A running turn has no clock time yet: \(running.label)")
    }

    /// A finished turn that changed, tested or opened something shows its
    /// done card under its line: what it changed, its tests, its PR.
    func testAFinishedTurnShowsItsDoneCard() {
        let app = XCUIApplication.fixtures()
        app.launch()
        let card = app.element("turn.result").waitToAppear()
        XCTAssertTrue(card.label.contains("120 lines added, 34 removed, in 5 files"), card.label)
        // Spoken plain: the word joiners that keep `./...` whole aren't read.
        XCTAssertTrue(card.label.contains("Tests passed: go test -race ./..."), card.label)
        XCTAssertEqual(app.descendants(matching: .any)["turn.pr"].waitToAppear().label, "Pull request #1072")
        // A running turn has none yet.
        app.chat(with: "backend")
        app.element("question.ask-backend-1").waitToAppear()
        XCTAssertFalse(app.element("turn.result").exists, "A running turn has no done card")
    }

    /// Tapping a turn line opens the agent's Expanded view at that turn,
    /// whose header counts the same way.
    func testATurnLineOpensExpandedAtThatTurn() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.chat(with: "backend")
        app.element("question.ask-backend-1").waitToAppear()
        app.buttons["turn.line"].waitToAppear().tap()
        app.viewSwitch("Simplified").waitToAppear()
        let turn = app.element("turn.t5").waitToAppear()
        XCTAssertTrue(turn.isHittable, "Opens at the turn")
        XCTAssertTrue(turn.staticTexts["1 tool · 1 subagent"].exists, "Its header counts as Chat's line does")
        // A prompt's header reads its parts, not the dot between them.
        let prompt = app.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS 'typed in terminal'")).firstMatch
        XCTAssertTrue(prompt.appears(within: 5))
        XCTAssertFalse(prompt.label.contains("·"), "No dot read aloud: \(prompt.label)")
    }

    /// A turn the agent's timeline doesn't hold (no transcript here) opens
    /// its newest work instead, as the web does on a 404.
    func testATurnLineForATurnNotHeldOpensTheNewestWork() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.buttons["turn.line"].waitToAppear().tap()
        app.viewSwitch("Simplified").waitToAppear()
        XCTAssertFalse(app.buttons["Try again"].exists, "No error for a turn it doesn't hold")
    }

    /// Tool rows by name in words: an MCP tool names its server, a built-in
    /// tool none, and no row shows a raw mcp__server__tool.
    func testToolRowsNameToolsInWords() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.openAgent("backend")
        let notify = app.buttons["call.tc-notify"].waitToAppear()
        XCTAssertTrue(notify.label.hasPrefix("Notify peer, repowire,"), notify.label)
        XCTAssertTrue(app.buttons["call.tc-docs"].label.hasPrefix("Query docs, context7,"), app.buttons["call.tc-docs"].label)
        XCTAssertTrue(app.buttons["call.tc-fix"].label.hasPrefix("Edit, "), app.buttons["call.tc-fix"].label)
        XCTAssertFalse(app.staticTexts.containing(NSPredicate(format: "label CONTAINS 'mcp__'")).firstMatch.exists, "No raw MCP name")
    }

    /// Each row says where its agent runs; a tmux session's circle is its
    /// machine's own and says "local only".
    func testAgentsShowTheirMachineAndLocalOnlyCircles() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        let circle = app.reveal(app.element("circle.1@build-box").firstMatch, in: app.list("agents"))
        XCTAssertTrue(circle.label.contains("Session 1 on build-box"), "The local circle names its machine: \(circle.label)")
        XCTAssertTrue(circle.label.contains("local only"), "A tmux session's circle stays on its machine: \(circle.label)")
        let row = app.reveal(app.buttons["peer.gpu-runner"], in: app.list("agents"))
        XCTAssertTrue(row.label.contains("build-box"), "The row names its machine: \(row.label)")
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

    /// An agent opens by name even when its circle is folded: finding it
    /// never depends on how the list was left (a folded circle hid a row
    /// from every scroll, #1244).
    func testAnAgentInAFoldedCircleOpensByName() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        let backend = app.buttons["peer.backend"].waitToAppear()
        app.buttons["circle.repowire"].firstMatch.tap()
        backend.waitToDisappear()
        app.openAgent("backend")
        app.buttons["agent.info"].waitToAppear()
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
        app.reveal(app.buttons["peer.bench-claude-code"], in: app.list("agents")).waitToAppear(10)
    }

    /// An agent on another machine: the send goes to `peer_id@machine` and
    /// its answer lands in its chat.
    func testAnAgentOnAnotherMachineAnswersInItsChat() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.openAgent("gpu-runner")
        app.viewSwitch("Simplified").waitToAppear().tap()
        let field = app.textViews["composer.text"].waitToAppear()
        // The build box runs a version without remote_attachments: text only.
        XCTAssertFalse(app.buttons["composer.attach"].exists, "No Attach for a machine that can't take files")
        field.tap()
        field.typeText("How fast is the relay?")
        app.buttons["composer.send"].tap()
        app.bubble("How fast is the relay?").waitToAppear()
        app.bubble("Looking now").waitToAppear(10)
        XCTAssertFalse(app.element("conversation.retry").exists, "Sent to its address")
    }

    /// A send to another machine whose delivery is uncertain is accepted
    /// with a caveat (#1431, daemon #1415): the thread says so under the
    /// message and offers no retry, and keeps saying so once the daemon's
    /// record of the send replaces the outgoing row.
    func testAnUncertainSendToAnotherMachineSaysSoAndOffersNoRetry() {
        let app = XCUIApplication.fixtures(extra: ["-uncertainAcross"])
        app.launch()
        app.tab("Agents")
        app.openAgent("gpu-runner")
        app.viewSwitch("Simplified").waitToAppear().tap()
        let field = app.textViews["composer.text"].waitToAppear()
        field.tap()
        field.typeText("How fast is the relay?")
        app.buttons["composer.send"].tap()
        app.bubble("How fast is the relay?").waitToAppear()
        // The bubble reads as one element: the caveat is in its value, after the receipt.
        let uncertain = NSPredicate(format: "value CONTAINS 'is uncertain; do not resend'")
        let caveat = app.descendants(matching: .any).matching(uncertain).firstMatch
        XCTAssertTrue(caveat.appears(within: 5), "The send's caveat shows")
        app.element("outgoing").waitToDisappear(10)
        XCTAssertTrue(caveat.exists, "The caveat stays under the message once the daemon's record shows it")
        XCTAssertFalse(app.element("conversation.retry").exists, "Accepted: nothing to retry")
    }

    /// An agent on a machine whose descriptor carries `remote_attachments`
    /// (and home's too) is offered Attach, as one at home is (#1134).
    func testAnAgentOnAMachineThatTakesFilesOffersAttach() {
        let app = XCUIApplication.fixtures(extra: ["-remoteAttachments"])
        app.launch()
        app.tab("Agents")
        app.openAgent("gpu-runner")
        app.viewSwitch("Simplified").waitToAppear().tap()
        app.textViews["composer.text"].waitToAppear()
        XCTAssertTrue(app.buttons["composer.attach"].appears(within: 5), "Attach for a machine that takes files")
    }

    /// Expanded reads an agent's work again on its chat turns: the answer
    /// an agent on another machine gives lands in its Expanded view (#713).
    func testExpandedShowsAnAgentsNewTurn() {
        let app = XCUIApplication.fixtures()
        app.launch()
        app.tab("Agents")
        app.openAgent("gpu-runner")
        let field = app.visibleComposer()
        field.tap()
        field.typeText("How fast is the relay?")
        app.descendants(matching: .any).matching(identifier: "composer.send").allElementsBoundByIndex.first { $0.isHittable }?.tap()
        let answer = app.staticTexts.matching(NSPredicate(format: "label CONTAINS 'Benchmarks done'")).firstMatch
        XCTAssertTrue(answer.appears(within: 15), "The agent's new turn shows in Expanded")
    }

    /// A relay without the machine registry: nothing is on another machine,
    /// and a send goes to the agent's own id.
    func testWithoutTheRegistryEveryAgentIsLocal() {
        let app = XCUIApplication.fixtures(extra: ["-noMachines"])
        app.launch()
        app.tab("Agents")
        let row = app.reveal(app.buttons["peer.web"], in: app.list("agents"))
        XCTAssertFalse(row.label.contains("desk.local"), "No machine from the row's host: \(row.label)")
        XCTAssertFalse(app.buttons["peer.gpu-runner"].exists, "Another machine's agents load only once home is named")
        row.tap()
        app.viewSwitch("Simplified").waitToAppear().tap()
        let field = app.textViews["composer.text"].waitToAppear()
        field.tap()
        field.typeText("Local after all")
        app.buttons["composer.send"].tap()
        app.bubble("Local after all").waitToAppear()
        XCTAssertFalse(app.element("conversation.retry").appears(within: 3), "Sent to its own id")
    }

    /// An old daemon (no registry, no default_circle) still spawns where
    /// requests land, no circle named or sent.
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
        app.reveal(app.buttons["peer.bench-claude-code"], in: app.list("agents")).waitToAppear(10)
    }

    /// An agent on another machine home recorded no name for (daemon #829):
    /// "an agent on <machine>", never its id.
    func testANamelessAgentReadsAsAnAgentOnItsMachine() {
        let app = XCUIApplication.fixtures(extra: ["-namelessAgent"])
        app.launch()
        app.buttons["chat.switcher"].waitToAppear().tap()
        let named = app.buttons.matching(NSPredicate(format: "label CONTAINS 'an agent on spare-box'")).firstMatch
        app.reveal(named, in: app.list("switcher")).waitToAppear()
        XCTAssertFalse(app.buttons.matching(NSPredicate(format: "label CONTAINS 'p-old'")).firstMatch.exists, "Never its id")
    }
}

extension String {
    fileprivate func repeated(_ count: Int) -> String { String(repeating: self, count: count) }
}
