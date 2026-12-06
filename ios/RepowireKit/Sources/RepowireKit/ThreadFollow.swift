import Foundation

/// When a chat thread follows its newest message, as a pure value so the rules
/// are testable without a scroll view:
/// - at the bottom, a new message scrolls into view;
/// - scrolled up, the reader keeps their place and new messages count as unseen;
/// - while the reader's finger or momentum moves the thread, nothing scrolls it;
/// - content that fits on screen is never scrolled at all.
public struct ThreadFollow: Equatable, Sendable {
    /// The end of the content is in view (within a little slack).
    public private(set) var atBottom = true
    /// The content is no taller than the viewport.
    public private(set) var fits = true
    /// The reader is dragging or the thread is coasting from a drag.
    public private(set) var moving = false
    /// The reader scrolled away from the bottom by hand.
    public private(set) var holding = false
    /// Messages from others that arrived while the reader was away from the bottom.
    public private(set) var unseen = 0

    public init() {}

    /// Whether the thread keeps its newest message in view right now.
    public var follows: Bool { !fits && !holding && !moving }

    /// The jump-to-bottom button: only when there is somewhere to jump to.
    public var showsJump: Bool { !fits && !atBottom }

    /// A geometry reading from the scroll view.
    public mutating func measured(atBottom: Bool, fits: Bool) {
        self.fits = fits
        self.atBottom = atBottom || fits
        if self.atBottom {
            unseen = 0
            // Back at the bottom with the hand off the glass: follow again.
            if !moving { holding = false }
        }
    }

    /// The reader's own scrolling started or stopped. Programmatic scrolls
    /// are not the reader's and do not come through here.
    public mutating func reader(moving: Bool) {
        self.moving = moving
        if moving {
            holding = true
        } else if atBottom {
            holding = false
            unseen = 0
        }
    }

    /// New messages arrived at the end. Returns whether to scroll to them.
    /// `fromReader`: the reader's own send, which always brings them down.
    public mutating func arrived(_ count: Int, fromReader: Bool = false) -> Bool {
        guard count > 0 else { return false }
        if fromReader {
            jumped()
            return !fits
        }
        if fits { return false }
        if follows { return true }
        unseen += count
        return false
    }

    /// The reader asked for the newest message (the jump button).
    public mutating func jumped() {
        holding = false
        unseen = 0
    }

    /// A different thread opened: start over at its bottom.
    public mutating func reset() { self = ThreadFollow() }
}
