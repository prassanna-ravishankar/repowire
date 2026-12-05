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

/// Validates only the current owner; an earlier explanation may be virtualized away.
struct RecallResultGuard {
    let ownerCount: Int
    let searchCount: Int
    let searchLabel: String
    let query: String
    let resultCount: Int
    let resultIdentifier: String
    let hittable: Bool
    let owner: CGRect
    let result: CGRect
    let readable: CGRect

    var permitsExactResultTap: Bool {
        ownerCount == 1 && searchCount == 1 && searchLabel == "Search this agent" && query == "café"
            && resultCount == 1 && resultIdentifier == "recall.result.history:recall-session:turn-0" && hittable
            && [owner, result, readable].allSatisfy {
                [$0.minX, $0.minY, $0.width, $0.height].allSatisfy { $0.isFinite }
                    && $0.width > 0 && $0.height > 0
            }
            && readable.contains(result) && owner.contains(result)
    }
}
