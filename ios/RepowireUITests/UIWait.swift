import XCTest

/// Every UI wait's time budget, in one place (#1249). A hosted macOS runner
/// is about twice as slow as a laptop, and less steady: a wait tuned here
/// timed out there with the screen already right. CI runs at
/// `UITEST_TIME_SCALE=3`, a laptop at 1 (scripts/check.sh hands it to the
/// test runner), so a local run still shows a real stall fast.
///
/// A wait that holds after more than half its budget prints how close it
/// came; one that runs out prints its budget and the scale, so a CI timing
/// failure says whether it was close or hung. Each look is timed too: on
/// the hosted runner one query sometimes blocks for tens of seconds (#1380),
/// so a look over a second (scaled) prints what it queried and how long it
/// took. A rest whose look ran past the whole budget starts again once with a
/// fresh budget, and fails as a stall only if a look stalls again.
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
        /// The slowest single look: a query, not the condition, when it
        /// runs past the whole budget.
        var longestLook: TimeInterval = 0
        /// A rest that started again after a stalled look: `elapsed` counts
        /// both tries, `budget` is each one's.
        var restarted = false
        var stalled: Bool { longestLook > budget }
        var description: String {
            let took = String(format: "%.1f s", elapsed)
            let of = String(format: "%.0f s, scale %.0f", budget, UIWait.scale)
            if held { return "held after \(took) of \(of)" + (restarted ? ", started again after a stalled look" : "") }
            guard stalled else { return "not within \(of)" }
            return String(
                format: "one look took %.1f s, past the whole %.1f s budget, scale %.0f: the query stalled", longestLook, budget,
                UIWait.scale)
        }
    }

    /// A look slower than this prints, whether or not its wait holds.
    static var slowLook: TimeInterval { budget(1) }

    /// Polls `condition` until it holds or the scaled budget runs out.
    @discardableResult
    static func until(_ seconds: TimeInterval, _ what: @autoclosure () -> String = "", poll: TimeInterval = 0.25, _ condition: () -> Bool)
        -> Outcome
    {
        report(looking(seconds, what(), poll: poll, condition), what())
    }

    /// `until`'s loop, unreported, timing each look.
    private static func looking(_ seconds: TimeInterval, _ what: String, poll: TimeInterval, _ condition: () -> Bool) -> Outcome {
        let budget = budget(seconds)
        let start = Date()
        var longest: TimeInterval = 0
        func look() -> Bool {
            let began = Date()
            let held = condition()
            let took = Date().timeIntervalSince(began)
            longest = max(longest, took)
            if took > slowLook { print(String(format: "UIWait \(what.isEmpty ? "a wait" : what): one look took %.1f s", took)) }
            return held
        }
        var held = look()
        while !held, Date().timeIntervalSince(start) < budget {
            Thread.sleep(forTimeInterval: poll)
            held = look()
        }
        return Outcome(held: held, elapsed: Date().timeIntervalSince(start), budget: budget, longestLook: longest)
    }

    /// Samples `sample` a poll apart until two looks in a row agree, or the
    /// scaled budget runs out. The first look is never compared with itself:
    /// "steady" means unchanged across a poll (#1367). Two looks that agree
    /// with one past the whole budget between them are not a poll apart, so
    /// they are not a rest (#1380): the wait starts again once with a fresh
    /// budget and empty samples, so it never compares across the stall, and
    /// fails as a stall only if a look stalls again (#1430). Returns the
    /// last two samples, so a failure can say what kept changing.
    static func steady<Value: Equatable>(
        _ seconds: TimeInterval, _ what: @autoclosure () -> String = "", poll: TimeInterval = 0.3, _ sample: () -> Value
    ) -> (outcome: Outcome, previous: Value?, last: Value?) {
        var previous: Value?
        var last: Value?
        func attempt() -> Outcome {
            (previous, last) = (nil, nil)
            return looking(seconds, what(), poll: poll) {
                let now = sample()
                defer { (previous, last) = (last, now) }
                return now == last
            }
        }
        var looked = attempt()
        var elapsed = looked.elapsed
        let restarted = looked.stalled
        if restarted {
            print(
                String(
                    format: "UIWait %@: one look took %.1f s, past the whole %.1f s budget: starting again", what(), looked.longestLook,
                    looked.budget))
            looked = attempt()
            elapsed += looked.elapsed
        }
        let outcome = Outcome(
            held: looked.held && !looked.stalled, elapsed: elapsed, budget: looked.budget, longestLook: looked.longestLook,
            restarted: restarted)
        return (report(outcome, what()), previous, last)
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
