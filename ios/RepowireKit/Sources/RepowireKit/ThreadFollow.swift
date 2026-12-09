import Foundation

/// When a chat thread follows its newest message, as a pure value so the rules
/// are testable without a scroll view:
/// - at the bottom, a new message scrolls into view;
/// - scrolled up, the reader keeps their place and new messages count as unseen;
/// - while the reader's finger or momentum moves the thread, nothing scrolls it;
/// - content that fits on screen shows no jump button and counts nothing as
///   unseen; it still follows, so a thread growing past the screen keeps its
///   newest message in view.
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

    /// Whether the thread keeps its newest message in view right now. Decided
    /// on the last measurement, before new content is laid out: whether it
    /// fits then says nothing about whether it fits with the new message.
    public var follows: Bool { atBottom && !holding && !moving }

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
            return true
        }
        if follows { return true }
        if !atBottom { unseen += count }
        return false
    }

    /// The reader asked for the newest message (the jump button).
    /// It scrolls there now, so what arrives meanwhile follows too.
    public mutating func jumped() {
        holding = false
        atBottom = true
        unseen = 0
    }

    /// The reader asked for an earlier message (the open pill): the thread
    /// stays there, as if they had scrolled up by hand.
    public mutating func jumpedBack() {
        holding = true
        atBottom = false
    }

    /// The rows that arrived at the end, from the ids shown before and after
    /// a change. Anchored on the last row shown before that is still there:
    /// your send settles (its row leaves) in the same read that brings the
    /// reply, and the reply must still count. Nil when nothing old remains
    /// (a first page, another thread): land at the bottom instead.
    public static func added(old: [String], new: [String]) -> [String]? {
        let kept = Set(new)
        guard let anchor = old.last(where: kept.contains), let index = new.lastIndex(of: anchor) else { return nil }
        let before = Set(old)
        return new[(index + 1)...].filter { !before.contains($0) }
    }

    /// How much of a message must be on screen to count as read: half, the
    /// web's rule, or for a message taller than two screens, the share one
    /// screen can show (a little under, so a full screen reaches it).
    public static func readThreshold(viewport: Double, height: Double) -> Double {
        guard viewport > 0, height > 0 else { return 0.5 }
        return min(0.5, viewport / height * 0.95)
    }

    /// A different thread opened: start over at its bottom.
    public mutating func reset() { self = ThreadFollow() }
}
