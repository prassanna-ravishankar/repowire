import CoreGraphics
import Foundation

// Pure operands used by the actual native reading guard; exercised offline
// without launching the app. No cross-sample geometry equality is identity.
enum FilesInspectionGuard {
    static func validOwner(canonicalRoute: Bool, frames: [CGRect], readable: CGRect) -> Bool {
        guard canonicalRoute, frames.count == 1 else { return false }
        return positiveFinite(frames[0]) && positiveFinite(readable) && frames[0].contains(readable)
    }

    static func readableTarget(_ frame: CGRect, in readable: CGRect, control: Bool, hittable: Bool) -> Bool {
        guard positiveFinite(frame), positiveFinite(readable) else { return false }
        return control ? hittable && readable.contains(frame) : !readable.intersection(frame).isEmpty
    }

    private static func positiveFinite(_ frame: CGRect) -> Bool {
        [frame.minX, frame.minY, frame.width, frame.height].allSatisfy { $0.isFinite }
            && frame.width > 0 && frame.height > 0
    }
}
