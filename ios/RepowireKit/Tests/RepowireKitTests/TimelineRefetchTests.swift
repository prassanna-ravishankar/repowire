import Foundation
import Testing

@testable import RepowireKit

/// The web's rule (web/app/dashboard/lib/useTimeline.test.ts), on iOS.
@Suite struct TimelineRefetchTests {
    let t0 = Date(timeIntervalSince1970: 1000)

    @Test func `the first read waits about 300 ms`() {
        var refetch = TimelineRefetch()
        #expect(refetch.event(at: t0) == 0.3)
    }

    @Test func `a burst never pushes a waiting read back`() {
        var refetch = TimelineRefetch()
        _ = refetch.event(at: t0)
        // Five events a second: each finds the read already waiting.
        for step in 1...5 { #expect(refetch.event(at: t0 + Double(step) * 0.2) == nil) }
        #expect(refetch.pending)
    }

    @Test func `reads stay a second apart through a long burst`() {
        var refetch = TimelineRefetch()
        refetch.read(at: t0)
        let wait = refetch.event(at: t0 + 0.1)
        #expect(wait.map { abs($0 - 0.9) < 0.0001 } == true)
    }

    @Test func `an event after a read starts gets a read of its own`() {
        var refetch = TimelineRefetch()
        _ = refetch.event(at: t0)
        refetch.read(at: t0 + 0.3)
        // The burst's last event lands while that read is in flight: one more follows.
        let wait = refetch.event(at: t0 + 0.5)
        #expect(wait != nil, "the tree ends on the turn's final state")
        #expect(wait.map { abs($0 - 0.8) < 0.0001 } == true)
    }

    @Test func `long after the last read, the short delay again`() {
        var refetch = TimelineRefetch()
        refetch.read(at: t0)
        #expect(refetch.event(at: t0 + 60) == 0.3)
    }
}
