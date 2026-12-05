// Run with: swiftc ios/RepowireUITests/FilesInspectionGuard.swift scripts/test-files-inspection-guard.swift -o /tmp/files-inspection-guard && /tmp/files-inspection-guard
import CoreGraphics
import Foundation

@main
struct FilesInspectionGuardRegression {
  static func main() {
    let owner = CGRect(x: 0, y: 62, width: 402, height: 812)
    let jitter = CGRect(x: 0, y: 62, width: 402, height: 811.9999999999999)
    let usable = CGRect(x: 0, y: 132, width: 402, height: 742)
    let target = CGRect(x: 16, y: 624.6666666666666, width: 370, height: 106)
    func check(_ name: String, _ result: Bool) {
      precondition(result, name)
      print("PASS \(name)")
    }
    check(
      "current owner despite prior sample jitter",
      FilesInspectionGuard.validOwner(
        canonicalRoute: true, frames: [jitter], readable: usable.intersection(jitter)))
    check(
      "missing owner",
      !FilesInspectionGuard.validOwner(canonicalRoute: true, frames: [], readable: usable))
    check(
      "ambiguous owners",
      !FilesInspectionGuard.validOwner(
        canonicalRoute: true, frames: [owner, jitter], readable: usable))
    check(
      "wrong canonical route",
      !FilesInspectionGuard.validOwner(canonicalRoute: false, frames: [owner], readable: usable))
    check(
      "nonfinite owner",
      !FilesInspectionGuard.validOwner(
        canonicalRoute: true, frames: [CGRect(x: 0, y: 0, width: Double.infinity, height: 812)],
        readable: usable))
    check(
      "readable region outside owner",
      !FilesInspectionGuard.validOwner(
        canonicalRoute: true, frames: [owner], readable: CGRect(x: 0, y: 0, width: 402, height: 874)
      ))
    check(
      "full visible hittable control",
      FilesInspectionGuard.readableTarget(target, in: usable, control: true, hittable: true))
    check(
      "clipped control rejected",
      !FilesInspectionGuard.readableTarget(
        CGRect(x: 16, y: 830.333, width: 370, height: 69.667), in: usable, control: true,
        hittable: true))
    check(
      "nonhittable control rejected",
      !FilesInspectionGuard.readableTarget(target, in: usable, control: true, hittable: false))
    check(
      "nonfinite target rejected",
      !FilesInspectionGuard.readableTarget(
        CGRect(x: Double.nan, y: 0, width: 10, height: 10), in: usable, control: true,
        hittable: true))
    check(
      "semantic paragraph portion distinct from control",
      FilesInspectionGuard.readableTarget(
        CGRect(x: 16, y: 800, width: 370, height: 300), in: usable, control: false, hittable: false)
    )
    check(
      "offscreen paragraph rejected",
      !FilesInspectionGuard.readableTarget(
        CGRect(x: 16, y: 900, width: 370, height: 300), in: usable, control: false, hittable: false)
    )
  }
}
