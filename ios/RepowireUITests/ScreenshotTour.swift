import XCTest

/// Captures every screen in each design variant for the design review sheet
/// (`scripts/ios-check.sh` exports these attachments). Names sort by variant,
/// then by screen, so the sheet lines variants up side by side.
@MainActor
final class ScreenshotTour: XCTestCase {
    private static let variants: [(name: String, appearance: String, textSize: String?)] = [
        ("light", "light", nil),
        ("dark", "dark", nil),
        ("largetext", "light", "UICTContentSizeCategoryAccessibilityL"),
    ]

    func testTour() {
        for variant in Self.variants {
            let onboarding = XCUIApplication.fixtures(onboarding: true, appearance: variant.appearance, textSize: variant.textSize)
            onboarding.launch()
            onboarding.buttons["onboarding.connect"].waitToAppear()
            capture(onboarding, variant.name, "1-onboarding")
            onboarding.terminate()

            let app = XCUIApplication.fixtures(appearance: variant.appearance, textSize: variant.textSize)
            app.launch()
            app.buttons["conversation.talkingTo"].waitToAppear()
            capture(app, variant.name, "2-home")

            app.tab("Inbox")
            app.element("question.ask-backend-1").waitToAppear()
            capture(app, variant.name, "3-inbox")

            app.tab("Agents")
            app.reveal(app.buttons["peer.backend"])
            capture(app, variant.name, "4-agents")

            app.buttons["peer.backend"].tap()
            app.textViews["composer.text"].waitToAppear()
            capture(app, variant.name, "5-conversation")
            app.textViews["composer.text"].tap()
            capture(app, variant.name, "6-conversation-keyboard")
            // Back puts the keyboard away. (Swiping the thread first minimizes the
            // tab bar, which then shows only the current tab.)
            app.navigationBars.buttons.element(boundBy: 0).tap()
            app.buttons["agents.jobs"].waitToAppear().tap()
            app.staticTexts["Nightly dependency audit"].waitToAppear()
            capture(app, variant.name, "7-jobs")

            app.navigationBars.buttons.element(boundBy: 0).tap()
            app.buttons["agents.settings"].waitToAppear().tap()
            // Below the fold at large text sizes.
            app.reveal(app.buttons["settings.disconnect"], in: app)
            capture(app, variant.name, "8-settings")
            app.terminate()
        }
    }

    private func capture(_ app: XCUIApplication, _ variant: String, _ screen: String) {
        let attachment = XCTAttachment(screenshot: app.screenshot())
        attachment.name = "\(variant)--\(screen)"
        attachment.lifetime = .keepAlways
        add(attachment)
    }
}
