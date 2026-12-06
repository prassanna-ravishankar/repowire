import Testing

@testable import RepowireKit

@Suite struct ReadRetryTests {
    @Test func `failed reads back off from two seconds, doubling to thirty`() {
        var retry = ReadRetry()
        let waits = (1...6).map { _ in retry.failed() }
        #expect(waits == [2, 4, 8, 16, 30, 30])
        #expect(retry.pending)
    }

    @Test func `a read that lands owes nothing, and the next failure starts over`() {
        var retry = ReadRetry()
        _ = retry.failed()
        _ = retry.failed()
        retry.landed()
        #expect(!retry.pending, "no retry while reads succeed: never a poll")
        #expect(retry.failed() == 2)
    }
}
