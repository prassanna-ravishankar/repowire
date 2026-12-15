import XCTest

/// Every UI wait's time budget, in one place (#1249). A hosted macOS runner
/// is about twice as slow as a laptop, and less steady: a wait tuned here
/// timed out there with the screen already right. CI runs at
/// `UITEST_TIME_SCALE=3`, a laptop at 1 (scripts/check.sh hands it to the
/// test runner), so a local run still shows a real stall fast.
///
/// A wait that holds after more than half its budget prints how close it
/// came; one that runs out prints its budget and the scale, so a CI timing
/// failure says whether it was close or hung.
enum UIWait {
    /// Printed once, on first use, so a log says which pace it ran at.
    static let scale: Double = {
        let scale = ProcessInfo.processInfo.environment["UITEST_TIME_SCALE"].flatMap(Double.init).map { max($0, 1) } ?? 1
        print("UIWait scale \(scale)")
        return scale
    }()

    /// The budget for a wait written as `seconds` at the laptop's pace.
    static func budget(_ seconds: TimeInterval) -> TimeInterval { seconds * scale }

    /// How a wait went, for a failure message.
    struct Outcome: CustomStringConvertible {
        let held: Bool
        let elapsed: TimeInterval
        let budget: TimeInterval
        var description: String {
            let took = String(format: "%.1f s", elapsed)
            let of = String(format: "%.0f s, scale %.0f", budget, UIWait.scale)
            return held ? "held after \(took) of \(of)" : "not within \(of)"
        }
    }

    /// Polls `condition` until it holds or the scaled budget runs out.
    @discardableResult
    static func until(_ seconds: TimeInterval, _ what: @autoclosure () -> String = "", poll: TimeInterval = 0.25, _ condition: () -> Bool)
        -> Outcome
    {
        let budget = budget(seconds)
        let start = Date()
        var held = condition()
        while !held, Date().timeIntervalSince(start) < budget {
            Thread.sleep(forTimeInterval: poll)
            held = condition()
        }
        return report(Outcome(held: held, elapsed: Date().timeIntervalSince(start), budget: budget), what())
    }

    /// Samples `sample` a poll apart until two looks in a row agree, or the
    /// scaled budget runs out. The first look is never compared with itself:
    /// "steady" means unchanged across a poll (#1367). Returns the last two
    /// samples, so a failure can say what kept changing.
    static func steady<Value: Equatable>(
        _ seconds: TimeInterval, _ what: @autoclosure () -> String = "", poll: TimeInterval = 0.3, _ sample: () -> Value
    ) -> (outcome: Outcome, previous: Value?, last: Value?) {
        var previous: Value?
        var last: Value?
        let outcome = until(seconds, what(), poll: poll) {
            let now = sample()
            defer { (previous, last) = (last, now) }
            return now == last
        }
        return (outcome, previous, last)
    }

    /// `XCTWaiter.wait` under the scaled budget.
    static func wait(for expectations: [XCTestExpectation], _ seconds: TimeInterval, _ what: @autoclosure () -> String = "")
        -> XCTWaiter.Result
    {
        let budget = budget(seconds)
        let start = Date()
        let result = XCTWaiter.wait(for: expectations, timeout: budget)
        report(Outcome(held: result == .completed, elapsed: Date().timeIntervalSince(start), budget: budget), what())
        return result
    }

    /// Prints a slow wait or a timed-out one to the test log.
    @discardableResult
    static func report(_ outcome: Outcome, _ what: String) -> Outcome {
        if !outcome.held || outcome.elapsed > outcome.budget / 2 {
            print("UIWait \(what.isEmpty ? "a wait" : what): \(outcome)")
        }
        return outcome
    }
}

extension XCUIElement {
    /// `waitForExistence` under the scaled budget, reported as `UIWait` does.
    func appears(within seconds: TimeInterval) -> Bool {
        let budget = UIWait.budget(seconds)
        let start = Date()
        let found = waitForExistence(timeout: budget)
        UIWait.report(UIWait.Outcome(held: found, elapsed: Date().timeIntervalSince(start), budget: budget), "\(self) to appear")
        return found
    }
}
