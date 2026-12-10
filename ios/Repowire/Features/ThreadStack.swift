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
    @ViewBuilder let header: Header
    @ViewBuilder let row: (Item) -> Row

    var body: some View {
        LazyVStack(alignment: .leading, spacing: spacing) {
            header
            ForEach(items.dropLast(ThreadTail.drawn)) { row($0) }
            VStack(alignment: .leading, spacing: spacing) {
                ForEach(items.suffix(ThreadTail.drawn)) { row($0) }
            }
            // Its rows are scroll targets as the lazy part's are: read
            // marking, the place kept as older rows land, a turn opened.
            .scrollTargetLayout()
        }
        .scrollTargetLayout()
    }
}
