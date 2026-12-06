import Testing

@testable import RepowireKit

@Suite struct ThreadFollowTests {
    /// A thread taller than the screen, resting at its bottom.
    private func scrolling() -> ThreadFollow {
        var follow = ThreadFollow()
        follow.measured(atBottom: true, fits: false)
        return follow
    }

    @Test func `at the bottom a new message is followed`() {
        var follow = scrolling()
        let scrolled1 = follow.arrived(1)
        #expect(scrolled1)
        #expect(follow.unseen == 0)
        #expect(!follow.showsJump)
    }

    @Test func `scrolled up the reader keeps their place and counts what arrived`() {
        var follow = scrolling()
        follow.reader(moving: true)
        follow.measured(atBottom: false, fits: false)
        follow.reader(moving: false)
        let scrolled2 = follow.arrived(2)
        #expect(!scrolled2)
        let scrolled3 = follow.arrived(1)
        #expect(!scrolled3)
        #expect(follow.unseen == 3)
        #expect(follow.showsJump)
    }

    @Test func `a scroll in motion is never fought, even from the bottom`() {
        var follow = scrolling()
        follow.reader(moving: true)
        let scrolled4 = follow.arrived(1)
        #expect(!scrolled4)
        #expect(!follow.follows)
    }

    @Test func `coming back to the bottom by hand follows again and clears unseen`() {
        var follow = scrolling()
        follow.reader(moving: true)
        follow.measured(atBottom: false, fits: false)
        follow.reader(moving: false)
        _ = follow.arrived(4)
        follow.reader(moving: true)
        follow.measured(atBottom: true, fits: false)
        #expect(follow.unseen == 0)
        #expect(!follow.follows, "still under the reader's hand")
        follow.reader(moving: false)
        #expect(follow.follows)
        let scrolled5 = follow.arrived(1)
        #expect(scrolled5)
    }

    @Test func `content that fits is never scrolled and offers no jump`() {
        var follow = ThreadFollow()
        follow.measured(atBottom: false, fits: true)
        let scrolled6 = follow.arrived(1)
        #expect(!scrolled6)
        let scrolled7 = follow.arrived(1, fromReader: true)
        #expect(!scrolled7)
        #expect(!follow.showsJump)
        #expect(follow.unseen == 0)
    }

    @Test func `the jump button clears unseen and follows again`() {
        var follow = scrolling()
        follow.reader(moving: true)
        follow.measured(atBottom: false, fits: false)
        follow.reader(moving: false)
        _ = follow.arrived(2)
        follow.jumped()
        #expect(follow.unseen == 0)
        #expect(follow.follows)
    }

    @Test func `the reader's own send always comes into view`() {
        var follow = scrolling()
        follow.reader(moving: true)
        follow.measured(atBottom: false, fits: false)
        follow.reader(moving: false)
        _ = follow.arrived(2)
        let scrolled8 = follow.arrived(1, fromReader: true)
        #expect(scrolled8)
        #expect(follow.unseen == 0)
    }

    @Test func `growing past the screen starts following at the bottom`() {
        var follow = ThreadFollow()
        follow.measured(atBottom: true, fits: true)
        follow.measured(atBottom: true, fits: false)
        #expect(follow.follows)
    }
}
