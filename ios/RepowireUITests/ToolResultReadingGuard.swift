import CoreGraphics
import Foundation

/// A single sampled synthetic-fixture reading target, not a requirement that
/// arbitrary result paragraphs fit a viewport. The offscreen header is semantic
/// identity evidence only; no action is sent to it.
struct ToolResultReadingGuard {
    let markerCount: Int
    let ownerCount: Int
    let outputCount: Int
    let markerLabel: String
    let markerValue: String?
    let outputLabel: String
    let hittable: Bool
    let owner: CGRect
    let output: CGRect
    let readable: CGRect

    static let outputText = "Eligible end text remains private. The row outcome stays unknown. RESULT_END"
    var permitsReading: Bool {
        let finite = [owner, output, readable].allSatisfy {
            [$0.minX, $0.minY, $0.width, $0.height].allSatisfy { $0.isFinite } && $0.width > 0 && $0.height > 0
        }
        return markerCount == 1 && ownerCount == 1 && outputCount == 1 && markerValue == "Expanded"
            && markerLabel.contains("Ended · outcome unknown · inconsistent source facts")
            && outputLabel == Self.outputText && hittable && finite && owner.contains(output) && readable.contains(output)
    }
}
