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

    @Test func `content that fits offers no jump and counts nothing unseen`() {
        var follow = ThreadFollow()
        follow.measured(atBottom: false, fits: true)
        _ = follow.arrived(1)
        _ = follow.arrived(1, fromReader: true)
        #expect(!follow.showsJump)
        #expect(follow.unseen == 0)
    }

    /// The decision is made before the new message is laid out: a thread that
    /// fits now and does not with the new message must still follow it.
    @Test func `a message that pushes a short thread past the screen is followed`() {
        var follow = ThreadFollow()
        follow.measured(atBottom: true, fits: true)
        let scrolled = follow.arrived(1)
        #expect(scrolled)
        #expect(follow.follows, "the size-change anchor stays on while it fits")
    }

    @Test func `a short thread under the reader's hand is not moved`() {
        var follow = ThreadFollow()
        follow.measured(atBottom: true, fits: true)
        follow.reader(moving: true)
        let scrolled = follow.arrived(1)
        #expect(!scrolled)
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

    @Test func `the open pill's jump holds the thread where it went`() {
        var follow = scrolling()
        follow.jumpedBack()
        #expect(!follow.follows)
        let scrolled = follow.arrived(1)
        #expect(!scrolled)
        #expect(follow.unseen == 1)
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

    @Test func `a reply in the same read that settles your send still counts`() {
        // Your pending send ("out-1") is replaced by the daemon's item and the reply.
        let added = ThreadFollow.added(old: ["a", "b", "out-1"], new: ["a", "b", "mine", "reply"])
        #expect(added == ["mine", "reply"])
    }

    @Test func `an older page above is not an arrival`() {
        #expect(ThreadFollow.added(old: ["c", "d"], new: ["a", "b", "c", "d"]) == [])
    }

    @Test func `a first page or another thread has no anchor`() {
        #expect(ThreadFollow.added(old: [], new: ["a"]) == nil)
        #expect(ThreadFollow.added(old: ["x"], new: ["a"]) == nil)
    }

    @Test func `half of a message reads it, unless it is taller than two screens`() {
        #expect(ThreadFollow.readThreshold(viewport: 800, height: 300) == 0.5)
        #expect(ThreadFollow.readThreshold(viewport: 800, height: 1600) == 0.475)
        let tall = ThreadFollow.readThreshold(viewport: 800, height: 4000)
        #expect(tall < 0.2, "one screen of a five-screen message is enough")
        #expect(ThreadFollow.readThreshold(viewport: 0, height: 0) == 0.5, "before layout: the web's rule")
    }
}
