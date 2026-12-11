import RepowireKit
import SwiftUI

/// A thread's rows: older ones drawn lazily, the newest drawn whole.
///
/// A lazy stack guesses the height of rows it hasn't drawn, and the guess
/// moves as rows come and go while the offset stays: with mixed heights an
/// append could leave the thread thousands of points past its end for a
/// frame (#1007). Drawn whole, the newest rows are measured, so the end the
/// thread rests at is where it is. Older history stays lazy, so a long
/// scroll back stays cheap.
///
/// A row crossing from the newest into the lazy part is rebuilt (a new
/// parent), so what a reader opened in a row lives in the thread
/// (ThreadReading), never in the row.
struct ThreadStack<Item: Identifiable, Header: View, Row: View>: View where Item.ID == String {
    let items: [Item]
    let spacing: CGFloat
    /// Keeps the reader's row in place as older rows land above it.
    let place: ThreadPlace
    @ViewBuilder let header: Header
    @ViewBuilder let row: (Item) -> Row

    var body: some View {
        LazyVStack(alignment: .leading, spacing: spacing) {
            header
            ForEach(items.dropLast(ThreadTail.drawn)) { placed($0) }
            VStack(alignment: .leading, spacing: spacing) {
                ForEach(items.suffix(ThreadTail.drawn)) { placed($0) }
            }
            // Its rows are scroll targets as the lazy part's are: read
            // marking, the place kept as older rows land, a turn opened.
            .scrollTargetLayout()
        }
        .scrollTargetLayout()
    }

    private func placed(_ item: Item) -> some View {
        row(item).modifier(ReportsPlace(id: item.id, place: place))
    }
}

/// Keeps a row where it is on screen while older rows land above it, as the
/// web's keep() does (#986).
///
/// Older rows go in above with a lazy stack's estimates for their heights,
/// so where the row lands moves as those estimates settle. Corrected only
/// from the row's own reports, a scroll that landed on an early estimate
/// could push the row past what the stack draws, and a row not drawn
/// never reports again: the reader was left on older rows (#1191). So the
/// row is first scrolled to by its id, which draws it whatever the
/// estimates, then put back where it was from its place in the content,
/// which no scroll offset (stale or not) enters.
@MainActor final class ThreadPlace {
    nonisolated static let space = "thread.place"
    /// Each drawn row's top in the content and on screen.
    fileprivate var rows: [String: (content: CGFloat, screen: CGFloat)] = [:]
    /// The scroll offset, as `scrollTo(y:)` takes it.
    fileprivate var offset: CGFloat = 0
    fileprivate var position: Binding<ScrollPosition>?
    /// The row kept, where it was in the content and on screen, and the
    /// offset then.
    private var held: (id: String, content: CGFloat, screen: CGFloat, offset: CGFloat)?

    /// A row is being kept: the end-of-thread rule stands aside.
    var holding: Bool { held != nil }

    /// The drawn row nearest the top of the screen, at or below it.
    var firstOnScreen: String? {
        rows.filter { $0.value.screen >= 0 }.min { $0.value.screen < $1.value.screen }?.key
    }

    /// Keeps `id` where it is on screen while `land` puts older rows above.
    func keep(_ id: String?, land: () -> Void) {
        guard let id, let position else { return land() }
        // Not drawn, it has no place to go back to: it goes to the top.
        if let row = rows[id] { held = (id, row.content, row.screen, offset) }
        land()
        // Drawn now, whatever the estimates above it: its reports put it back.
        position.wrappedValue.scrollTo(id: id, anchor: .top)
        // Only for a row that never reports again.
        Task {
            try? await Task.sleep(for: .seconds(2))
            if held?.id == id { held = nil }
        }
    }

    fileprivate func report(_ id: String, content: CGFloat, screen: CGFloat) {
        rows[id] = (content, screen)
        guard let held, held.id == id else { return }
        if abs(screen - held.screen) > 0.5 {
            position?.wrappedValue.scrollTo(y: held.offset + content - held.content)
        } else {
            self.held = nil
        }
    }

    fileprivate func gone(_ id: String) { rows[id] = nil }
}

/// A row's place, in the content and on screen, for ThreadPlace.
private struct ReportsPlace: ViewModifier {
    let id: String
    let place: ThreadPlace

    func body(content: Content) -> some View {
        content
            .onGeometryChange(for: CGPoint.self) {
                CGPoint(x: $0.frame(in: .named(ThreadPlace.space)).minY, y: $0.frame(in: .scrollView).minY)
            } action: {
                place.report(id, content: $0.x, screen: $0.y)
            }
            .onDisappear { place.gone(id) }
    }
}

extension View {
    /// The scroll view's content, which ThreadPlace measures rows from, as
    /// `scrollTo(y:)` does. Named on the content, not on the stack: on the
    /// stack, the scroll target layout, Chat no longer landed on its end.
    func placeContent() -> some View {
        coordinateSpace(.named(ThreadPlace.space))
    }

    /// The scroll view a ThreadStack keeps its place in: its offset and position.
    func keepsPlace(_ place: ThreadPlace, position: Binding<ScrollPosition>) -> some View {
        onScrollGeometryChange(for: CGFloat.self) {
            $0.contentOffset.y + $0.contentInsets.top
        } action: { _, offset in
            place.offset = offset
        }
        .onAppear { place.position = position }
    }
}
