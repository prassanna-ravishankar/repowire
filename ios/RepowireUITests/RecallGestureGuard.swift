import CoreGraphics
import Foundation

/// Pure test-only action guard. Historical rectangles are diagnostics, never identity.
struct RecallGestureGuard {
    let referenceCount: Int
    let ownerCount: Int
    let closeCount: Int
    let referenceLabel: String
    let hittable: Bool
    let reference: CGRect
    let owner: CGRect
    let close: CGRect
    let readable: CGRect

    var permitsCanonicalPeerReading: Bool {
        referenceCount == 1 && ownerCount == 1 && closeCount == 1
            && referenceLabel == "Peer ID, p-gpu" && hittable
            && [reference, owner, close, readable].allSatisfy {
                [$0.minX, $0.minY, $0.width, $0.height].allSatisfy { $0.isFinite }
                    && $0.width > 0 && $0.height > 0
            }
            && readable.contains(reference) && owner.contains(reference)
    }
}
