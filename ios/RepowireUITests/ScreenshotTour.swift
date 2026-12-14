import XCTest

/// Captures every screen in each design variant for the design review sheet
/// (`scripts/check.sh` exports these attachments). Names sort by variant,
/// then by screen, so the sheet lines variants up side by side.
@MainActor
final class ScreenshotTour: XCTestCase {
    private static let largest = "UICTContentSizeCategoryAccessibilityXXXL"
    private static let variants: [(name: String, appearance: String, textSize: String?)] = [
        ("light", "light", nil),
        ("dark", "dark", nil),
        ("light-largest", "light", largest),
        ("dark-largest", "dark", largest),
    ]

    func testTour() {
        // Four variants of every screen: past the suite's 300 s per-test allowance.
        executionTimeAllowance = 1200
        for variant in Self.variants {
            let onboarding = XCUIApplication.fixtures(onboarding: true, appearance: variant.appearance, textSize: variant.textSize)
            onboarding.launch()
            onboarding.buttons["onboarding.connect"].waitToAppear()
            capture(onboarding, variant.name, "1-onboarding")
            onboarding.terminate()

            let app = XCUIApplication.fixtures(appearance: variant.appearance, textSize: variant.textSize)
            app.launch()
            app.textViews["composer.text"].waitToAppear()
            capture(app, variant.name, "2-chat")

            // The tour captures; FlowTests asserts the keyboard. A simulator that
            // keeps its software keyboard down skips this one screen only.
            app.textViews["composer.text"].tap()
            if app.keyboards.firstMatch.appears(within: 5) {
                capture(app, variant.name, "3-chat-keyboard")
                // A drag down the thread puts the keyboard away.
                app.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.3))
                    .press(forDuration: 0.05, thenDragTo: app.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.97)))
                app.keyboards.firstMatch.waitToDisappear()
            } else {
                // A tap on the thread ends editing (the nav bar's middle is the switcher).
                app.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5)).tap()
            }

            app.buttons["chat.switcher"].tap()
            app.buttons["switcher.docs"].waitToAppear()
            capture(app, variant.name, "4-switcher")
            app.buttons["switcher.docs"].tap()
            app.element("question.ask-docs-1").waitToAppear()
            capture(app, variant.name, "5-chat-question")

            // Mail: your sends read Read, then Sent; a question with no options closes with Done.
            app.chat(with: "infra")
            app.element("question.ask-infra-1").waitToAppear()
            capture(app, variant.name, "5-chat-mail")

            app.chat(with: "backend")
            app.element("question.ask-backend-1").waitToAppear()
            capture(app, variant.name, "6-chat-approval")

            app.swipeDown()
            app.swipeDown()
            if app.buttons["conversation.jump"].appears(within: 3) { capture(app, variant.name, "7-chat-jump") }

            app.tab("Agents")
            app.reveal(app.buttons["peer.backend"], in: app.list("agents"))
            capture(app, variant.name, "8-agents")
            app.buttons["peer.backend"].tap()
            app.viewSwitch("Simplified").waitToAppear()
            capture(app, variant.name, "9-agent")
            // Its composer, with the keyboard up.
            app.visibleComposer().tap()
            if app.keyboards.firstMatch.appears(within: 5) {
                capture(app, variant.name, "9-agent-keyboard")
                app.bubble("Building the state package").tap()
                app.keyboards.firstMatch.waitToDisappear()
            }
            // A tool call's sheet: an edit's diff, then a failed command, with
            // the approval still waiting under Needs you.
            for (call, screen) in [("call.tc-edit", "9-agent-diff"), ("call.tc-test", "9-agent-command")] {
                app.reveal(app.buttons[call], in: app.list("work")).tap()
                app.element(call == "call.tc-edit" ? "tool.diff" : "tool.output").waitToAppear()
                capture(app, variant.name, screen)
                app.closeSheet()
            }
            // About: the agent's machine, folder, address and grants.
            app.buttons["agent.info"].tap()
            app.reveal(app.element("info.machine"), in: app.list("about"))
            capture(app, variant.name, "9-agent-about")
            app.closeSheet()
            app.navigationBars.buttons.element(boundBy: 0).tap()

            app.buttons["agents.settings"].waitToAppear().tap()
            app.navigationBars["Settings"].waitToAppear()
            capture(app, variant.name, "10-settings")
            app.reveal(app.buttons["settings.disconnect"], in: app.list("settings"))
            capture(app, variant.name, "10-settings-key")
            app.buttons["settings.replaceKey"].tap()
            app.secureTextFields["replaceKey.key"].waitToAppear()
            capture(app, variant.name, "11-replace-key")
            app.terminate()

            // A relay that refuses the key it once took: the banner asks for a new one.
            let rejected = XCUIApplication.fixtures(appearance: variant.appearance, textSize: variant.textSize, extra: ["-keyRejected"])
            rejected.launch()
            rejected.buttons["connection.replaceKey"].waitToAppear()
            capture(rejected, variant.name, "11-key-rejected")
            rejected.terminate()
        }
    }

    private func capture(_ app: XCUIApplication, _ variant: String, _ screen: String) {
        let attachment = XCTAttachment(screenshot: app.screenshot())
        attachment.name = "\(variant)--\(screen)"
        attachment.lifetime = .keepAlways
        add(attachment)
    }
}
